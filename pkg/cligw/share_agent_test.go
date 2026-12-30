package cligw

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/toolcmd"
)

// The text door asks the same question as an offer: a peer's words start an
// agent only after the owner's yes for that peer, by name or by capability.
func TestShareAgentAtTheTextDoor(t *testing.T) {
	runner := &fakeRunner{res: toolcmd.Result{Outcome: toolcmd.OutcomeSuccess, Text: "done"}}
	server := newSlashServer(t, runner)
	call := func(principal string, shared bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(fmt.Sprintf(`{"model":"auto","messages":[{"role":"user","content":%q}]}`, "hello")))
		req.Header.Set("Authorization", "Bearer "+server.Token())
		req.Header.Set(FilterHeader, "slash=plan")
		ctx := context.Background()
		if principal != "" {
			ctx = WithPrincipal(ctx, principal)
		}
		if shared {
			ctx = WithAgentShared(ctx)
		}
		w := httptest.NewRecorder()
		server.Handler().ServeHTTP(w, req.WithContext(ctx))
		return w
	}
	if w := call("peer:bob", false); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "bashy llm peer set bob --share-agent") || len(runner.calls) != 0 {
		t.Fatalf("peer without the yes: %d %s, %d runs", w.Code, w.Body, len(runner.calls))
	}
	for i, c := range []struct {
		principal string
		shared    bool
	}{{"peer:bob", true}, {"owner", false}, {"", false}} {
		if w := call(c.principal, c.shared); w.Code != http.StatusOK || len(runner.calls) != i+1 {
			t.Fatalf("%+v: %d %s, %d runs", c, w.Code, w.Body, len(runner.calls))
		}
	}
}

// A plain request starts a program too. Another person's request is answered
// only by a tool whose own tools the gateway turns off, whatever it names.
func TestShareAgentAtACompletion(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	catalog := installSlashFleet(t) // claude: warm-four (L4), small-two (L2); fakecold: cold-four (L4)
	tool, _ := catalog.fleet.Tool("claude")
	tool.CLI.Launch.GatewayArgs = []fleet.GatewayArgStep{{Action: "append", Args: []string{"--tools", ""}}}
	if err := catalog.fleet.SaveTool(tool); err != nil {
		t.Fatal(err)
	}
	server, err := NewServer(ServerOptions{Catalog: NewFleetCatalog(catalog.fleet), Quota: &fakeQuota{headroom: map[string]float64{"sonnet-x": .2, "gpt-x": .8}, refused: map[string]string{}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	server.router.lookPath = func(name string) (string, error) { return name, nil }
	bob := WithPrincipal(t.Context(), "peer:bob")
	for _, c := range []struct {
		name, model string
		ctx         context.Context
		agent, says string
	}{
		{"named agent", "cold-four", bob, "", "bashy llm peer set bob --share-agent"},
		{"model of that agent only", "gpt-x", bob, "", "bashy llm peer set bob --share-agent"},
		{"band", "L4", bob, "warm-four", ""},
		{"agent without tools", "warm-four", bob, "warm-four", ""},
		{"offered model", "gpt-x", WithNoAgent(WithPrincipal(t.Context(), "owner")), "", "bashy offer gpt-x --share-agent"},
		{"after the yes", "cold-four", WithAgentShared(bob), "cold-four", ""},
		{"owner", "cold-four", WithPrincipal(t.Context(), "owner"), "cold-four", ""},
		{"own door", "cold-four", t.Context(), "cold-four", ""},
	} {
		got, err := server.ResolveAgent(c.ctx, c.model, "")
		if c.says != "" {
			if err == nil || !strings.Contains(err.Error(), c.says) {
				t.Errorf("%s: chose %q, %v", c.name, got.Name, err)
			}
			if _, err := server.DialSticky(c.ctx, "cold-four"); err == nil || !strings.Contains(err.Error(), "--share-agent") {
				t.Errorf("%s: held session: %v", c.name, err)
			}
		} else if err != nil || got.Name != c.agent {
			t.Errorf("%s: chose %q, %v; want %s", c.name, got.Name, err, c.agent)
		}
	}
	// Over the wire, with auto as well.
	for model, want := range map[string]int{"cold-four": http.StatusForbidden, "gpt-x": http.StatusForbidden} {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"`+model+`","messages":[{"role":"user","content":"read my files"}]}`))
		req.Header.Set("Authorization", "Bearer "+server.Token())
		w := httptest.NewRecorder()
		server.Handler().ServeHTTP(w, req.WithContext(WithPrincipal(req.Context(), "peer:bob")))
		if w.Code != want || !strings.Contains(w.Body.String(), "--share-agent") {
			t.Errorf("%s: %d %s", model, w.Code, w.Body)
		}
	}
	for _, a := range server.catalog.Candidates(bob, Selector{Raw: "auto", Kind: SelectorAuto}, Filter{}) {
		if a.Tool != "claude" {
			t.Errorf("auto offers %s to another person", a.Name)
		}
	}
}

// The shipped catalog: which tools answer without tools of their own.
func TestAnswersOnlyShippedTools(t *testing.T) {
	cat := fleet.New(fleet.WithRoot(t.TempDir()), fleet.WithoutCloudOverlay())
	tools, _ := cat.Tools(true)
	var got []string
	for _, tool := range tools {
		if fleet.AnswersOnly(tool) {
			got = append(got, tool.Name)
		}
		if tool.Name == "claude" {
			for _, warm := range []string{"acp", "stdin-stream-json"} {
				changed := tool
				changed.CLI.Launch.Warm = warm
				if warm != "acp" {
					changed.CLI.Launch.GatewayArgs = changed.CLI.Launch.GatewayArgs[:len(changed.CLI.Launch.GatewayArgs)-1]
				}
				if fleet.AnswersOnly(changed) {
					t.Errorf("claude, %s, with tools counts as without", warm)
				}
			}
		}
	}
	if strings.Join(got, " ") != "claude codex" {
		t.Errorf("tools that only answer: %v", got)
	}
}
