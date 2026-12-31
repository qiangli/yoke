package offer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/qiangli/coreutils/tool"
	"github.com/qiangli/yoke/mcp"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/usageledger"
	"github.com/spf13/cobra"
)

// errLedgerNoBase and errLedgerNoToken mark the missing configuration; the
// totals command matches them with errors.Is to reword the same fix.
var (
	errLedgerNoBase  = errors.New("offer ledger: no cloudbox base (set BASHY_CLOUDBOX_URL or pair this host)")
	errLedgerNoToken = errors.New("offer ledger: no account token (set BASHY_FLEET_TOKEN)")
)

// ledgerClient resolves the cloudbox base and account token the same way as
// other fleet clients: BASHY_CLOUDBOX_URL overrides fleet.PortalBase (the master: the ledger is not served by satellites),
// and the token is BASHY_FLEET_TOKEN (else BASHY_API_KEY).
func ledgerClient() (usageledger.Client, error) {
	base := strings.TrimSpace(os.Getenv("BASHY_CLOUDBOX_URL"))
	if base == "" {
		base = strings.TrimSpace(fleet.PortalBase())
	}
	if base == "" {
		return usageledger.Client{}, errLedgerNoBase
	}
	token := strings.TrimSpace(os.Getenv("BASHY_FLEET_TOKEN"))
	if token == "" {
		token = strings.TrimSpace(os.Getenv("BASHY_API_KEY"))
	}
	if token == "" {
		return usageledger.Client{}, errLedgerNoToken
	}
	return usageledger.Client{BaseURL: strings.TrimRight(base, "/"), Token: token}, nil
}

func parseLedgerTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("invalid time %q (want RFC3339 or YYYY-MM-DD)", s)
}

func newLedgerCmd() *cobra.Command {
	var host, toolName, peer, by, sinceS, untilS, side string
	var asJSON bool
	c := &cobra.Command{
		Use:   "ledger",
		Short: "query the cloudbox usage ledger for offered tools",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			switch by {
			case "", "tool", "member", "hour", "host":
			default:
				return fmt.Errorf("--by must be tool, member, hour or host")
			}
			switch side {
			case "", "caller", "offerer":
			default:
				return fmt.Errorf("--side must be caller")
			}
			since, err := parseLedgerTime(sinceS)
			if err != nil {
				return fmt.Errorf("--since: %w", err)
			}
			until, err := parseLedgerTime(untilS)
			if err != nil {
				return fmt.Errorf("--until: %w", err)
			}
			client, err := ledgerClient()
			if err != nil {
				return err
			}
			q := usageledger.Query{Since: since, Until: until, Host: host, Tool: toolName, Counterparty: peer, By: by, Side: side}
			ledger, raw, err := client.Ledger(c.Context(), q)
			if err != nil {
				return err
			}
			if asJSON {
				_, err := c.OutOrStdout().Write(raw)
				return err
			}
			for _, row := range ledger.Rows {
				key := ledgerRowKey(row, by)
				fmt.Fprintf(c.OutOrStdout(), "%s\t%d calls\t%v %s\tcaller %d calls %v %s\t%s\n",
					key, row.Calls, row.Units, row.Unit, row.CallerCalls, row.CallerUnits, row.Unit, row.Status)
			}
			return nil
		},
	}
	c.Flags().StringVar(&host, "host", "", "filter by offerer host")
	c.Flags().StringVar(&toolName, "tool", "", "filter by tool name")
	c.Flags().StringVar(&peer, "peer", "", "filter by counterparty (member:EMAIL or peer:NAME)")
	c.Flags().StringVar(&by, "by", "", "group by tool, member, hour or host (default tool)")
	c.Flags().StringVar(&sinceS, "since", "", "start of window (RFC3339 or YYYY-MM-DD)")
	c.Flags().StringVar(&untilS, "until", "", "end of window (RFC3339 or YYYY-MM-DD)")
	c.Flags().StringVar(&side, "side", "", "side: caller for own caller-side rows")
	c.Flags().BoolVar(&asJSON, "json", false, "print the dhnt-usage-ledger-v1 document unchanged")
	c.AddCommand(newLedgerTotalsCmd())
	return c
}

func ledgerRowKey(row usageledger.LedgerRow, by string) string {
	switch by {
	case "member":
		if row.Counterparty != "" {
			return row.Counterparty
		}
	case "hour":
		if row.Hour != "" {
			return row.Hour
		}
	case "host":
		if row.Host != "" {
			return row.Host
		}
	}
	parts := make([]string, 0, 4)
	for _, p := range []string{row.Host, row.Tool, row.Counterparty, row.Hour} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, " ")
}

// MCPLedgerCommand is the typed MCP tool `offer_ledger`: the same ledger
// query as `bashy offer ledger --json`, arguments bound by schema.
func MCPLedgerCommand() mcp.RegisteredCommand {
	return mcp.RegisteredCommand{
		Name:     "offer_ledger",
		Synopsis: "query the cloudbox usage ledger for offered tools",
		Usage: "Queries GET /api/v1/usage/ledger (dhnt-usage-ledger-v1) for payment calculation. " +
			"All arguments are optional; by groups rows (tool default). Output: the dhnt-usage-ledger-v1 JSON document.",
		Schema: &tool.ArgSchema{Flags: []tool.ArgFlag{
			{Name: "host"},
			{Name: "tool"},
			{Name: "peer"},
			{Name: "by", Enum: []string{"tool", "member", "hour", "host"}},
			{Name: "since"},
			{Name: "until"},
			{Name: "side"},
		}},
		Effects: []string{"net", "read"},
		Run: func(ctx context.Context, argv []string, stdin, _ string) (string, string, int) {
			cmd := newLedgerCmd()
			cmd.SetContext(ctx)
			var out, errb bytes.Buffer
			cmd.SetArgs(append([]string{"--json"}, argv...))
			cmd.SetIn(strings.NewReader(stdin))
			cmd.SetOut(&out)
			cmd.SetErr(&errb)
			cmd.SilenceErrors = true
			cmd.SilenceUsage = true
			if err := cmd.Execute(); err != nil {
				fmt.Fprintln(&errb, err)
				return out.String(), errb.String(), 1
			}
			return out.String(), errb.String(), 0
		},
	}
}
