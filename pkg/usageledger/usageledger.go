// Package usageledger is the public wire (dhnt-usage-v1) between a bashy host
// and the cloudbox usage ledger: hosts report hourly per-tool totals of offered
// calls, and the owner queries them for payment calculation. It holds only the
// wire types, the HTTP client and the hourly aggregation; reading the local
// usage files and scheduling reports belong to the callers (pkg/broker,
// pkg/offer). Plan: umbrella docs/sprint-740-master-execution-plan.md §3.
package usageledger

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

const (
	ReportSchema       = "dhnt-usage-report-v1"
	ReportResultSchema = "dhnt-usage-report-result-v1"
	LedgerSchema       = "dhnt-usage-ledger-v1"

	ReportPath = "/api/v1/usage/reports"
	LedgerPath = "/api/v1/usage/ledger"

	SideOfferer = "offerer"
	SideCaller  = "caller"

	// ScopeWrite and ScopeRead are the account-token scopes of the two routes.
	ScopeWrite = "usage:write"
	ScopeRead  = "usage:read"

	// Settle is how long after its end an hour counts as closed: late audit
	// lines of a call that finished at the boundary land before it is reported.
	Settle = 5 * time.Minute

	StatusMatched     = "matched"
	StatusMismatch    = "mismatch"
	StatusOffererOnly = "offerer_only"
	StatusCallerOnly  = "caller_only"
)

// Units are the offer units a row may carry (739 T1).
var Units = map[string]bool{"call": true, "token": true, "seconds": true, "bytes": true}

// Row is the total of one closed UTC hour for one key. For side=offerer,
// Counterparty is the caller principal (member:EMAIL, peer:NAME, owner); for
// side=caller it is empty (cloudbox knows the caller from the token) and Host
// is the offerer host.
type Row struct {
	Hour         time.Time `json:"hour"`
	Host         string    `json:"host"`
	Tool         string    `json:"tool"`
	OfferClass   string    `json:"offer_class"`
	Unit         string    `json:"unit"`
	Digest       string    `json:"digest"`
	Counterparty string    `json:"counterparty,omitempty"`
	Calls        int64     `json:"calls"`
	Units        float64   `json:"units"`
}

// Key identifies a row within one reporter and side; the ledger entry key adds
// the reporting account and the side.
func (r Row) Key() string {
	return strings.Join([]string{r.Hour.UTC().Format(time.RFC3339), r.Host, r.Tool, r.Digest, r.Unit, r.Counterparty}, "\x00")
}

// Validate checks a row against the wire rules for the given side at now.
func (r Row) Validate(side string, now time.Time) error {
	switch {
	case side != SideOfferer && side != SideCaller:
		return fmt.Errorf("unknown side %q", side)
	case r.Hour.IsZero() || !r.Hour.Equal(r.Hour.Truncate(time.Hour)):
		return errors.New("hour must be on the hour")
	case !Closed(r.Hour, now):
		return errors.New("hour is not closed")
	case r.Host == "" || r.Tool == "" || r.Digest == "":
		return errors.New("host, tool and digest are required")
	case !Units[r.Unit]:
		return fmt.Errorf("unknown unit %q", r.Unit)
	case r.Calls < 0 || r.Units < 0:
		return errors.New("negative counts")
	case side == SideOfferer && r.Counterparty == "":
		return errors.New("offerer rows need a counterparty")
	}
	return nil
}

// Closed reports whether the hour starting at hour has ended at least Settle
// before now.
func Closed(hour, now time.Time) bool {
	return !now.Before(hour.Add(time.Hour + Settle))
}

// Entry is one metered call as the local files hold it.
type Entry struct {
	Time         time.Time
	Host         string
	Tool         string
	OfferClass   string
	Unit         string
	Digest       string
	Counterparty string
	Units        float64
}

// Aggregate sums entries into hourly rows. It keeps only hours that are closed
// at now and start after `after` (the reporter's cursor; zero keeps all), and
// returns rows sorted by hour then key, plus the latest hour included (zero
// when no rows).
func Aggregate(entries []Entry, after, now time.Time) ([]Row, time.Time) {
	byKey := map[string]*Row{}
	var last time.Time
	for _, e := range entries {
		if e.Tool == "" || e.Digest == "" || e.Time.IsZero() {
			continue
		}
		hour := e.Time.UTC().Truncate(time.Hour)
		if !after.IsZero() && !hour.After(after) || !Closed(hour, now) {
			continue
		}
		r := Row{Hour: hour, Host: e.Host, Tool: e.Tool, OfferClass: e.OfferClass, Unit: e.Unit, Digest: e.Digest, Counterparty: e.Counterparty}
		k := r.Key()
		if byKey[k] == nil {
			byKey[k] = &r
		}
		byKey[k].Calls++
		byKey[k].Units += e.Units
		if hour.After(last) {
			last = hour
		}
	}
	rows := make([]Row, 0, len(byKey))
	for _, r := range byKey {
		rows = append(rows, *r)
	}
	sort.Slice(rows, func(i, j int) bool {
		if !rows[i].Hour.Equal(rows[j].Hour) {
			return rows[i].Hour.Before(rows[j].Hour)
		}
		return rows[i].Key() < rows[j].Key()
	})
	return rows, last
}

