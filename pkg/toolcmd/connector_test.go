package toolcmd

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/fleet/fleettest"
)

const (
	connCall   = `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"mcp__claude_ai_Gmail__search_threads","input":{}}]}}`
	connOther  = `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"ToolSearch","input":{}}]}}`
	connResult = `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}`
	connDenied = `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","is_error":true,"content":"sign in"}]}}`
	connDone   = `{"type":"result","subtype":"success","is_error":false,"num_turns":2,"result":"3"}`
	connFailed = `{"type":"result","subtype":"error_during_execution","is_error":true,"num_turns":2,"result":"boom"}`
)

// Claude reports success for an answer it gave without the connector: it can
// answer before the connector has loaded, or the account has none.
func TestMissingConnectorIsUnavailable(t *testing.T) {
	const gmail = "mcp__claude_ai_Gmail__search_threads"
	for _, tc := range []struct {
		name, allow string
		events      []string
		want        string
	}{
		{"never called", "--allowedTools " + gmail, []string{connDone}, OutcomeUnavailable},
		{"only looked for", "--allowedTools " + gmail, []string{connOther, connResult, connDone}, OutcomeUnavailable},
		{"call refused", "--allowedTools " + gmail, []string{connCall, connDenied, connDone}, OutcomeUnavailable},
		{"no result", "--allowedTools " + gmail, []string{connCall, connDone}, OutcomeUnavailable},
		{"no events", "--allowedTools " + gmail, []string{`{"type":"result","is_error":false,"result":"3"}`}, OutcomeUnavailable},
		{"answered", "--allowedTools " + gmail, []string{connCall, connResult, connDone}, OutcomeSuccess},
		{"one of several", "--allowed-tools=Read,mcp__x__y," + gmail, []string{connCall, connResult, connDone}, OutcomeSuccess},
		{"whole server", "--allowedTools mcp__claude_ai_Gmail", []string{connCall, connResult, connDone}, OutcomeSuccess},
		{"failed turn stays an error", "--allowedTools " + gmail, []string{connFailed}, OutcomeError},
		{"no connector asked for", "--allowedTools Read", []string{connDone}, OutcomeSuccess},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubInvoke(t, strings.Join(tc.events, "\n"), 0, nil)
			cmd := fleet.ToolCommand{Name: "email.read", Slash: "/email.read {args}", Mode: "print", Effects: []string{"read"},
				Exec: "claude -p " + tc.allow + " --output-format stream-json --verbose {args}"}
			res, err := Run(context.Background(), claudeTool(), cmd, "count", Options{})
			if res.Outcome != tc.want {
				t.Fatalf("outcome = %q (%v), want %q", res.Outcome, err, tc.want)
			}
			if tc.want == OutcomeUnavailable && (!errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "mcp__claude_ai_Gmail") || !strings.Contains(err.Error(), "bashy claude mcp list")) {
				t.Fatalf("error names no connector or fix: %v", err)
			}
		})
	}
}

// A connector command whose output carries no events could never be seen to
// use its connector, so it is refused rather than always unavailable.
func TestConnectorCommandsStreamEvents(t *testing.T) {
	fleettest.Ring(t)
	tools, err := fleet.New().Tools(false)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, tool := range tools {
		for _, c := range tool.Commands {
			argv := strings.Fields(c.Exec)
			if len(connectorTools(argv)) == 0 {
				continue
			}
			n++
			if err := checkConnectorEvents(argv); err != nil {
				t.Errorf("%s:%s: %v", tool.Name, c.Name, err)
			}
		}
	}
	if n == 0 {
		t.Fatal("no shipped connector command")
	}

	cat := vendorFixture(t)
	rec := vendorRecord()
	rec.Exec = []string{"fakevendor", "--allowedTools", "mcp__x__y", "--output-format", "json", "-p", "{args}"}
	if err := cat.SaveCommand(rec); err == nil || !strings.Contains(err.Error(), "stream-json") {
		t.Fatalf("a connector record without events was added: %v", err)
	}
	rec.Exec[4] = "stream-json"
	if err := cat.SaveCommand(rec); err != nil {
		t.Fatal(err)
	}
}
