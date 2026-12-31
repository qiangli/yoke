package offer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/coreutils/tool"
	"github.com/qiangli/yoke/mcp"
	"github.com/qiangli/yoke/pkg/usageledger"
	"github.com/spf13/cobra"
)

// The account usage totals read (`bashy offer ledger totals`, the typed MCP
// tool offer_usage_totals): one record per account by day or month and meter,
// the same document the usage card renders. The all-accounts views are the
// super admin's; the service refuses them to everybody else.

const (
	totalsByDay   = "day"
	totalsByMonth = "month"
)

// totalsConfigError rewords a missing client configuration so the error names
// the fix; nil passes the error through unchanged.
func totalsConfigError(err error) error {
	switch {
	case errors.Is(err, errLedgerNoBase):
		return fmt.Errorf("offer ledger totals: set BASHY_CLOUDBOX_URL or pair this host with bashy outpost pair")
	case errors.Is(err, errLedgerNoToken):
		return fmt.Errorf("offer ledger totals: set BASHY_FLEET_TOKEN to an account token with usage:read scope")
	}
	return nil
}

func newLedgerTotalsCmd() *cobra.Command {
	var by, from, to, account, sort, order string
	var all, asJSON, asCSV bool
	var page, perPage int
	c := &cobra.Command{
		Use:   "totals",
		Short: "read account usage totals by day or month and meter",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			// Flags first: an invalid flag names the fix and makes no request.
			switch by {
			case "", totalsByDay, totalsByMonth:
			default:
				return fmt.Errorf("--by must be day or month")
			}
			if by == "" {
				by = totalsByDay
			}
			window := func(flag, value string) (string, error) {
				value = strings.TrimSpace(value)
				if value == "" {
					return "", nil
				}
				want, layout := "YYYY-MM-DD", "2006-01-02"
				if by == totalsByMonth {
					want, layout = "YYYY-MM", "2006-01"
				}
				if _, err := time.Parse(layout, value); err != nil {
					return "", fmt.Errorf("%s %q is invalid; want %s", flag, value, want)
				}
				return value, nil
			}
			from, err := window("--from", from)
			if err != nil {
				return err
			}
			to, err := window("--to", to)
			if err != nil {
				return err
			}
			if all && account != "" {
				return fmt.Errorf("--all reads every account and --account <account-id> reads one; use one or the other")
			}
			if asJSON && asCSV {
				return fmt.Errorf("--json writes the raw document and --csv writes CSV; use one or the other")
			}
			switch order {
			case "", "asc", "desc":
			default:
				return fmt.Errorf("--order must be asc or desc")
			}
			if page < 0 {
				return fmt.Errorf("--page must be 1 or greater")
			}
			if perPage < 0 {
				return fmt.Errorf("--per-page must be 1 or greater")
			}
			for _, f := range []struct {
				name string
				used bool
			}{
				{"--sort", c.Flags().Changed("sort")},
				{"--order", c.Flags().Changed("order")},
				{"--page", c.Flags().Changed("page")},
				{"--per-page", c.Flags().Changed("per-page")},
			} {
				if !all && f.used {
					return fmt.Errorf("%s sorts and pages the all-accounts list; rerun with --all", f.name)
				}
			}
			client, err := ledgerClient()
			if err != nil {
				if fixed := totalsConfigError(err); fixed != nil {
					return fixed
				}
				return err
			}
			q := usageledger.TotalsQuery{By: by, From: from, To: to, Sort: sort, Order: order, Page: page, PerPage: perPage}
			if asCSV {
				q.Format = "csv"
			}
			// The super admin routes answer 403 without the rights and 404 to
			// non-operators; every refusal names the fix.
			refusal := func(err error, allView bool) error {
				var apiErr *usageledger.APIError
				if !errors.As(err, &apiErr) {
					return err
				}
				switch {
				case apiErr.Status == http.StatusUnauthorized:
					return fmt.Errorf("token rejected (HTTP 401); set BASHY_FLEET_TOKEN to a valid account token with usage:read scope")
				case apiErr.Status == http.StatusForbidden && (allView || account != ""):
					return fmt.Errorf("refused (HTTP 403); all-accounts usage requires super admin rights")
				case apiErr.Status == http.StatusForbidden:
					return fmt.Errorf("refused (HTTP 403); use a token with usage:read scope in BASHY_FLEET_TOKEN")
				case apiErr.Status == http.StatusNotFound && allView:
					return fmt.Errorf("refused (HTTP 404); all-accounts usage requires super admin rights")
				case apiErr.Status == http.StatusNotFound && account != "":
					return fmt.Errorf("not found or refused (HTTP 404); check account id %s and ensure your credentials have super admin rights", account)
				}
				return err
			}
			writeRaw := func(raw []byte) error {
				_, err := c.OutOrStdout().Write(raw)
				return err
			}
			switch {
			case all:
				v, raw, err := client.AccountsTotals(c.Context(), q)
				if err := refusal(err, true); err != nil {
					return err
				}
				if asJSON || asCSV {
					return writeRaw(raw)
				}
				printAccountsTotals(c.OutOrStdout(), v)
			case account != "":
				v, raw, err := client.AccountTotals(c.Context(), account, q)
				if err := refusal(err, false); err != nil {
					return err
				}
				if asJSON || asCSV {
					return writeRaw(raw)
				}
				printPeriodTotals(c.OutOrStdout(), v)
			default:
				v, raw, err := client.Totals(c.Context(), q)
				if err := refusal(err, false); err != nil {
					return err
				}
				switch {
				case asJSON:
					return writeRaw(raw)
				case asCSV:
					printOwnTotalsCSV(c.OutOrStdout(), v)
				default:
					printPeriodTotals(c.OutOrStdout(), v)
				}
			}
			return nil
		},
	}
	c.Flags().StringVar(&by, "by", "day", "group by day or month")
	c.Flags().StringVar(&from, "from", "", "start of window (YYYY-MM-DD, or YYYY-MM with --by month)")
	c.Flags().StringVar(&to, "to", "", "end of window (YYYY-MM-DD, or YYYY-MM with --by month)")
	c.Flags().BoolVar(&all, "all", false, "list the totals of every account (super admin)")
	c.Flags().StringVar(&account, "account", "", "read one account's totals by id (super admin)")
	c.Flags().StringVar(&sort, "sort", "", "meter the all-accounts list is sorted by")
	c.Flags().StringVar(&order, "order", "", "sort order of the all-accounts list: asc or desc")
	c.Flags().IntVar(&page, "page", 0, "page of the all-accounts list (1-based)")
	c.Flags().IntVar(&perPage, "per-page", 0, "accounts per page of the all-accounts list")
	c.Flags().BoolVar(&asJSON, "json", false, "print the totals document unchanged")
	c.Flags().BoolVar(&asCSV, "csv", false, "print CSV (own totals assembled here, super admin views from the service)")
	return c
}

