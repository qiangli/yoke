package offer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/usageledger"
)

// The stand-in usage service answers the two totals routes. Everything here
// uses only the public wire names from pkg/usageledger.

func atDay(y int, m time.Month, d int) time.Time {
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// partialTotals is a window with two populated days and today still in
// progress; the service says relay-server use is not included yet.
func partialTotals() usageledger.TotalsView {
	return usageledger.TotalsView{
		Schema:    usageledger.TotalsSchema,
		AccountID: "acct-1",
		Email:     "o@example.test",
		By:        "day",
		From:      atDay(2026, 12, 28),
		To:        atDay(2026, 12, 30),
		Meters:    []string{"ai.requests", "ai.requests.failed", "llm.tokens"},
		Counted:   map[string]string{"ai.requests": "successful requests", "ai.requests.failed": "failed requests"},
		Periods: []usageledger.TotalsPeriod{
			{Start: atDay(2026, 12, 28), Totals: map[string]int64{"ai.requests": 10, "llm.tokens": 4200}},
			{Start: atDay(2026, 12, 29), Totals: map[string]int64{"ai.requests": 7, "ai.requests.failed": 1, "llm.tokens": 900}},
			{Start: atDay(2026, 12, 30), Totals: map[string]int64{}},
		},
		Sums:                 map[string]int64{"ai.requests": 17, "ai.requests.failed": 1, "llm.tokens": 5100},
		RelayServersIncluded: false,
		Note:                 "Use through relay servers is not included yet.",
	}
}

// emptyTotals is a closed period with no usage at all.
func emptyTotals() usageledger.TotalsView {
	v := partialTotals()
	v.Periods = []usageledger.TotalsPeriod{{Start: atDay(2026, 12, 30), Totals: map[string]int64{}}}
	v.Sums = map[string]int64{"ai.requests": 0, "ai.requests.failed": 0, "llm.tokens": 0}
	return v
}

// escapingTotals carries an account id and a meter that a spreadsheet would
// read as a formula, to prove the CSV export quotes them.
func escapingTotals() usageledger.TotalsView {
	v := partialTotals()
	v.AccountID = "-acct"
	v.Meters = []string{"ai.requests", "=cmd"}
	v.Counted = map[string]string{"ai.requests": "successful requests"}
	v.Periods = []usageledger.TotalsPeriod{
		{Start: atDay(2026, 12, 28), Totals: map[string]int64{"ai.requests": 10, "=cmd": 1}},
		{Start: atDay(2026, 12, 29), Totals: map[string]int64{"ai.requests": 7}},
	}
	v.Sums = map[string]int64{"ai.requests": 17, "=cmd": 1}
	return v
}

type totalsCall struct {
	Path   string
	Query  url.Values
	Auth   string
	Accept string
}

type totalsRecorder struct {
	mu    sync.Mutex
	calls []totalsCall
}

func (r *totalsRecorder) add(call totalsCall) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, call)
}

func (r *totalsRecorder) all() []totalsCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]totalsCall(nil), r.calls...)
}

// totalsService stands in for the usage service: the own route, the
// all-accounts route and the single-account route. A nil handler is answered
// 404, the way the super admin routes refuse non-operators. Every request is
// recorded so tests can assert the query and that flag errors make none.
func totalsService(t *testing.T, own, all, acct func(http.ResponseWriter, *http.Request)) *totalsRecorder {
	t.Helper()
	rec := &totalsRecorder{}
	record := func(next func(http.ResponseWriter, *http.Request)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			rec.add(totalsCall{Path: r.URL.Path, Query: r.URL.Query(), Auth: r.Header.Get("Authorization"), Accept: r.Header.Get("Accept")})
			if next != nil {
				next(w, r)
				return
			}
			http.NotFound(w, r)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc(usageledger.TotalsPath, record(own))
	mux.HandleFunc(usageledger.SuperadminTotalsPath, record(all))
	mux.HandleFunc(usageledger.SuperadminTotalsPath+"/", record(acct))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	t.Setenv("BASHY_CLOUDBOX_URL", srv.URL)
	t.Setenv("BASHY_FLEET_TOKEN", "tok")
	t.Setenv("BASHY_API_KEY", "")
	return rec
}

func totalsJSON(w http.ResponseWriter, doc any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(doc)
}

func totalsCSV(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "text/csv")
	fmt.Fprint(w, body)
}

