package offer

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/usageledger"
)

func ledgerStub(t *testing.T) (*httptest.Server, *url.Values) {
	t.Helper()
	got := &url.Values{}
	doc := usageledger.Ledger{
		Schema: usageledger.LedgerSchema, Since: "2026-11-03T00:00:00Z", Until: "2026-12-03T00:00:00Z", By: "tool",
		Rows: []usageledger.LedgerRow{
			{Host: "c-host", Tool: "transcribe", OfferClass: "tool", Unit: "call", Counterparty: "member:o@example.test", Calls: 3, Units: 3, CallerCalls: 3, CallerUnits: 3, Status: usageledger.StatusMatched},
			{Host: "c-host", Tool: "llm", OfferClass: "llm", Unit: "token", Counterparty: "member:o@example.test", Calls: 1, Units: 42, CallerCalls: 0, CallerUnits: 0, Status: usageledger.StatusOffererOnly},
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != usageledger.LedgerPath {
			http.Error(w, "bad path", 404)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+"tok" {
			http.Error(w, "no", 401)
			return
		}
		q := r.URL.Query()
		*got = q
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(doc)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("BASHY_CLOUDBOX_URL", srv.URL)
	t.Setenv("BASHY_FLEET_TOKEN", "tok")
	t.Setenv("BASHY_API_KEY", "")
	return srv, got
}

func runLedger(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := newLedgerCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

func TestLedgerFlagsMapToQuery(t *testing.T) {
	_, got := ledgerStub(t)
	out, err := runLedger(t, "--host", "c-host", "--tool", "transcribe", "--peer", "member:o@example.test", "--by", "member", "--since", "2026-11-01", "--until", "2026-12-01T00:00:00Z", "--side", "caller")
	if err != nil {
		t.Fatalf("ledger: %v (%s)", err, out)
	}
	want := map[string]string{
		"host": "c-host", "tool": "transcribe", "counterparty": "member:o@example.test",
		"by": "member", "since": "2026-11-01T00:00:00Z", "until": "2026-12-01T00:00:00Z", "side": "caller",
	}
	for k, v := range want {
		if got.Get(k) != v {
			t.Errorf("query %s = %q, want %q (full %s)", k, got.Get(k), v, got.Encode())
		}
	}
	// Text output: one row per line with key, calls, units, unit, caller figures, status.
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("text lines = %d: %q", len(lines), out)
	}
	if !strings.Contains(lines[0], "member:o@example.test") || !strings.Contains(lines[0], "3 calls") || !strings.Contains(lines[0], "call") || !strings.Contains(lines[0], "matched") {
		t.Errorf("row0 %q", lines[0])
	}
	if !strings.Contains(lines[1], "42") || !strings.Contains(lines[1], "token") || !strings.Contains(lines[1], "offerer_only") {
		t.Errorf("row1 %q", lines[1])
	}
}

func TestLedgerJSONPassthrough(t *testing.T) {
	ledgerStub(t)
	out, err := runLedger(t, "--json", "--by", "tool")
	if err != nil {
		t.Fatalf("ledger --json: %v", err)
	}
	var doc usageledger.Ledger
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("json passthrough not a ledger doc: %v (%s)", err, out)
	}
	if doc.Schema != usageledger.LedgerSchema || len(doc.Rows) != 2 || doc.Rows[0].Tool != "transcribe" || doc.Rows[0].Status != "matched" {
		t.Fatalf("doc %+v", doc)
	}
	if !strings.Contains(out, `"schema":"dhnt-usage-ledger-v1"`) {
		t.Errorf("raw doc altered: %s", out)
	}
}

func TestLedgerMissingToken(t *testing.T) {
	ledgerStub(t)
	t.Setenv("BASHY_FLEET_TOKEN", "")
	t.Setenv("BASHY_API_KEY", "")
	out, err := runLedger(t)
	if err == nil || !strings.Contains(err.Error(), "BASHY_FLEET_TOKEN") {
		t.Fatalf("missing token err = %v out=%q", err, out)
	}
}

func TestLedgerMissingBase(t *testing.T) {
	t.Setenv("BASHY_CLOUDBOX_URL", "")
	t.Setenv("BASHY_FLEET_TOKEN", "tok")
	// CoordinationBase reads the pairing record; on a host with a pairing it
	// may be non-empty, so only assert the error path when it is empty.
	if _, err := ledgerClient(); err == nil {
		t.Skip("host has a coordination base configured")
	} else if !strings.Contains(err.Error(), "cloudbox base") {
		t.Fatalf("missing base err = %v", err)
	}
	// Also exercise via command when client resolution fails: force empty by
	// clearing env is covered above; command must surface the same error.
	cmd := newLedgerCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(nil)
	if err := cmd.Execute(); err == nil {
		t.Skip("host has a coordination base configured")
	}
}

func TestLedgerBadBy(t *testing.T) {
	ledgerStub(t)
	if _, err := runLedger(t, "--by", "bogus"); err == nil {
		t.Fatal("bad --by accepted")
	}
}

func TestMCPLedgerCommandReturnsRows(t *testing.T) {
	ledgerStub(t)
	cmd := MCPLedgerCommand()
	if cmd.Name != "offer_ledger" {
		t.Fatalf("name %q", cmd.Name)
	}
	stdout, stderr, exit := cmd.Run(t.Context(), []string{"--by", "member", "--tool", "transcribe"}, "", "")
	if exit != 0 {
		t.Fatalf("exit %d stderr %s", exit, stderr)
	}
	var doc usageledger.Ledger
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil || len(doc.Rows) != 2 {
		t.Fatalf("mcp rows %s err %v", stdout, err)
	}
	// Schema: all optional strings, by is an enum.
	schema := cmd.Schema.JSONSchema()
	props, _ := schema["properties"].(map[string]any)
	for _, name := range []string{"host", "tool", "peer", "by", "since", "until", "side"} {
		if _, ok := props[name]; !ok {
			t.Errorf("schema missing %q: %v", name, props)
		}
	}
	if req, _ := schema["required"].([]string); len(req) != 0 {
		t.Errorf("required = %v, want none", req)
	}
	byProp, _ := props["by"].(map[string]any)
	if _, ok := byProp["enum"]; !ok {
		t.Errorf("by has no enum: %v", byProp)
	}
}