// totalsLabel is the label the service counts a meter under ("successful
// requests"), falling back to the meter name.
func totalsLabel(counted map[string]string, meter string) string {
	if label := counted[meter]; label != "" {
		return label
	}
	return meter
}

// totalsPeriodKey renders a period start as YYYY-MM-DD or, for months,
// YYYY-MM — the same form in the totals lines and the CSV.
func totalsPeriodKey(start time.Time, by string) string {
	if by == totalsByMonth {
		return start.UTC().Format("2006-01")
	}
	return start.UTC().Format("2006-01-02")
}

// totalsNote repeats what the service says is not counted yet, for as long as
// relay-server use is missing from the totals.
func totalsNote(out io.Writer, included bool, note string) {
	if !included && note != "" {
		fmt.Fprintf(out, "note: %s\n", note)
	}
}

// printPeriodTotals writes the own or single-account view: one line per
// period, a sum line, then the note.
func printPeriodTotals(out io.Writer, v usageledger.TotalsView) {
	for _, p := range v.Periods {
		cells := []string{totalsPeriodKey(p.Start, v.By)}
		for _, m := range v.Meters {
			cells = append(cells, fmt.Sprintf("%s=%d", totalsLabel(v.Counted, m), p.Totals[m]))
		}
		fmt.Fprintln(out, strings.Join(cells, "\t"))
	}
	cells := []string{"sum"}
	for _, m := range v.Meters {
		cells = append(cells, fmt.Sprintf("%s=%d", totalsLabel(v.Counted, m), v.Sums[m]))
	}
	fmt.Fprintln(out, strings.Join(cells, "\t"))
	totalsNote(out, v.RelayServersIncluded, v.Note)
}

