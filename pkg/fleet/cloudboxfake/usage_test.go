package cloudboxfake

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/usageledger"
)

func TestUsageReportAndLedger(t *testing.T) {
	f := New(t)
	now := time.Date(2026, 12, 3, 12, 4, 0, 0, time.UTC)
	f.SetNow(func() time.Time { return now })
	owner := f.AddOwner("owner@example.test")
	caller := f.AddOwner("caller@example.test")
	other := f.AddOwner("other@example.test")
	pairHost(call{t, f.URL()}, owner, "offer-host")
	client := func(token string) usageledger.Client {
		return usageledger.Client{BaseURL: f.URL(), Token: token}
	}
	hour := now.Truncate(time.Hour).Add(-2 * time.Hour)
	row := usageledger.Row{Hour: hour, Host: "offer-host", Tool: "matched", OfferClass: "tool", Unit: "call",
		Digest: "d", Counterparty: "member:caller@example.test", Calls: 1, Units: 1}
	post := func(token, side string, rows ...usageledger.Row) usageledger.ReportResult {
		t.Helper()
		res, err := client(token).Report(t.Context(), side, "offer-host", rows)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	checkStatus := func(err error, status int) {
		t.Helper()
		var apiErr *usageledger.APIError
		if !errors.As(err, &apiErr) || apiErr.Status != status {
			t.Fatalf("got %v, want HTTP %d", err, status)
		}
	}
	for _, tc := range []struct {
		token string
		edit  func(*usageledger.Row)
		code  int
	}{
		{caller, func(*usageledger.Row) {}, http.StatusForbidden},
		{owner, func(r *usageledger.Row) { r.Host = "foreign-host" }, http.StatusForbidden},
		{owner, func(r *usageledger.Row) { r.Hour = hour.Add(time.Minute) }, http.StatusBadRequest},
		{owner, func(r *usageledger.Row) { r.Hour = hour.Add(time.Hour) }, http.StatusBadRequest},
		{owner, func(r *usageledger.Row) { r.Unit = "usd" }, http.StatusBadRequest},
		{owner, func(r *usageledger.Row) { r.Calls = -1 }, http.StatusBadRequest},
		{f.AddToken("owner@example.test", usageledger.ScopeRead), func(*usageledger.Row) {}, http.StatusForbidden},
	} {
		bad := row
		tc.edit(&bad)
		_, err := client(tc.token).Report(t.Context(), usageledger.SideOfferer, "offer-host", []usageledger.Row{bad})
		checkStatus(err, tc.code)
	}
	_, _, err := client(f.AddToken("owner@example.test", usageledger.ScopeWrite)).Ledger(t.Context(), usageledger.Query{})
	checkStatus(err, http.StatusForbidden)

	if res := post(owner, usageledger.SideOfferer, row); res.Accepted != 1 {
		t.Fatalf("initial report: %+v", res)
	}
	if res := post(owner, usageledger.SideOfferer, row); res.Unchanged != 1 {
		t.Fatalf("repeated report: %+v", res)
	}
	row.Calls, row.Units = 2, 2
	if res := post(owner, usageledger.SideOfferer, row); res.Corrected != 1 || res.Accepted != 0 {
		t.Fatalf("corrected report: %+v", res)
	}
	f.mu.Lock()
	history := append([]usageEntry(nil), f.usageEntries...)
	f.mu.Unlock()
	if len(history) != 2 || history[0].seq != 1 || history[0].row.Calls != 1 || history[1].seq != 2 || history[1].supersedes != 1 {
		t.Fatalf("entry history: %+v", history)
	}

	mismatch, peer, callerOnly := row, row, row
	mismatch.Tool = "mismatch"
	peer.Tool, peer.Counterparty = "peer-only", "peer:device"
	callerOnly.Tool = "caller-only"
	post(owner, usageledger.SideOfferer, mismatch, peer)
	mismatch.Units = 3
	// A caller cannot spoof an offerer's recorded peer principal.
	row.Counterparty = peer.Counterparty
	post(caller, usageledger.SideCaller, row, mismatch, callerOnly)
	unknown := row
	unknown.Host = "unknown-host"
	post(other, usageledger.SideCaller, unknown)

	query := func(token string, q usageledger.Query) []usageledger.LedgerRow {
		t.Helper()
		result, _, err := client(token).Ledger(t.Context(), q)
		if err != nil {
			t.Fatal(err)
		}
		return result.Rows
	}
	got := query(owner, usageledger.Query{By: "member", Since: hour, Until: hour.Add(time.Hour), Host: "offer-host"})
	want := map[string]string{"matched": usageledger.StatusMatched, "mismatch": usageledger.StatusMismatch,
		"peer-only": usageledger.StatusOffererOnly, "caller-only": usageledger.StatusCallerOnly}
	if len(got) != len(want) {
		t.Fatalf("owner ledger: %+v", got)
	}
	for _, r := range got {
		if r.Hour != "" || r.Status != want[r.Tool] {
			t.Fatalf("unexpected owner row: %+v", r)
		}
	}
	got = query(owner, usageledger.Query{Tool: "matched", Counterparty: "member:caller@example.test"})
	if len(got) != 1 || got[0].Calls != 2 || got[0].CallerCalls != 2 {
		t.Fatalf("filtered ledger: %+v", got)
	}
	if got = query(owner, usageledger.Query{Until: hour}); len(got) != 0 {
		t.Fatalf("exclusive until: %+v", got)
	}
	if got = query(caller, usageledger.Query{Host: "offer-host"}); len(got) != 0 {
		t.Fatalf("foreign offers exposed: %+v", got)
	}
	got = query(caller, usageledger.Query{Side: usageledger.SideCaller, By: "member"})
	if len(got) != 3 {
		t.Fatalf("caller ledger: %+v", got)
	}
	for _, r := range got {
		if r.Status != usageledger.StatusCallerOnly || r.Calls != 0 || r.Counterparty != "member:caller@example.test" {
			t.Fatalf("caller saw another account's data: %+v", r)
		}
	}
	got = query(other, usageledger.Query{Side: usageledger.SideCaller, By: "host"})
	if len(got) != 1 || got[0].Host != "unknown-host" || got[0].Tool != "matched" {
		t.Fatalf("unknown-host caller ledger: %+v", got)
	}
	// Grouping is per tool: a definition change does not split a tool's
	// totals, and by=tool leaves the caller and digest empty.
	got = query(owner, usageledger.Query{By: "tool", Tool: "matched"})
	if len(got) != 1 || got[0].Tool != "matched" || got[0].Counterparty != "" || got[0].Digest != "" || got[0].Host != "" {
		t.Fatalf("by tool: %+v", got)
	}
	got = query(owner, usageledger.Query{By: "hour", Tool: "mismatch"})
	if len(got) != 1 || got[0].Hour != hour.Format(time.RFC3339) || got[0].Host != "" || got[0].Status != usageledger.StatusMismatch {
		t.Fatalf("hour ledger: %+v", got)
	}
}
