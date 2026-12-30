package offer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/qiangli/yoke/pkg/broker"
	"github.com/qiangli/yoke/pkg/broker/door"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/toolcmd"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

var outpostRun = func(ctx context.Context, args ...string) ([]byte, error) {
	c := exec.CommandContext(ctx, "outpost", args...)
	var stderr bytes.Buffer
	c.Stderr = &stderr
	out, err := c.Output()
	if err != nil {
		return nil, fmt.Errorf("outpost %s: %v: %s", strings.Join(args[:min(len(args), 3)], " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// NewOfferCmd builds the owner-facing offer noun.
func NewOfferCmd() *cobra.Command { return NewWorkOfferCmd("") }

// NewWorkOfferCmd binds a registered work command to its local offering.
// Only the local set publisher supplies a generation.
func NewWorkOfferCmd(generation string) *cobra.Command {
	var circles, groups, emails, tags []string
	var limit uint64
	var duration time.Duration
	var tokenCap int64
	var asJSON, owner, shareAgent bool
	cmd := &cobra.Command{Use: "offer NAME", Short: "share a typed model, tool or agent call through a gated app", Args: cobra.ExactArgs(1), SilenceUsage: true}
	cmd.RunE = func(c *cobra.Command, args []string) error {
		name := args[0]
		if !broker.ValidPeerName(name) {
			return fmt.Errorf("invalid offer name %q", name)
		}
		if alone, err := setShareAgent(c, name, shareAgent); alone || err != nil {
			return err
		}
		if owner == (len(circles)+len(groups)+len(emails) > 0) {
			return errors.New("choose --owner alone or share with --circle, --group or --email. See bashy offer --help")
		}
		if duration < 0 {
			return errors.New("--for must be positive")
		}
		work := strings.HasPrefix(name, "work-worker-") || strings.HasPrefix(name, "work-sprint-")
		if work != (generation != "") || (strings.HasPrefix(name, "work-worker-") && !owner) {
			return errors.New("publish scoped work through bashy remote work offer --help")
		}
		d, err := Offerable(fleet.New(), name)
		if err != nil {
			return err
		}
		if d.Class == "agent" && tokenCap <= 0 {
			return errors.New("agent offer requires --token-cap")
		}
		if d.Class != "agent" && tokenCap != 0 {
			return errors.New("--token-cap applies only to agent offers")
		}
		if work {
			// A mounted tool must be reaccepted when the owner changes its binding.
			d = d.WithTags("set-" + generation)
			d.Output = &jsonschema.Schema{Type: "object"}
		}
		if !owner && !work {
			if startsAgent(fleet.New(), d) {
				if !shareAgent {
					return fmt.Errorf("%s starts an agent on this computer: the people you share it with give it its task, and it can read your files. To share it all the same, run: %s --share-agent", name, offerLine(c, name))
				}
				fmt.Fprintf(c.ErrOrStderr(), "warning: %s\n", agentWarning(name))
			} else if _, registered := fleet.New().Command(name); registered {
				fmt.Fprintf(c.ErrOrStderr(), "note: if %s starts an agent inside, that agent can read files on this computer for the people you share it with; bashy cannot see that\n", name)
			}
		}
		d = d.WithTags(tags...)
		digest, err := d.Digest()
		if err != nil {
			return err
		}
		definition, err := json.Marshal(d)
		if err != nil {
			return err
		}
		rec := broker.OfferRecord{Name: name, Definition: definition, Digest: digest, Limit: limit, TokenCap: tokenCap, ShareAgent: shareAgent}
		rec.WorkSet = generation
		rec.Audience.Owner = owner
		rec.Audience.Circles, rec.Audience.Groups, rec.Audience.Emails = circles, groups, emails
		if duration > 0 {
			rec.Expires = time.Now().Add(duration).UTC()
		}
		dir, err := broker.OffersDir()
		if err != nil {
			return err
		}
		if _, err := broker.LoadOffer(dir, name); err == nil {
			return fmt.Errorf("offer %s already exists; stop it before changing its audience", name)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		app := "offer-" + name
		if err := ensureApp(c.Context(), app); err != nil {
			return err
		}
		secret, err := outpostRun(c.Context(), "apps", "secret", app)
		if err != nil {
			return err
		}
		rec.SSOSecret = strings.TrimSpace(string(secret))
		if rec.SSOSecret == "" {
			return errors.New("outpost returned no app secret")
		}
		for _, pair := range []struct {
			flag   string
			values []string
		}{{"--circle", circles}, {"--group", groups}, {"--email", emails}} {
			for _, value := range pair.values {
				if _, err := outpostRun(c.Context(), "apps", "share", app, pair.flag, value); err != nil {
					return err
				}
			}
		}
		if err := broker.SaveOffer(dir, rec); err != nil {
			return err
		}
		if asJSON {
			return json.NewEncoder(c.OutOrStdout()).Encode(map[string]any{"name": name, "class": d.Class, "unit": d.Unit, "digest": digest, "audience": rec.Audience, "share_agent": rec.ShareAgent, "consumer": "bashy remote call HOST " + name})
		}
		fmt.Fprintf(c.OutOrStdout(), "offered %s (%s, %s); post: bashy remote call HOST %s\n", name, d.Class, d.Unit, name)
		return nil
	}
	cmd.Flags().BoolVar(&owner, "owner", false, "only the verified owner account")
	cmd.Flags().StringSliceVar(&circles, "circle", nil, "audience circle")
	cmd.Flags().StringSliceVar(&groups, "group", nil, "audience group")
	cmd.Flags().StringSliceVar(&emails, "email", nil, "audience email")
	cmd.Flags().Uint64Var(&limit, "limit", 0, "usage limit in the offer's unit")
	cmd.Flags().DurationVar(&duration, "for", 0, "offer lifetime")
	cmd.Flags().Int64Var(&tokenCap, "token-cap", 0, "agent total token cap")
	cmd.Flags().BoolVar(&shareAgent, "share-agent", false, "let other people start this agent; it can read files on this computer. Alone it changes an existing offer (=false switches off)")
	cmd.Flags().StringSliceVar(&tags, "tag", nil, "definition tag")
	cmd.Flags().BoolVar(&asJSON, "json", false, "machine-readable result")
	cmd.AddCommand(newListCmd(), newStopCmd(), newOfferUsageCmd(false), newLedgerCmd())
	return cmd
}

func agentWarning(name string) string {
	return fmt.Sprintf("other people can now start an agent with %s on this computer. Their words are its task, and it can read files here. Switch it off with: bashy offer %s --share-agent=false", name, name)
}

// setShareAgent switches an existing offer when --share-agent is given alone.
func setShareAgent(c *cobra.Command, name string, on bool) (alone bool, err error) {
	alone = c.Flags().Changed("share-agent")
	c.Flags().Visit(func(f *pflag.Flag) { alone = alone && (f.Name == "share-agent" || f.Name == "json") })
	if !alone {
		return false, nil
	}
	dir, err := broker.OffersDir()
	if err != nil {
		return true, err
	}
	rec, err := broker.LoadOffer(dir, name)
	if errors.Is(err, os.ErrNotExist) {
		return true, fmt.Errorf("no offer %s yet. Share it with --circle, --group or --email. See bashy offer --help", name)
	} else if err != nil {
		return true, err
	}
	rec.ShareAgent = on
	if err := broker.SaveOffer(dir, rec); err != nil {
		return true, err
	}
	if on {
		fmt.Fprintf(c.ErrOrStderr(), "warning: %s\n", agentWarning(name))
	}
	if asJSON, _ := c.Flags().GetBool("json"); asJSON {
		return true, json.NewEncoder(c.OutOrStdout()).Encode(map[string]any{"name": name, "share_agent": on})
	}
	fmt.Fprintf(c.OutOrStdout(), "offer %s: share-agent=%t\n", name, on)
	return true, nil
}

// offerLine is the command as the owner gave it, ready to run again.
func offerLine(c *cobra.Command, name string) string {
	line := "bashy offer " + name
	c.Flags().Visit(func(f *pflag.Flag) {
		values := []string{f.Value.String()}
		if s, ok := f.Value.(pflag.SliceValue); ok {
			values = s.GetSlice()
		}
		for _, v := range values {
			if f.Name == "share-agent" {
				continue
			}
			if v == "" || strings.Trim(v, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._@+:-") != "" {
				v = "'" + strings.ReplaceAll(v, "'", `'\''`) + "'"
			}
			line += " --" + f.Name + "=" + v
		}
	})
	return line
}

func ensureApp(ctx context.Context, app string) error {
	out, err := outpostRun(ctx, "apps", "list", "--json")
	if err != nil {
		return err
	}
	var listing struct {
		Apps []struct {
			Name         string `json:"name"`
			Host         string `json:"host"`
			Port         int    `json:"port"`
			BasePath     string `json:"base_path"`
			Enabled      bool   `json:"enabled"`
			RequireLogin bool   `json:"require_login"`
			Trust        bool   `json:"trust_cloud_identity"`
		} `json:"apps"`
	}
	if err := json.Unmarshal(out, &listing); err != nil {
		return err
	}
	for _, a := range listing.Apps {
		if a.Name == app {
			ip := net.ParseIP(a.Host)
			if !a.RequireLogin || !a.Trust || !a.Enabled || a.Port != door.Port() || a.BasePath != "" || !(a.Host == "localhost" || (ip != nil && ip.IsLoopback())) {
				return fmt.Errorf("app %s exists without the gated loopback door target", app)
			}
			return nil
		}
	}
	_, err = outpostRun(ctx, "apps", "add", app, "--url", door.BaseURL(), "--require-login", "--trust-cloud-identity")
	return err
}

func newListCmd() *cobra.Command {
	var asJSON bool
	c := &cobra.Command{Use: "list", Short: "list registered offers", RunE: func(c *cobra.Command, _ []string) error {
		dir, err := broker.OffersDir()
		if err != nil {
			return err
		}
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			entries = nil
		} else if err != nil {
			return err
		}
		rows := make([]map[string]any, 0)
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			r, err := broker.LoadOffer(dir, strings.TrimSuffix(e.Name(), ".json"))
			if err != nil {
				return err
			}
			var d ToolDefinition
			if err := json.Unmarshal(r.Definition, &d); err != nil {
				return err
			}
			row := map[string]any{"name": r.Name, "class": d.Class, "unit": d.Unit, "digest": r.Digest, "audience": r.Audience, "share_agent": r.ShareAgent}
			if !r.ShareAgent && !r.Audience.Owner && r.WorkSet == "" && !strings.HasPrefix(r.Name, "files-") && startsAgent(fleet.New(), d) {
				row["stopped"] = "starts an agent; to let other people use it run: bashy offer " + r.Name + " --share-agent"
			}
			rows = append(rows, row)
		}
		if asJSON {
			return json.NewEncoder(c.OutOrStdout()).Encode(rows)
		}
		for _, row := range rows {
			fmt.Fprintf(c.OutOrStdout(), "%s\t%s\t%s\t%s\n", row["name"], row["class"], row["unit"], row["digest"])
			if why, ok := row["stopped"]; ok {
				fmt.Fprintf(c.OutOrStdout(), "\tstopped: %s\n", why)
			}
		}
		return nil
	}}
	c.Flags().BoolVar(&asJSON, "json", false, "machine-readable listing")
	return c
}

func newStopCmd() *cobra.Command {
	return &cobra.Command{Use: "stop NAME", Args: cobra.ExactArgs(1), RunE: func(c *cobra.Command, args []string) error {
		dir, err := broker.OffersDir()
		if err != nil {
			return err
		}
		if _, err := broker.LoadOffer(dir, args[0]); err != nil {
			return err
		}
		if _, err := outpostRun(c.Context(), "apps", "rm", "offer-"+args[0]); err != nil {
			return err
		}
		return os.Remove(filepath.Join(dir, args[0]+".json"))
	}}
}

// RemoteSubcommands are mounted under bashy's existing remote noun.
// The options configure the catalog a mount is written to (the embedding
// shell passes its reserved names so a mount cannot shadow a shipped verb).
func RemoteSubcommands(opts ...fleet.Option) []*cobra.Command {
	return []*cobra.Command{newRemoteCallCmd(), newRemoteAddCmd(opts), newRemoteRemoveCmd(opts), newRemoteListCmd(opts), newOfferUsageCmd(true, opts...)}
}

func newRemoteCallCmd() *cobra.Command {
	c := &cobra.Command{Use: "call HOST NAME [--ARG value ...]", Short: "call a remote typed offer", Args: cobra.MinimumNArgs(2), DisableFlagParsing: true, RunE: func(c *cobra.Command, argv []string) error {
		host, name := argv[0], argv[1]
		if !broker.ValidPeerName(host) || !broker.ValidPeerName(name) {
			return errors.New("invalid remote host or offer name")
		}
		var definition bool
		var flags []string
		var requestID string
		for i := 2; i < len(argv); i++ {
			arg := argv[i]
			if arg == "--request-id" || strings.HasPrefix(arg, "--request-id=") {
				_, id, inline := strings.Cut(arg, "=")
				if !inline && i+1 < len(argv) {
					i++
					id = argv[i]
				}
				if requestID != "" || !broker.ValidPeerName(id) {
					return errors.New("use one --request-id with a lowercase identifier, for example --request-id task-1")
				}
				requestID = id
				continue
			}
			if arg == "--json" {
				continue
			} else if arg == "--definition" {
				definition = true
			} else {
				flags = append(flags, arg)
			}
		}
		base, credential, err := remoteEndpoint(c.Context(), host, name)
		if err != nil {
			return err
		}
		// Set when this call runs through a mounted record (mount.go).
		pinned := pinnedDigest(host, name)
		client := &http.Client{Timeout: 30 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		request := func(method, suffix string, body []byte) ([]byte, error) {
			req, err := http.NewRequestWithContext(c.Context(), method, base+suffix, bytes.NewReader(body))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Authorization", "Bearer "+credential)
			req.Header.Set("Content-Type", "application/json")
			if pinned != "" {
				req.Header.Set(broker.OfferDigestHeader, pinned)
			}
			resp, err := client.Do(req)
			if err != nil {
				return nil, err
			}
			defer resp.Body.Close()
			if method == http.MethodPost && resp.StatusCode/100 == 2 {
				return nil, copyRemoteResult(c.OutOrStdout(), host, resp)
			}
			data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			if err != nil {
				return nil, err
			}
			if resp.StatusCode >= 300 {
				return nil, remoteOfferError(host, name, resp.StatusCode, data)
			}
			return data, nil
		}
		data, err := request("GET", "?definition", nil)
		if err != nil {
			return err
		}
		if err := rememberRemoteDefinition(data); err != nil {
			return err
		}
		if definition {
			_, err = c.OutOrStdout().Write(data)
			return err
		}
		var meta struct {
			Definition ToolDefinition `json:"definition"`
			Digest     string         `json:"digest"`
		}
		if err := json.Unmarshal(data, &meta); err != nil {
			return err
		}
		if pinned != "" && meta.Digest != pinned {
			return digestChanged(host, name, pinned, meta.Digest)
		}
		args, err := parseRemoteArgs(meta.Definition, flags)
		if err != nil {
			return err
		}
		payload := map[string]any{"args": args}
		if requestID != "" {
			payload["request_id"] = requestID
		}
		body, _ := json.Marshal(payload)
		_, err = request("POST", "", body)
		return err
	}}
	// Parsing stays manual (the offer's own flags pass through); these are
	// declared so the front door and help know the call speaks --json.
	c.Flags().Bool("json", false, "print the JSON result (the output is always JSON)")
	c.Flags().String("request-id", "", "retry identifier remembered for 24 hours")
	c.Flags().Bool("definition", false, "print the offer's typed definition instead of calling it")
	return c
}

func parseRemoteArgs(d ToolDefinition, flags []string) (map[string]any, error) {
	props, _ := d.Input["properties"].(map[string]any)
	args := map[string]any{}
	for i := 0; i < len(flags); i++ {
		if !strings.HasPrefix(flags[i], "--") {
			return nil, errors.New("remote call arguments must be --ARG value pairs")
		}
		// A typed tool call spells a true boolean as a bare --ARG and may
		// spell any value as --ARG=value; both bind like --ARG value.
		key, text, inline := strings.Cut(strings.TrimPrefix(flags[i], "--"), "=")
		prop, ok := props[key].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("unknown argument %q", key)
		}
		switch {
		case inline:
		case prop["type"] == "boolean" && (i+1 >= len(flags) || strings.HasPrefix(flags[i+1], "--")):
			text = "true"
		case i+1 >= len(flags):
			return nil, errors.New("remote call arguments must be --ARG value pairs")
		default:
			i++
			text = flags[i]
		}
		var val any = text
		switch prop["type"] {
		case "integer":
			n, err := strconv.ParseInt(text, 10, 64)
			if err != nil {
				return nil, err
			}
			val = n
		case "number":
			n, err := strconv.ParseFloat(text, 64)
			if err != nil {
				return nil, err
			}
			val = n
		case "boolean":
			b, err := strconv.ParseBool(text)
			if err != nil {
				return nil, err
			}
			val = b
		}
		args[key] = val
	}
	if err := validateInput(d, args); err != nil {
		return nil, err
	}
	return args, nil
}

var errRemoteSignIn = errors.New("this host is not signed in to the selected server. Run bashy login")

func remoteOfferError(host, name string, status int, data []byte) error {
	if status == http.StatusNotFound {
		return fmt.Errorf("%s has no offer named %s. On %s run bashy offer list --json", host, name, host)
	}
	return fmt.Errorf("remote offer: HTTP %d: %s", status, strings.TrimSpace(string(data)))
}

func remoteEndpoint(ctx context.Context, host, name string) (string, string, error) {
	peer, peerErr := toolcmd.LoadPeer(host)
	if peerErr == nil {
		return strings.TrimRight(peer.URL, "/") + "/offers/" + name, peer.Credential, nil
	}
	if !errors.Is(peerErr, toolcmd.ErrUnknownPeer) {
		return "", "", peerErr
	}
	// The satellite endpoint is explicit to avoid sending the account token
	// to a guessed origin. An attachment may provide this URL in a later mount.
	base := strings.TrimSpace(os.Getenv("BASHY_SATELLITE_URL"))
	if base == "" {
		base = fleet.CoordinationBase()
	}
	if base == "" {
		return "", "", errRemoteSignIn
	}
	url := strings.TrimRight(base, "/") + "/matrix/h/" + host + "/app/offer-" + name + "/offers/" + name
	parsed, err := fleet.ParseSatelliteAppBase(url)
	if err != nil {
		return "", "", err
	}
	account := strings.TrimSpace(os.Getenv("BASHY_FLEET_TOKEN"))
	if account == "" && parsed.Satellite == fleet.CoordinationBase() {
		_, account = fleet.ResolveCloud(parsed.Satellite, "")
	}
	if account == "" {
		return "", "", errRemoteSignIn
	}
	source := fleet.SatelliteTokenSource{Client: fleet.SatelliteClient{BaseURL: parsed.Satellite, Token: account}}
	token, err := source.Token(ctx)
	return parsed.URL, token, err
}