// printAccountsTotals writes the all-accounts view: one line per account, an
// all-accounts sum line, then the note.
func printAccountsTotals(out io.Writer, v usageledger.AccountsTotalsView) {
	for _, row := range v.Rows {
		who := row.Email
		if row.Deleted || who == "" {
			who = "(deleted)"
		}
		cells := []string{row.AccountID, who}
		for _, m := range v.Meters {
			cells = append(cells, fmt.Sprintf("%s=%d", totalsLabel(v.Counted, m), row.Totals[m]))
		}
		fmt.Fprintln(out, strings.Join(cells, "\t"))
	}
	cells := []string{"all accounts"}
	for _, m := range v.Meters {
		cells = append(cells, fmt.Sprintf("%s=%d", totalsLabel(v.Counted, m), v.Sums[m]))
	}
	fmt.Fprintln(out, strings.Join(cells, "\t"))
	totalsNote(out, v.RelayServersIncluded, v.Note)
}

// totalsCSVEscape prefixes any non-empty cell that a spreadsheet would read as
// a formula with an apostrophe, matching the service's own CSV export.
func totalsCSVEscape(cell string) string {
	if cell == "" {
		return cell
	}
	switch cell[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + cell
	}
	return cell
}

func totalsCSVRow(out io.Writer, cells []string) {
	escaped := make([]string, len(cells))
	for i, cell := range cells {
		escaped[i] = totalsCSVEscape(cell)
	}
	fmt.Fprintln(out, strings.Join(escaped, ","))
}

// printOwnTotalsCSV writes the own view as CSV: account_id, period_start and
// one column per meter, one row per period, then the sum row.
func printOwnTotalsCSV(out io.Writer, v usageledger.TotalsView) {
	totalsCSVRow(out, append([]string{"account_id", "period_start"}, v.Meters...))
	for _, p := range v.Periods {
		row := []string{v.AccountID, totalsPeriodKey(p.Start, v.By)}
		for _, m := range v.Meters {
			row = append(row, strconv.FormatInt(p.Totals[m], 10))
		}
		totalsCSVRow(out, row)
	}
	row := []string{v.AccountID, "sum"}
	for _, m := range v.Meters {
		row = append(row, strconv.FormatInt(v.Sums[m], 10))
	}
	totalsCSVRow(out, row)
}

// MCPTotalsCommand is the typed MCP tool offer_usage_totals: the same totals
// read as `bashy offer ledger totals --json/--csv`, arguments bound by schema.
func MCPTotalsCommand() mcp.RegisteredCommand {
	return mcp.RegisteredCommand{
		Name:     "offer_usage_totals",
		Synopsis: "read account usage totals by day or month and meter",
		Usage: "Reads the account usage totals record (dhnt-usage-totals-v1) behind the usage card: totals per meter by day or month. " +
			"all=true lists every account and account=<id> reads one account; both need super admin rights and the service refuses everybody else. " +
			"Output: the JSON document, or CSV when format=csv.",
		Schema: &tool.ArgSchema{Flags: []tool.ArgFlag{
			{Name: "by", Enum: []string{"day", "month"}},
			{Name: "from"},
			{Name: "to"},
			{Name: "all", Type: "bool"},
			{Name: "account"},
			{Name: "sort"},
			{Name: "order", Enum: []string{"asc", "desc"}},
			{Name: "page", Type: "int"},
			{Name: "per_page", Type: "int"},
			{Name: "format", Enum: []string{"json", "csv"}},
		}},
		Effects: []string{"net", "read"},
		Run: func(ctx context.Context, argv []string, stdin, _ string) (string, string, int) {
			// Map the schema names onto the command's flags and run the very
			// same command the terminal runs: per_page is spelled --per-page
			// there, and format chooses the tool's two output modes.
			args := make([]string, 0, len(argv)+1)
			csv := false
			for i := 0; i < len(argv); i++ {
				switch a := argv[i]; {
				case a == "--format" && i+1 < len(argv):
					csv = argv[i+1] == "csv"
					i++
				case strings.HasPrefix(a, "--format="):
					csv = strings.TrimPrefix(a, "--format=") == "csv"
				case a == "--per_page" && i+1 < len(argv):
					args = append(args, "--per-page", argv[i+1])
					i++
				case strings.HasPrefix(a, "--per_page="):
					args = append(args, "--per-page="+strings.TrimPrefix(a, "--per_page="))
				default:
					args = append(args, a)
				}
			}
			if csv {
				args = append(args, "--csv")
			} else {
				args = append(args, "--json")
			}
			cmd := newLedgerTotalsCmd()
			cmd.SetContext(ctx)
			var out, errb bytes.Buffer
			cmd.SetArgs(args)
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
