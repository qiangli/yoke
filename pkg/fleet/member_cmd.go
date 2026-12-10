package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/qiangli/yoke/pkg/boundary"
	"github.com/spf13/cobra"
)

// NewMemberClient resolves the account-level master and owner credential for
// operations that require account scopes.
func NewMemberClient(master, token string) (*boundary.Client, error) {
	c, err := newMemberClient(master, token, false)
	if err != nil {
		return nil, err
	}
	return c.Client, nil
}

type memberClient struct {
	*boundary.Client
	credential string
}

func newMemberClient(master, token string, hostRead bool) (*memberClient, error) {
	selected := token != "" || os.Getenv("BASHY_FLEET_TOKEN") != "" || os.Getenv("BASHY_API_KEY") != ""
	master, token = ResolveMaster(master, token)
	credential := "selected token"
	if !selected {
		credential = "host token"
		owner := masterToken(master)
		if owner != "" && (!hostRead || token == "" || token == owner) {
			token = owner
			credential = "master-token"
		}
	}
	if token == "" {
		return nil, fmt.Errorf("cloudbox: no credential resolved; retry with --token TOKEN")
	}
	return &memberClient{
		Client:     &boundary.Client{BaseURL: master, Token: token, HTTP: httpClient()},
		credential: credential,
	}, nil
}

func (c *memberClient) scopeError(err error) error {
	var apiErr *boundary.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusForbidden || apiErr.Code != "insufficient_scope" {
		return err
	}
	credential := c.credential
	if apiErr.GrantedScopes != nil {
		credential += fmt.Sprintf(" (granted scopes: %q)", apiErr.GrantedScopes)
	}
	fix := "retry with --token TOKEN carrying the required scope"
	if c.credential == "master-token" {
		fix += fmt.Sprintf(", or replace or remove %q and retry", MasterTokenPath())
	}
	refusal := *apiErr
	refusal.Message = fmt.Sprintf("%s lacks the required scope; %s", credential, fix)
	if apiErr.Message != "" {
		refusal.Message = apiErr.Message + ". " + refusal.Message
	}
	return &refusal
}

func (c *memberClient) Do(ctx context.Context, method, path string, body any) (json.RawMessage, error) {
	raw, err := c.Client.Do(ctx, method, path, body)
	return raw, c.scopeError(err)
}

func (c *memberClient) List(ctx context.Context) ([]boundary.Member, bool, error) {
	rows, stale, err := c.Client.List(ctx)
	return rows, stale, c.scopeError(err)
}

