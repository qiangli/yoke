package usageledger

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestAggregateClosedHoursAndCursor(t *testing.T) {
	h := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	e := func(at time.Time, cp string, units float64) Entry {
		return Entry{Time: at, Host: "c", Tool: "transcribe", OfferClass: "tool", Unit: "call", Digest: "sha256:d", Counterparty: cp, Units: units}
	}
	entries := []Entry{
		e(h.Add(1*time.Minute), "member:o", 1), e(h.Add(30*time.Minute), "member:o", 1),
		e(h.Add(40*time.Minute), "member:a", 1),
		e(h.Add(time.Hour+10*time.Minute), "member:o", 1), // next hour, not closed yet
		{Time: h, Tool: "", Digest: "x"},                  // non-offer record skipped
	}
	now := h.Add(2*time.Hour + time.Minute) // hour 11 ends at 12:00, settles at 12:05
	rows, last := Aggregate(entries, time.Time{}, now)
	if len(rows) != 2 || !last.Equal(h) {
		t.Fatalf("rows=%+v last=%v", rows, last)
	}
	if rows[1].Counterparty != "member:o" || rows[1].Calls != 2 || rows[1].Units != 2 {
		t.Fatalf("member:o row %+v", rows[1])
	}
	if rows, _ := Aggregate(entries, h, now.Add(time.Hour)); len(rows) != 1 || !rows[0].Hour.Equal(h.Add(time.Hour)) {
		t.Fatalf("cursor rows %+v", rows)
	}
}

func TestValidate(t *testing.T) {
	h := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	ok := Row{Hour: h, Host: "c", Tool: "t", Unit: "call", Digest: "d", Counterparty: "member:o", Calls: 1, Units: 1}
	now := h.Add(2 * time.Hour)
	if err := ok.Validate(SideOfferer, now); err != nil {
		t.Fatal(err)
	}
	bad := []Row{ok, ok, ok, ok}
	bad[0].Hour = h.Add(time.Minute)
	bad[1].Unit = "usd"
	bad[2].Calls = -1
	bad[3].Counterparty = ""
	for i, r := range bad {
		if r.Validate(SideOfferer, now) == nil {
			t.Fatalf("bad[%d] accepted", i)
		}
	}
	if ok.Validate(SideOfferer, h.Add(time.Hour)) == nil {
		t.Fatal("open hour accepted")
	}
	c := ok
	c.Counterparty = ""
	if err := c.Validate(SideCaller, now); err != nil {
		t.Fatal(err)
	}
}

func TestClientReportAndLedger(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "no", 401)
			return
		}
		switch r.URL.Path {
		case ReportPath:
			var rep Report
			_ = json.NewDecoder(r.Body).Decode(&rep)
			_ = json.NewEncoder(w).Encode(ReportResult{Schema: ReportResultSchema, Accepted: len(rep.Rows)})
		case LedgerPath:
			if r.URL.Query().Get("tool") != "transcribe" || r.URL.Query().Get("by") != "member" {
				http.Error(w, r.URL.RawQuery, 400)
				return
			}
			_ = json.NewEncoder(w).Encode(Ledger{Schema: LedgerSchema, By: "member", Rows: []LedgerRow{{Tool: "transcribe", Calls: 3, Status: StatusMatched}}})
		}
	}))
	defer srv.Close()
	c := Client{BaseURL: srv.URL, Token: "tok"}
	h := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	res, err := c.Report(context.Background(), SideOfferer, "c", []Row{{Hour: h, Host: "c", Tool: "t", Unit: "call", Digest: "d", Counterparty: "member:o", Calls: 1, Units: 1}})
	if err != nil || res.Accepted != 1 {
		t.Fatalf("report %+v %v", res, err)
	}
	l, raw, err := c.Ledger(context.Background(), Query{Tool: "transcribe", By: "member"})
	if err != nil || len(l.Rows) != 1 || len(raw) == 0 {
		t.Fatalf("ledger %+v %v", l, err)
	}
	if _, err := (Client{BaseURL: srv.URL, Token: "bad"}).Report(context.Background(), SideCaller, "", []Row{{}}); err == nil {
		t.Fatal("401 not surfaced")
	}
	if _, _, err := (Client{BaseURL: srv.URL}).Ledger(context.Background(), Query{}); err == nil {
		t.Fatal("missing token accepted")
	}
}