// Report is the POST /api/v1/usage/reports body.
type Report struct {
	Schema       string `json:"schema"`
	Side         string `json:"side"`
	ReporterHost string `json:"reporter_host,omitempty"`
	Rows         []Row  `json:"rows"`
}

// ReportResult is the POST /api/v1/usage/reports response.
type ReportResult struct {
	Schema    string `json:"schema"`
	Accepted  int    `json:"accepted"`
	Unchanged int    `json:"unchanged"`
	Corrected int    `json:"corrected"`
}

// Query selects ledger rows. Zero values are omitted from the query string.
type Query struct {
	Since        time.Time
	Until        time.Time
	Host         string
	Tool         string
	Counterparty string
	By           string // tool (default), member, hour, host
	Side         string // "" or offerer = owner view; caller = own caller rows
}

// Values encodes q as URL query parameters.
func (q Query) Values() url.Values {
	v := url.Values{}
	set := func(k, s string) {
		if s != "" {
			v.Set(k, s)
		}
	}
	if !q.Since.IsZero() {
		v.Set("since", q.Since.UTC().Format(time.RFC3339))
	}
	if !q.Until.IsZero() {
		v.Set("until", q.Until.UTC().Format(time.RFC3339))
	}
	set("host", q.Host)
	set("tool", q.Tool)
	set("counterparty", q.Counterparty)
	set("by", q.By)
	set("side", q.Side)
	return v
}

// LedgerRow is one grouped ledger row. Group keys not named by By are empty;
// the hour is set only for by=hour.
type LedgerRow struct {
	Host         string  `json:"host"`
	Tool         string  `json:"tool"`
	OfferClass   string  `json:"offer_class"`
	Unit         string  `json:"unit"`
	Digest       string  `json:"digest"`
	Counterparty string  `json:"counterparty"`
	Hour         string  `json:"hour"`
	Calls        int64   `json:"calls"`
	Units        float64 `json:"units"`
	CallerCalls  int64   `json:"caller_calls"`
	CallerUnits  float64 `json:"caller_units"`
	Status       string  `json:"status"`
}

// Ledger is the GET /api/v1/usage/ledger response.
type Ledger struct {
	Schema string      `json:"schema"`
	Since  string      `json:"since"`
	Until  string      `json:"until"`
	By     string      `json:"by"`
	Rows   []LedgerRow `json:"rows"`
}

// APIError is a non-2xx response.
type APIError struct {
	Status int
	Body   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("usage ledger: HTTP %d: %s", e.Status, strings.TrimSpace(e.Body))
}

// Client talks to the cloudbox master API with an account bearer token.
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

func (c Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

// send performs one authenticated request and returns the raw response body,
// capped like every response of this client. accept is the Accept header to
// send: "application/json", or "text/csv, application/json" for CSV exports.
func (c Client) send(ctx context.Context, method, path string, body any, accept string) ([]byte, error) {
	if strings.TrimSpace(c.BaseURL) == "" {
		return nil, errors.New("usage ledger: no cloudbox base URL")
	}
	if strings.TrimSpace(c.Token) == "" {
		return nil, errors.New("usage ledger: no account token (BASHY_FLEET_TOKEN)")
	}
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BaseURL, "/")+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Accept", accept)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, &APIError{Status: resp.StatusCode, Body: string(raw)}
	}
	return raw, nil
}

func (c Client) do(ctx context.Context, method, path string, body any, out any) error {
	raw, err := c.send(ctx, method, path, body, "application/json")
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// Report posts rows for one side. An empty rows slice is a no-op.
func (c Client) Report(ctx context.Context, side, reporterHost string, rows []Row) (ReportResult, error) {
	var res ReportResult
	if len(rows) == 0 {
		return ReportResult{Schema: ReportResultSchema}, nil
	}
	err := c.do(ctx, http.MethodPost, ReportPath, Report{Schema: ReportSchema, Side: side, ReporterHost: reporterHost, Rows: rows}, &res)
	return res, err
}

// Ledger queries the ledger. The raw document is returned too so a CLI can
// print it unchanged.
func (c Client) Ledger(ctx context.Context, q Query) (Ledger, json.RawMessage, error) {
	var raw json.RawMessage
	path := LedgerPath
	if enc := q.Values().Encode(); enc != "" {
		path += "?" + enc
	}
	if err := c.do(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return Ledger{}, nil, err
	}
	var l Ledger
	err := json.Unmarshal(raw, &l)
	return l, raw, err
}
