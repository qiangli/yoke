package usageledger

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// The usage totals records: one document per account (totals by day or month
// and meter, the same record the usage card renders) and the super admin's
// view across all accounts. Terminal, page card and assistant share them.
const (
	TotalsSchema         = "dhnt-usage-totals-v1"
	AccountsTotalsSchema = "dhnt-usage-accounts-v1"

	TotalsPath           = "/api/v1/usage/totals"
	SuperadminTotalsPath = "/api/superadmin/usage"
)

// TotalsQuery selects the totals window. By is "day" (the service's default)
// or "month"; From and To are YYYY-MM-DD or, for months, YYYY-MM. Sort, Order,
// Page and PerPage apply to the all-accounts route only; Format ("csv") asks
// the super admin routes for CSV. Zero values are omitted from the query.
type TotalsQuery struct {
	By      string
	From    string
	To      string
	Sort    string
	Order   string
	Page    int
	PerPage int
	Format  string
}

// Values encodes q as URL query parameters.
func (q TotalsQuery) Values() url.Values {
	v := url.Values{}
	set := func(k, s string) {
		if s != "" {
			v.Set(k, s)
		}
	}
	set("by", q.By)
	set("from", q.From)
	set("to", q.To)
	set("sort", q.Sort)
	set("order", q.Order)
	if q.Page > 0 {
		v.Set("page", strconv.Itoa(q.Page))
	}
	if q.PerPage > 0 {
		v.Set("per_page", strconv.Itoa(q.PerPage))
	}
	set("format", q.Format)
	return v
}

// TotalsPeriod is one day or month of usage with a total per meter.
type TotalsPeriod struct {
	Start  time.Time        `json:"start"`
	Totals map[string]int64 `json:"totals"`
}

// TotalsView is the usage totals record for one account. Meters lists the
// meter names and Counted maps each to the label it is counted under; Note
// says what is not included yet while RelayServersIncluded is false.
type TotalsView struct {
	Schema               string            `json:"schema"`
	AccountID            string            `json:"account_id"`
	Email                string            `json:"email,omitempty"`
	Deleted              bool              `json:"deleted,omitempty"`
	By                   string            `json:"by"`
	From                 time.Time         `json:"from"`
	To                   time.Time         `json:"to"`
	Meters               []string          `json:"meters"`
	Counted              map[string]string `json:"counted"`
	Periods              []TotalsPeriod    `json:"periods"`
	Sums                 map[string]int64  `json:"sums"`
	RelayServersIncluded bool              `json:"relay_servers_included"`
	Note                 string            `json:"note"`
}

// AccountTotalsRow is one account of the all-accounts view.
type AccountTotalsRow struct {
	AccountID string           `json:"account_id"`
	Email     string           `json:"email"`
	Deleted   bool             `json:"deleted"`
	Totals    map[string]int64 `json:"totals"`
}

// AccountsTotalsView is the same totals record across all accounts (one page
// of it), with an account column per row.
type AccountsTotalsView struct {
	Schema               string             `json:"schema"`
	From                 time.Time          `json:"from"`
	To                   time.Time          `json:"to"`
	Sort                 string             `json:"sort"`
	Order                string             `json:"order"`
	Page                 int                `json:"page"`
	PerPage              int                `json:"per_page"`
	Accounts             int                `json:"accounts"`
	Meters               []string           `json:"meters"`
	Counted              map[string]string  `json:"counted"`
	Rows                 []AccountTotalsRow `json:"rows"`
	Sums                 map[string]int64   `json:"sums"`
	RelayServersIncluded bool               `json:"relay_servers_included"`
	Note                 string             `json:"note"`
}

// totalsPath joins path with the non-zero fields of q.
func totalsPath(path string, q TotalsQuery) string {
	if enc := q.Values().Encode(); enc != "" {
		return path + "?" + enc
	}
	return path
}

// totalsAccept is the Accept header for the requested format.
func totalsAccept(format string) string {
	if format == "csv" {
		return "text/csv, application/json"
	}
	return "application/json"
}

// Totals reads the caller account's own totals. The raw document is returned
// too so a CLI can print it unchanged; own totals have no CSV form on the
// wire (a client assembles its own from the view).
func (c Client) Totals(ctx context.Context, q TotalsQuery) (TotalsView, []byte, error) {
	q.Format = ""
	raw, err := c.send(ctx, http.MethodGet, totalsPath(TotalsPath, q), nil, "application/json")
	if err != nil {
		return TotalsView{}, nil, err
	}
	var v TotalsView
	err = json.Unmarshal(raw, &v)
	return v, raw, err
}

// AccountsTotals reads the all-accounts totals (super admin). With Format csv
// the view is empty and raw holds the CSV document unchanged.
func (c Client) AccountsTotals(ctx context.Context, q TotalsQuery) (AccountsTotalsView, []byte, error) {
	q.By = "" // the all-accounts route has no period grouping
	raw, err := c.send(ctx, http.MethodGet, totalsPath(SuperadminTotalsPath, q), nil, totalsAccept(q.Format))
	if err != nil {
		return AccountsTotalsView{}, nil, err
	}
	if q.Format == "csv" {
		return AccountsTotalsView{}, raw, nil
	}
	var v AccountsTotalsView
	err = json.Unmarshal(raw, &v)
	return v, raw, err
}

// AccountTotals reads one account's totals (super admin). With Format csv the
// view is empty and raw holds the CSV document unchanged.
func (c Client) AccountTotals(ctx context.Context, accountID string, q TotalsQuery) (TotalsView, []byte, error) {
	path := SuperadminTotalsPath + "/" + url.PathEscape(accountID)
	raw, err := c.send(ctx, http.MethodGet, totalsPath(path, q), nil, totalsAccept(q.Format))
	if err != nil {
		return TotalsView{}, nil, err
	}
	if q.Format == "csv" {
		return TotalsView{}, raw, nil
	}
	var v TotalsView
	err = json.Unmarshal(raw, &v)
	return v, raw, err
}