// NewMemberCmd constructs the account member verb for a host front door.
func NewMemberCmd() *cobra.Command {
	var master, token string
	var asJSON, dryRun, noInput bool
	var acct accountFlag
	root := &cobra.Command{Use: "member", Short: "Cloudbox members", SilenceUsage: true, SilenceErrors: true}
	root.CompletionOptions.DisableDefaultCmd = true
	root.PersistentFlags().StringVar(&master, "master", "", "Cloudbox master URL")
	root.PersistentFlags().StringVar(&token, "token", "", "owner Bearer token")
	root.PersistentFlags().BoolVar(&asJSON, "json", false, "machine-readable output")
	root.PersistentFlags().BoolVar(&noInput, "no-input", false, "never prompt")
	_ = noInput
	acct.bindPersistent(root)
	client := func(ctx context.Context, hostRead bool) (*memberClient, error) {
		u, t, err := cloudOverrides(ctx, &acct, master, token)
		if err != nil {
			return nil, err
		}
		return newMemberClient(u, t, hostRead)
	}
	output := func(cmd *cobra.Command, value any, plain string) error {
		if asJSON {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(value)
		}
		_, err := fmt.Fprintln(cmd.OutOrStdout(), plain)
		return err
	}
	write := func(cmd *cobra.Command, c *memberClient, method, path string, body any) error {
		if dryRun {
			return output(cmd, map[string]any{"dry_run": true, "method": method, "path": path, "body": body}, method+" "+path)
		}
		raw, err := c.Do(cmd.Context(), method, path, body)
		if err != nil {
			return err
		}
		isInvite := cmd.Name() == "invite"
		if asJSON {
			if isInvite {
				_, err = cmd.OutOrStdout().Write(raw)
				return err
			}
			if len(raw) == 0 {
				return output(cmd, map[string]any{"removed": true}, "")
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), string(raw))
			return err
		}
		if method == http.MethodDelete {
			return output(cmd, nil, "removed")
		}
		var env struct {
			Member      json.RawMessage `json:"member"`
			Resent      bool            `json:"resent"`
			EmailStatus string          `json:"email_status"`
			EmailError  string          `json:"email_error"`
		}
		if err = json.Unmarshal(raw, &env); err != nil {
			return err
		}
		var row boundary.Member
		if json.Unmarshal(env.Member, &row) != nil {
			return output(cmd, nil, string(raw))
		}
		plain := fmt.Sprintf("%s\t%s\t%s\t%s", row.ID, row.Email, row.Circle, row.Status)
		if isInvite {
			switch {
			case env.EmailStatus == "sent" && env.Resent:
				plain += "\nre-sent invitation mail"
			case env.EmailStatus == "sent":
				plain += "\ninvitation mail sent"
			case env.EmailStatus == "not_sent":
				plain += "\ninvitation mail NOT sent"
				if env.EmailError != "" {
					plain += ": " + strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ").Replace(env.EmailError)
				}
			case env.EmailStatus == "skipped":
				plain += "\nalready a member; no mail"
			}
		}
		return output(cmd, nil, plain)
	}
	resolve := func(ctx context.Context, key string) (string, error) {
		if strings.HasPrefix(key, "mem_") {
			return key, nil
		}
		c, err := client(ctx, true)
		if err != nil {
			return "", err
		}
		rows, stale, err := c.List(ctx)
		if err != nil {
			return "", err
		}
		if stale {
			return "", fmt.Errorf("member: cannot resolve email from offline list for a write")
		}
		for _, r := range rows {
			if strings.EqualFold(r.Email, key) {
				return r.ID, nil
			}
		}
		return "", fmt.Errorf("member: %q not found", key)
	}
	var lsCircle string
	ls := &cobra.Command{Use: "ls", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		c, err := client(cmd.Context(), true)
		if err != nil {
			return err
		}
		rows, stale, err := c.List(cmd.Context())
		if err != nil {
			return err
		}
		filtered := []boundary.Member{}
		for _, r := range rows {
			if lsCircle == "" || r.Circle == lsCircle {
				filtered = append(filtered, r)
			}
		}
		if asJSON {
			return output(cmd, map[string]any{"members": filtered, "stale": stale}, "")
		}
		for _, r := range filtered {
			fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\t%s\t%t\t%s\n", r.ID, r.Email, r.Circle, r.Status, r.Mutual, r.Name)
		}
		if stale {
			fmt.Fprintln(cmd.ErrOrStderr(), "member: showing last known list (offline)")
		}
		return nil
	}}
	ls.Flags().StringVar(&lsCircle, "circle", "", "filter by circle")
	root.AddCommand(ls)
	var inviteCircle string
	invite := &cobra.Command{Use: "invite EMAIL", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		circle, err := memberCircle(inviteCircle, false)
		if err != nil {
			return err
		}
		c, err := client(cmd.Context(), false)
		if err != nil {
			return err
		}
		return write(cmd, c, http.MethodPost, "/api/v1/members", map[string]string{"email": args[0], "circle": circle})
	}}
	invite.Flags().StringVar(&inviteCircle, "circle", "guest", "member circle")
	root.AddCommand(invite)
	var addCircle string
	add := &cobra.Command{Use: "add EMAIL", Short: "add a member without emailing the invitation (they accept after signing in)", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		circle, err := memberCircle(addCircle, false)
		if err != nil {
			return err
		}
		c, err := client(cmd.Context(), false)
		if err != nil {
			return err
		}
		return write(cmd, c, http.MethodPost, "/api/v1/members", map[string]any{"email": args[0], "circle": circle, "notify": false})
	}}
	add.Flags().StringVar(&addCircle, "circle", "guest", "member circle")
	root.AddCommand(add)
	var acceptCircle string
	accept := &cobra.Command{Use: "accept ID", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		circle, err := memberCircle(acceptCircle, false)
		if err != nil {
			return err
		}
		c, err := client(cmd.Context(), false)
		if err != nil {
			return err
		}
		return write(cmd, c, http.MethodPost, boundary.InvitationPath(args[0]), map[string]string{"circle": circle})
	}}
	accept.Flags().StringVar(&acceptCircle, "circle", "guest", "your circle for the inviter")
	root.AddCommand(accept)
	var setCircle, setName string
	set := &cobra.Command{Use: "set EMAIL", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		body := map[string]string{}
		if setCircle != "" || !cmd.Flags().Changed("name") {
			circle, err := memberCircle(setCircle, true)
			if err != nil {
				return err
			}
			body["circle"] = circle
		}
		if cmd.Flags().Changed("name") {
			if setName = strings.TrimSpace(setName); setName == "" {
				return fmt.Errorf("member: --name must not be blank")
			}
			body["name"] = setName
		}
		c, err := client(cmd.Context(), false)
		if err != nil {
			return err
		}
		id, err := resolve(cmd.Context(), args[0])
		if err != nil {
			return err
		}
		return write(cmd, c, http.MethodPatch, boundary.MemberPath(id), body)
	}}
	set.Flags().StringVar(&setCircle, "circle", "", "new member circle")
	set.Flags().StringVar(&setName, "name", "", "display name for the member")
	root.AddCommand(set)
	root.AddCommand(&cobra.Command{Use: "rm EMAIL", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		c, err := client(cmd.Context(), false)
		if err != nil {
			return err
		}
		id, err := resolve(cmd.Context(), args[0])
		if err != nil {
			return err
		}
		return write(cmd, c, http.MethodDelete, boundary.MemberPath(id), nil)
	}})
	root.AddCommand(&cobra.Command{Use: "of", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		c, err := client(cmd.Context(), true)
		if err != nil {
			return err
		}
		raw, err := c.Do(cmd.Context(), http.MethodGet, "/api/v1/members/of", nil)
		if err != nil {
			return err
		}
		if asJSON {
			_, err = fmt.Fprintln(cmd.OutOrStdout(), string(raw))
			return err
		}
		var env struct {
			Of []boundary.MemberOf `json:"of"`
		}
		if err = json.Unmarshal(raw, &env); err != nil {
			return err
		}
		for _, r := range env.Of {
			fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\t%t\n", r.ID, r.OwnerEmail, r.Status, r.Mutual)
		}
		return nil
	}})
	root.AddCommand(&cobra.Command{Use: "invitations", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		c, err := client(cmd.Context(), false)
		if err != nil {
			return err
		}
		raw, err := c.Do(cmd.Context(), http.MethodGet, "/api/v1/member/invitations", nil)
		if err != nil {
			return err
		}
		if asJSON {
			_, err = fmt.Fprintln(cmd.OutOrStdout(), string(raw))
			return err
		}
		var env struct {
			Invitations []boundary.Invitation `json:"invitations"`
		}
		if err = json.Unmarshal(raw, &env); err != nil {
			return err
		}
		for _, r := range env.Invitations {
			fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\n", r.ID, r.FromEmail, r.Status)
		}
		return nil
	}})
	root.AddCommand(&cobra.Command{Use: "check EMAIL", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		c, err := client(cmd.Context(), true)
		if err != nil {
			return err
		}
		rows, stale, err := c.List(cmd.Context())
		if err != nil {
			return err
		}
		result := map[string]any{"email": args[0], "allowed": false, "reason": "unknown", "stale": stale}
		for _, r := range rows {
			if strings.EqualFold(r.Email, args[0]) {
				result["circle"] = r.Circle
				result["status"] = r.Status
				result["mutual"] = r.Mutual
				switch {
				case stale:
					result["reason"] = "offline"
				case r.Status != "active":
					result["reason"] = "inactive"
				case !r.Mutual:
					result["reason"] = "not_mutual"
				default:
					result["allowed"] = true
					result["reason"] = "active_mutual"
				}
				break
			}
		}
		if asJSON {
			return output(cmd, result, "")
		}
		return output(cmd, nil, fmt.Sprintf("%s: %s (circle %v)", args[0], result["reason"], result["circle"]))
	}})
	for _, c := range root.Commands() {
		if c.Name() == "invite" || c.Name() == "accept" || c.Name() == "set" || c.Name() == "rm" {
			c.Flags().BoolVar(&dryRun, "dry-run", false, "print request without sending")
		}
	}
	return root
}

// memberCircle checks the client side of the circle rule (the master
// re-checks): a lowercase slug [a-z0-9-] of 1-32 chars; public and owner are
// reserved. family, friend, team and guest are only the defaults.
func memberCircle(s string, required bool) (string, error) {
	if s == "" && !required {
		return "guest", nil
	}
	const rule = "a lowercase slug [a-z0-9-] of 1-32 chars, e.g. family, friend, team, guest or your own name"
	if s == "public" || s == "owner" {
		return "", fmt.Errorf("member: circle %q is reserved; pick %s", s, rule)
	}
	if len(s) < 1 || len(s) > 32 {
		return "", fmt.Errorf("member: invalid circle %q (%d chars; want %s)", s, len(s), rule)
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return "", fmt.Errorf("member: invalid circle %q (use %s)", s, rule)
		}
	}
	return s, nil
}