func totalsStatus(w http.ResponseWriter, code int) {
	http.Error(w, "no", code)
}

func runTotals(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := newLedgerTotalsCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

func TestTotalsOwnDayJSONPassthrough(t *testing.T) {
	doc := partialTotals()
	calls := totalsService(t, func(w http.ResponseWriter, r *http.Request) { totalsJSON(w, doc) }, nil, nil)
	out, err := runTotals(t, "--json")
	if err != nil {
		t.Fatalf("totals --json: %v (%s)", err, out)
	}
	var got usageledger.TotalsView
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("passthrough is not the totals record: %v (%s)", err, out)
	}
	if got.Schema != usageledger.TotalsSchema || got.AccountID != "acct-1" || got.Sums["ai.requests"] != 17 || len(got.Periods) != 3 {
		t.Fatalf("view %+v", got)
	}
	if !strings.Contains(out, `"schema":"dhnt-usage-totals-v1"`) {
		t.Errorf("raw document altered: %s", out)
	}
	list := calls.all()
	if len(list) != 1 {
		t.Fatalf("requests = %d, want 1", len(list))
	}
	if list[0].Path != usageledger.TotalsPath || list[0].Auth != "Bearer tok" {
		t.Errorf("path %q auth %q", list[0].Path, list[0].Auth)
	}
	if q := list[0].Query; q.Get("by") != "day" || q.Has("format") {
		t.Errorf("query = %v", q)
	}
	if list[0].Accept != "application/json" {
		t.Errorf("accept %q", list[0].Accept)
	}
}

func TestTotalsOwnMonthText(t *testing.T) {
	doc := partialTotals()
	doc.By = "month"
	doc.From = atDay(2026, 11, 1)
	doc.To = atDay(2026, 12, 1)
	doc.Periods = []usageledger.TotalsPeriod{
		{Start: atDay(2026, 11, 1), Totals: map[string]int64{"ai.requests": 300, "llm.tokens": 40000}},
		{Start: atDay(2026, 12, 1), Totals: map[string]int64{"ai.requests": 17}},
	}
	doc.Sums = map[string]int64{"ai.requests": 317, "llm.tokens": 40000}
	calls := totalsService(t, func(w http.ResponseWriter, r *http.Request) { totalsJSON(w, doc) }, nil, nil)
	out, err := runTotals(t, "--by", "month", "--from", "2026-11", "--to", "2026-12")
	if err != nil {
		t.Fatalf("totals --by month: %v (%s)", err, out)
	}
	if q := calls.all()[0].Query; q.Get("by") != "month" || q.Get("from") != "2026-11" || q.Get("to") != "2026-12" {
		t.Fatalf("query = %v", q)
	}
	want := []string{
		"2026-11\tsuccessful requests=300\tfailed requests=0\tllm.tokens=40000",
		"2026-12\tsuccessful requests=17\tfailed requests=0\tllm.tokens=0",
		"sum\tsuccessful requests=317\tfailed requests=0\tllm.tokens=40000",
		"note: Use through relay servers is not included yet.",
	}
	got := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(got) != len(want) {
		t.Fatalf("lines = %q, want %q", got, want)
	}
	for i, line := range want {
		if got[i] != line {
			t.Errorf("line %d = %q, want %q", i, got[i], line)
		}
	}
}

