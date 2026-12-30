package offer

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/qiangli/yoke/mcp"
	"github.com/qiangli/yoke/pkg/broker"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/cligw"
)

func TestOfferAgentTokenCapRefusesBeforeLaunch(t *testing.T) {
	rec := broker.OfferRecord{Name: "agent", TokenCap: 40, ShareAgent: true, Definition: json.RawMessage(`{"name":"agent","class":"agent","input":{"properties":{}}}`)}
	_, _, err := runOffer(t.Context(), rec, map[string]any{"token_cap": float64(41)})
	if err == nil || !strings.Contains(err.Error(), "token_cap exceeds offer cap") {
		t.Fatalf("oversize cap: %v", err)
	}
	rec.TokenCap = 0
	_, _, err = runOffer(t.Context(), rec, map[string]any{})
	if err == nil || !strings.Contains(err.Error(), "no token cap") {
		t.Fatalf("missing cap: %v", err)
	}
	argv, err := agentOfferArgv(ToolDefinition{Name: "agent", Class: "agent"}, 40, map[string]any{"instruction": "task"})
	if err != nil || !strings.Contains(strings.Join(argv, " "), "--max-tokens 40") {
		t.Fatalf("cap not passed to delegate: %q, %v", argv, err)
	}
}

func TestOfferToolArgsTypedNames(t *testing.T) {
	d := ToolDefinition{Input: map[string]any{"properties": map[string]any{"count": map[string]any{"type": "integer"}}}}
	if _, err := toolArgs(d, map[string]any{"other": "x"}); err == nil {
		t.Fatal("unknown argument admitted")
	}
	argv, err := toolArgs(d, map[string]any{"count": float64(3)})
	if err != nil || strings.Join(argv, " ") != "--count 3" {
		t.Fatalf("argv %q: %v", argv, err)
	}
}

// Another caller's words reach a model or an agent as text, never as the name
// of a file that this computer opens for them.
func TestOfferOneShotTextOnly(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Chdir(t.TempDir())
	if err := os.WriteFile("beside.json", []byte(`{"type":"object"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	call := func(principal, class string, args map[string]any) string {
		t.Helper()
		def := `{"name":"fixture","class":"` + class + `","input":{"properties":{}}}`
		// An ended context: a call that is admitted stops before any launch.
		ctx, cancel := context.WithCancel(cligw.WithPrincipal(t.Context(), principal))
		cancel()
		_, _, err := runOffer(ctx, broker.OfferRecord{Name: "fixture", TokenCap: 40, ShareAgent: true, Definition: json.RawMessage(def)}, args)
		if err == nil {
			t.Fatalf("%s %v: no error from the ended context", class, args)
		}
		return err.Error()
	}
	for _, principal := range []string{"peer", "member:x", ""} {
		for _, path := range []string{"beside.json", "./beside.json", "/etc/x", "bashy://peer/files-a/x"} {
			for class, args := range map[string]map[string]any{
				"agent": {"instruction": "read this", "file": path},
				"model": {"prompt": "p", "schema": path},
			} {
				if msg := call(principal, class, args); !strings.Contains(msg, "host paths are refused") {
					t.Errorf("%q %s %s: %s", principal, class, path, msg)
				}
			}
		}
		if msg := call(principal, "model", map[string]any{"prompt": "see /etc/x", "system": "s", "schema": ` {"type":"object"}`}); strings.Contains(msg, "refused for peer") {
			t.Errorf("%q: text refused: %s", principal, msg)
		}
	}
	if msg := call("owner", "agent", map[string]any{"instruction": "read this", "file": "beside.json"}); strings.Contains(msg, "refused for peer") {
		t.Errorf("owner: %s", msg)
	}
	// A new argument of either command is refused until it is named here as text.
	for class, cmd := range map[string]mcp.RegisteredCommand{"agent": chat.MCPAgentCommand(), "model": broker.MCPCommand()} {
		for _, f := range cmd.Schema.Flags {
			text := map[string]bool{"agent": true, "model": true, "prompt": true, "system": true, "instruction": true, "timeout": true, "max-tokens": true}[f.Name]
			if err := plainCallerArgs(class, map[string]any{f.Name: "x"}); (err == nil) != text {
				t.Errorf("%s --%s: %v", class, f.Name, err)
			}
		}
	}
}
