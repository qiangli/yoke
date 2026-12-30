package cligw

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