func TestTotalsOwnTextPartialPeriodSurfacesNote(t *testing.T) {
	calls := totalsService(t, func(w http.ResponseWriter, r *http.Request) { totalsJSON(w, partialTotals()) }, nil, nil)
	out, err := runTotals(t)
	if err != nil {
		t.Fatalf("totals: %v (%s)", err, out)
	}
	if n := len(calls.all()); n != 1 {
		t.Fatalf("requests = %d, want 1", n)
	}
	want := []string{
		"2026-12-28\tsuccessful requests=10\tfailed requests=0\tllm.tokens=4200",
		"2026-12-29\tsuccessful requests=7\tfailed requests=1\tllm.tokens=900",
		"2026-12-30\tsuccessful requests=0\tfailed requests=0\tllm.tokens=0",
		"sum\tsuccessful requests=17\tfailed requests=1\tllm.tokens=5100",
		"note: Use through relay servers is not included yet.",
	}
	got := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(got) != len(want) {
		t.Fatalf("lines = %q, want %q", got, want)
	}
	for i, line := range want {
		if got[i] != line {
			t.Errorf("line %d = %q, want %q", i, got[i], line)
		}
	}
	// When the service includes relay servers there is no note.
	included := partialTotals()
	included.RelayServersIncluded = true
	included.Note = ""
	totalsService(t, func(w http.ResponseWriter, r *http.Request) { totalsJSON(w, included) }, nil, nil)
	out2, err := runTotals(t)
	if err != nil {
		t.Fatalf("totals: %v (%s)", err, out2)
	}
	if strings.Contains(out2, "note:") {
		t.Errorf("note printed while relay servers are included: %s", out2)
	}
}

func TestTotalsOwnEmptyPeriod(t *testing.T) {
	calls := totalsService(t, func(w http.ResponseWriter, r *http.Request) { totalsJSON(w, emptyTotals()) }, nil, nil)
	out, err := runTotals(t)
	if err != nil {
		t.Fatalf("totals: %v (%s)", err, out)
	}
	if n := len(calls.all()); n != 1 {
		t.Fatalf("requests = %d, want 1", n)
	}
	want := []string{
		"2026-12-30\tsuccessful requests=0\tfailed requests=0\tllm.tokens=0",
		"sum\tsuccessful requests=0\tfailed requests=0\tllm.tokens=0",
		"note: Use through relay servers is not included yet.",
	}
	got := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(got) != len(want) {
		t.Fatalf("lines = %q, want %q", got, want)
	}
	for i, line := range want {
		if got[i] != line {
			t.Errorf("line %d = %q, want %q", i, got[i], line)
		}
	}
}

func TestTotalsOwnCSVEscapesFormulas(t *testing.T) {
	calls := totalsService(t, func(w http.ResponseWriter, r *http.Request) { totalsJSON(w, escapingTotals()) }, nil, nil)
	out, err := runTotals(t, "--csv")
	if err != nil {
		t.Fatalf("totals --csv: %v (%s)", err, out)
	}
	want := strings.Join([]string{
		"account_id,period_start,ai.requests,'=cmd",
		"'-acct,2026-12-28,10,1",
		"'-acct,2026-12-29,7,0",
		"'-acct,sum,17,1",
		"",
	}, "\n")
	if out != want {
		t.Fatalf("csv =\n%q\nwant\n%q", out, want)
	}
	// Own totals are assembled locally: the request stays JSON.
	got := calls.all()
	if len(got) != 1 || got[0].Query.Get("format") != "" || got[0].Accept != "application/json" {
		t.Fatalf("own csv request = %+v", got)
	}
}

