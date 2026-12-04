package social

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/secrets"
	"github.com/spf13/cobra"
)

func ownerProfileClient(ctx context.Context, master, name string) (*Client, error) {
	if strings.TrimSpace(name) == "" {
		return nil, errors.New("profile: give the owner credential's bashy secret name with --owner-secret")
	}
	httpClient := AccountHTTPClient()
	vault, err := (secrets.Config{}).ResolveContext(ctx)
	if err != nil {
		return nil, errors.New("profile: could not open bashy secret")
	}
	vault.HTTP = httpClient
	owner, err := vault.GetContext(ctx, name)
	owner = strings.TrimSpace(owner)
	if err != nil || owner == "" {
		return nil, errors.New("profile: could not read the owner credential from bashy secret")
	}
	// An explicit credential skips the paired and ambient bearer lookup.
	base, _ := fleet.ResolveMaster(master, owner)
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "::1" || u.Hostname() == "localhost"))) {
		return nil, errors.New("profile: invalid owner hub URL")
	}
	return &Client{BaseURL: base, Token: owner, HTTP: httpClient, namedOwner: true}, nil
}

// Errors from the vault and account hub can include arbitrary remote text.
func ownerProfileError(op string, err error) error {
	var profileErr *APIError
	var tokenErr *fleet.TokenError
	switch {
	case errors.As(err, &profileErr):
		return fmt.Errorf("profile: could not %s (HTTP %d)", op, profileErr.Status)
	case errors.As(err, &tokenErr):
		return fmt.Errorf("profile: could not %s (HTTP %d)", op, tokenErr.Status)
	default:
		return fmt.Errorf("profile: could not %s", op)
	}
}

func newProfileGrantCmd(master *string, asJSON, dryRun *bool) *cobra.Command {
	grant := &cobra.Command{Use: "grant", Short: "Manage redeemed profile write grants"}
	var ownerSecret string
	grant.PersistentFlags().StringVar(&ownerSecret, "owner-secret", "", "bashy secret name holding an independently authorized owner credential")
	_ = grant.MarkPersistentFlagRequired("owner-secret")

	list := &cobra.Command{Use: "list", Short: "List outstanding profile write grants", Args: cobra.NoArgs}
	revoke := &cobra.Command{Use: "revoke ID", Short: "Revoke a redeemed profile write grant by ID", Args: cobra.ExactArgs(1)}
	load := func(cmd *cobra.Command) (fleet.TokenClient, []fleet.TokenInfo, error) {
		if cmd.Flags().Changed("token") {
			return fleet.TokenClient{}, nil, errors.New("profile: use --owner-secret for grant management")
		}
		c, err := ownerProfileClient(cmd.Context(), *master, ownerSecret)
		if err != nil {
			return fleet.TokenClient{}, nil, err
		}
		client := fleet.TokenClient{BaseURL: c.BaseURL, Token: c.Token, HTTP: c.HTTP}
		rows, err := client.ListContext(cmd.Context())
		if err != nil {
			return client, nil, ownerProfileError("list write grants", err)
		}
		grants := []fleet.TokenInfo{}
		now := time.Now()
		for _, row := range rows {
			if len(row.Scopes) != 1 || row.Scopes[0] != profileScope {
				continue
			}
			if expiry, err := time.Parse(time.RFC3339, row.ExpiresAt); err == nil && !now.Before(expiry) {
				continue
			}
			if strings.Contains(row.ID, c.Token) || strings.Contains(row.Name, c.Token) ||
				strings.Contains(row.ExpiresAt, c.Token) || strings.Contains(row.Created, c.Token) {
				return client, nil, errors.New("profile: the hub returned invalid grant metadata")
			}
			grants = append(grants, row)
		}
		return client, grants, nil
	}
	list.RunE = func(cmd *cobra.Command, _ []string) error {
		_, rows, err := load(cmd)
		if err != nil {
			return err
		}
		if *asJSON {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(rows)
		}
		for _, row := range rows {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\n", row.ID, row.Name, row.ExpiresAt); err != nil {
				return err
			}
		}
		return nil
	}
	revoke.RunE = func(cmd *cobra.Command, args []string) error {
		id := args[0]
		if *dryRun {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]bool{"dry_run": true})
		}
		client, rows, err := load(cmd)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if row.ID != id {
				continue
			}
			if err := client.RevokeContext(cmd.Context(), id); err != nil {
				return ownerProfileError("revoke write grant", err)
			}
			if *asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]string{"revoked": id})
			}
			_, err := fmt.Fprintln(cmd.OutOrStdout(), "revoked", id)
			return err
		}
		return errors.New("profile: no outstanding profile write grant with that ID")
	}
	grant.AddCommand(list, revoke)
	return grant
}