func TestTotalsRefusalsNameTheFix(t *testing.T) {
	cases := []struct {
		name  string
		own   int
		all   int
		acct  int
		args  []string
		route string
		fix   string
	}{
		{"own 401", http.StatusUnauthorized, 0, 0, nil, usageledger.TotalsPath,
			"token rejected (HTTP 401); set BASHY_FLEET_TOKEN to a valid account token with usage:read scope"},
		{"own 403", http.StatusForbidden, 0, 0, nil, usageledger.TotalsPath,
			"refused (HTTP 403); use a token with usage:read scope in BASHY_FLEET_TOKEN"},
		{"all 401", 0, http.StatusUnauthorized, 0, []string{"--all"}, usageledger.SuperadminTotalsPath,
			"token rejected (HTTP 401); set BASHY_FLEET_TOKEN to a valid account token with usage:read scope"},
		{"all 403", 0, http.StatusForbidden, 0, []string{"--all"}, usageledger.SuperadminTotalsPath,
			"refused (HTTP 403); all-accounts usage requires super admin rights"},
		{"all 404", 0, http.StatusNotFound, 0, []string{"--all"}, usageledger.SuperadminTotalsPath,
			"refused (HTTP 404); all-accounts usage requires super admin rights"},
		{"account 403", 0, 0, http.StatusForbidden, []string{"--account", "a9"}, usageledger.SuperadminTotalsPath + "/a9",
			"refused (HTTP 403); all-accounts usage requires super admin rights"},
		{"account 404", 0, 0, http.StatusNotFound, []string{"--account", "a9"}, usageledger.SuperadminTotalsPath + "/a9",
			"not found or refused (HTTP 404); check account id a9 and ensure your credentials have super admin rights"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			answer := func(code int, doc any) func(http.ResponseWriter, *http.Request) {
				return func(w http.ResponseWriter, r *http.Request) {
					if code != 0 {
						totalsStatus(w, code)
						return
					}
					totalsJSON(w, doc)
				}
			}
			ownDoc, allDoc := partialTotals(), usageledger.AccountsTotalsView{Schema: usageledger.AccountsTotalsSchema}
			calls := totalsService(t,
				answer(tc.own, ownDoc),
				answer(tc.all, allDoc),
				answer(tc.acct, func() usageledger.TotalsView { v := partialTotals(); v.AccountID = "a9"; return v }()),
			)
			_, err := runTotals(t, tc.args...)
			if err == nil || !strings.Contains(err.Error(), tc.fix) {
				t.Fatalf("err = %v, want it to name the fix %q", err, tc.fix)
			}
			list := calls.all()
			if len(list) != 1 || list[0].Path != tc.route {
				t.Fatalf("requests = %+v, want one to %s", list, tc.route)
			}
		})
	}
}

func TestTotalsAllJSONAndCSVPassthrough(t *testing.T) {
	doc := usageledger.AccountsTotalsView{
		Schema: usageledger.AccountsTotalsSchema,
		From:   atDay(2026, 12, 1),
		To:     atDay(2026, 12, 30),
		Sort:   "ai.requests", Order: "desc", Page: 2, PerPage: 50, Accounts: 87,
		Meters:  []string{"ai.requests"},
		Counted: map[string]string{"ai.requests": "successful requests"},
		Rows: []usageledger.AccountTotalsRow{
			{AccountID: "a1", Email: "a@example.test", Totals: map[string]int64{"ai.requests": 30}},
			{AccountID: "a2", Deleted: true, Totals: map[string]int64{"ai.requests": 0}},
		},
		Sums:                 map[string]int64{"ai.requests": 30},
		RelayServersIncluded: false,
		Note:                 "Use through relay servers is not included yet.",
	}
	calls := totalsService(t, nil, func(w http.ResponseWriter, r *http.Request) { totalsJSON(w, doc) }, nil)
	out, err := runTotals(t, "--all", "--json", "--sort", "ai.requests", "--order", "desc", "--page", "2", "--per-page", "50")
	if err != nil {
		t.Fatalf("totals --all --json: %v (%s)", err, out)
	}
	var got usageledger.AccountsTotalsView
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("passthrough is not the accounts record: %v (%s)", err, out)
	}
	if got.Schema != usageledger.AccountsTotalsSchema || len(got.Rows) != 2 || got.Sums["ai.requests"] != 30 {
		t.Fatalf("view %+v", got)
	}
	if !strings.Contains(out, `"schema":"dhnt-usage-accounts-v1"`) {
		t.Errorf("raw document altered: %s", out)
	}
	req := calls.all()[0]
	if req.Query.Get("sort") != "ai.requests" || req.Query.Get("order") != "desc" || req.Query.Get("page") != "2" || req.Query.Get("per_page") != "50" {
		t.Errorf("query = %v", req.Query)
	}
	if req.Query.Has("by") || req.Query.Has("format") {
		t.Errorf("the all-accounts route got by/format: %v", req.Query)
	}
	if req.Accept != "application/json" {
		t.Errorf("accept %q", req.Accept)
	}

	// Text: one line per account, an all-accounts sum line, the note.
	out2, err := runTotals(t, "--all")
	if err != nil {
		t.Fatalf("totals --all: %v (%s)", err, out2)
	}
	want := []string{
		"a1\ta@example.test\tsuccessful requests=30",
		"a2\t(deleted)\tsuccessful requests=0",
		"all accounts\tsuccessful requests=30",
		"note: Use through relay servers is not included yet.",
	}
	gotLines := strings.Split(strings.TrimRight(out2, "\n"), "\n")
	if len(gotLines) != len(want) {
		t.Fatalf("lines = %q, want %q", gotLines, want)
	}
	for i, line := range want {
		if gotLines[i] != line {
			t.Errorf("line %d = %q, want %q", i, gotLines[i], line)
		}
	}

	// CSV: the service document written unchanged.
	const csvBody = "account_id,email,deleted,ai.requests\na1,a@example.test,false,30\n"
	calls2 := totalsService(t, nil, func(w http.ResponseWriter, r *http.Request) { totalsCSV(w, csvBody) }, nil)
	out3, err := runTotals(t, "--all", "--csv")
	if err != nil {
		t.Fatalf("totals --all --csv: %v (%s)", err, out3)
	}
	if out3 != csvBody {
		t.Fatalf("csv =\n%q\nwant\n%q", out3, csvBody)
	}
	req2 := calls2.all()[0]
	if req2.Query.Get("format") != "csv" || !strings.Contains(req2.Accept, "text/csv") {
		t.Errorf("query = %v accept %q", req2.Query, req2.Accept)
	}
}

func TestTotalsAccountJSONCSVAndPathEscape(t *testing.T) {
	doc := partialTotals()
	doc.AccountID = "a9"
	doc.Email = ""
	doc.Deleted = true
	calls := totalsService(t, nil, nil, func(w http.ResponseWriter, r *http.Request) { totalsJSON(w, doc) })
	out, err := runTotals(t, "--account", "a9", "--json")
	if err != nil {
		t.Fatalf("totals --account --json: %v (%s)", err, out)
	}
	var got usageledger.TotalsView
	if err := json.Unmarshal([]byte(out), &got); err != nil || got.AccountID != "a9" {
		t.Fatalf("view %s err %v", out, err)
	}
	req := calls.all()[0]
	if req.Path != usageledger.SuperadminTotalsPath+"/a9" {
		t.Errorf("path %q", req.Path)
	}
	if req.Query.Get("by") != "day" || req.Query.Has("format") {
		t.Errorf("query = %v", req.Query)
	}
	// The window parameters ride along for the single-account view.
	out2, err := runTotals(t, "--account", "a9", "--by", "month", "--from", "2026-11", "--to", "2026-12")
	if err != nil {
		t.Fatalf("totals --account --by month: %v (%s)", err, out2)
	}
	if q := calls.all()[1].Query; q.Get("by") != "month" || q.Get("from") != "2026-11" || q.Get("to") != "2026-12" {
		t.Errorf("query = %v", q)
	}
	// CSV comes from the service, written unchanged.
	const csvBody = "account_id,period_start,ai.requests\na9,2026-12-28,10\n"
	calls2 := totalsService(t, nil, nil, func(w http.ResponseWriter, r *http.Request) { totalsCSV(w, csvBody) })
	out3, err := runTotals(t, "--account", "a9", "--csv")
	if err != nil {
		t.Fatalf("totals --account --csv: %v (%s)", err, out3)
	}
	if out3 != csvBody {
		t.Fatalf("csv =\n%q\nwant\n%q", out3, csvBody)
	}
	req2 := calls2.all()[0]
	if req2.Query.Get("format") != "csv" || !strings.Contains(req2.Accept, "text/csv") {
		t.Errorf("query = %v accept %q", req2.Query, req2.Accept)
	}
	// An account id with a slash reaches the route escaped.
	calls3 := totalsService(t, nil, nil, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != usageledger.SuperadminTotalsPath+"/a%2Fb" {
			t.Errorf("escaped path = %q", r.URL.EscapedPath())
			totalsStatus(w, http.StatusInternalServerError)
			return
		}
		totalsJSON(w, doc)
	})
	if _, err := runTotals(t, "--account", "a/b", "--json"); err != nil {
		t.Fatalf("totals --account a/b: %v", err)
	}
	if n := len(calls3.all()); n != 1 {
		t.Fatalf("requests = %d, want 1", n)
	}
}

func TestTotalsMissingTokenNamesFix(t *testing.T) {
	calls := totalsService(t, func(w http.ResponseWriter, r *http.Request) { totalsJSON(w, partialTotals()) }, nil, nil)
	t.Setenv("BASHY_FLEET_TOKEN", "")
	t.Setenv("BASHY_API_KEY", "")
	out, err := runTotals(t)
	if err == nil || !strings.Contains(err.Error(), "set BASHY_FLEET_TOKEN to an account token with usage:read scope") {
		t.Fatalf("err = %v out=%q", err, out)
	}
	if n := len(calls.all()); n != 0 {
		t.Errorf("%d requests made without a token", n)
	}
}

func TestTotalsMissingBaseNamesFix(t *testing.T) {
	// The message itself is pinned on every host; the end-to-end path below
	// needs a host without a pairing.
	if got := totalsConfigError(errLedgerNoBase); got == nil || got.Error() != "offer ledger totals: set BASHY_CLOUDBOX_URL or pair this host with bashy outpost pair" {
		t.Errorf("totalsConfigError(errLedgerNoBase) = %v", got)
	}
	t.Setenv("BASHY_CLOUDBOX_URL", "")
	t.Setenv("BASHY_FLEET_TOKEN", "tok")
	if _, err := ledgerClient(); err == nil {
		t.Skip("host has a coordination base configured")
	}
	out, err := runTotals(t)
	if err == nil {
		t.Skip("host has a coordination base configured")
	}
	if !strings.Contains(err.Error(), "set BASHY_CLOUDBOX_URL or pair this host with bashy outpost pair") {
		t.Fatalf("err = %v out=%q", err, out)
	}
}

func TestTotalsBadFlagsRefuseWithoutNetwork(t *testing.T) {
	cases := [][]string{
		{"--by", "hour"},
		{"--by", "week"},
		{"--from", "2026"},
		{"--to", "2026-13-01"},
		{"--from", "2026-01-02", "--by", "month"},
		{"--by", "month", "--from", "2026-1-5"},
		{"--all", "--account", "a9"},
		{"--json", "--csv"},
		{"--sort", "ai.requests"},
		{"--order", "asc"},
		{"--page", "2"},
		{"--per-page", "5"},
		{"--order", "sideways", "--all"},
		{"--page", "-1", "--all"},
		{"--per-page", "-1", "--all"},
	}
	for _, args := range cases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			calls := totalsService(t, func(w http.ResponseWriter, r *http.Request) { totalsJSON(w, partialTotals()) }, nil, nil)
			out, err := runTotals(t, args...)
			if err == nil {
				t.Fatalf("bad flags %v accepted (out %q)", args, out)
			}
			if n := len(calls.all()); n != 0 {
				t.Errorf("%d requests made on a flag error", n)
			}
		})
	}
}

// The typed MCP tool runs the very same command: byte-identical JSON and CSV,
// byte-identical refusals, no second code path.
func TestMCPTotalsMatchesCLI(t *testing.T) {
	calls := totalsService(t, func(w http.ResponseWriter, r *http.Request) { totalsJSON(w, partialTotals()) }, nil, nil)
	cliOut, err := runTotals(t, "--by", "month", "--json")
	if err != nil {
		t.Fatalf("cli: %v (%s)", err, cliOut)
	}
	stdout, stderr, exit := MCPTotalsCommand().Run(t.Context(), []string{"--by", "month"}, "", "")
	if exit != 0 || stderr != "" {
		t.Fatalf("mcp exit %d stderr %q", exit, stderr)
	}
	if stdout != cliOut {
		t.Errorf("mcp json differs from cli:\n%q\n%q", stdout, cliOut)
	}
	if q := calls.all()[0].Query; q.Get("by") != "month" {
		t.Errorf("query = %v", q)
	}

	// Own CSV is assembled by the command: identical either way.
	cliCSV, err := runTotals(t, "--csv")
	if err != nil {
		t.Fatalf("cli --csv: %v (%s)", err, cliCSV)
	}
	stdout, _, exit = MCPTotalsCommand().Run(t.Context(), []string{"--format", "csv"}, "", "")
	if exit != 0 {
		t.Fatalf("mcp --format csv exit %d", exit)
	}
	if stdout != cliCSV {
		t.Errorf("mcp csv differs from cli:\n%q\n%q", stdout, cliCSV)
	}

	// --all with the paging flags: the schema names reach the command.
	callsAll := totalsService(t, nil, func(w http.ResponseWriter, r *http.Request) { totalsJSON(w, usageledger.AccountsTotalsView{Schema: usageledger.AccountsTotalsSchema}) }, nil)
	if _, err := runTotals(t, "--all", "--json", "--order", "desc", "--page", "2", "--per-page", "5"); err != nil {
		t.Fatalf("cli --all: %v", err)
	}
	stdout, stderr, exit = MCPTotalsCommand().Run(t.Context(), []string{"--all", "--order", "desc", "--page", "2", "--per_page", "5"}, "", "")
	if exit != 0 || stderr != "" {
		t.Fatalf("mcp --all exit %d stderr %q", exit, stderr)
	}
	if stdout == "" {
		t.Errorf("mcp --all produced no output")
	}
	if q := callsAll.all()[1].Query; q.Get("order") != "desc" || q.Get("page") != "2" || q.Get("per_page") != "5" {
		t.Errorf("query = %v", q)
	}

	// Refusals are identical to the CLI's.
	calls403 := totalsService(t, nil, func(w http.ResponseWriter, r *http.Request) { totalsStatus(w, http.StatusForbidden) }, nil)
	_, cliErr := runTotals(t, "--all")
	if cliErr == nil {
		t.Fatalf("cli --all on 403: no error")
	}
	stdout, stderr, exit = MCPTotalsCommand().Run(t.Context(), []string{"--all"}, "", "")
	if exit != 1 {
		t.Fatalf("mcp refusal exit %d", exit)
	}
	if strings.TrimSpace(stderr) != cliErr.Error() {
		t.Errorf("mcp stderr %q differs from cli err %q", stderr, cliErr.Error())
	}
	if !strings.Contains(stderr, "refused (HTTP 403); all-accounts usage requires super admin rights") {
		t.Errorf("stderr %q does not name the fix", stderr)
	}
	if n := len(calls403.all()); n != 2 {
		t.Errorf("requests = %d, want 2", n)
	}
}
