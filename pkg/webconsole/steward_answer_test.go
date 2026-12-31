package webconsole

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/steward"
)

type answerHost struct {
	status meet.StewardStatus
	calls  []meet.StewardConditionalChange
}

func (h *answerHost) Status(context.Context) (meet.StewardStatus, error) { return h.status, nil }
func (h *answerHost) Start(context.Context, meet.StewardStartRequest, string) (string, error) {
	panic("unexpected start")
}
func (h *answerHost) Stop(context.Context, string) (string, error) { panic("unexpected stop") }

type conditionalAnswerHost struct{ *answerHost }

func (h *conditionalAnswerHost) ChangeConditional(_ context.Context, c meet.StewardConditionalChange, _ string) (string, error) {
	h.calls = append(h.calls, c)
	return "start", nil
}

func TestStewardNeedConditionalAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, body       string
		supported, stale bool
		want, calls      int
	}{
		{"yes", `{"verdict":"allow","option":"allow"}`, true, false, 200, 1},
		{"unsupported", `{"verdict":"allow"}`, false, false, 409, 0},
		{"stale", `{"verdict":"allow"}`, true, true, 409, 0},
		{"expired", `{"verdict":"allow"}`, true, false, 409, 0},
		{"no", `{"verdict":"deny","option":"deny"}`, true, false, 200, 0},
		{"conflicting option", `{"verdict":"allow","option":"deny"}`, true, false, 400, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateNeedsStore(t)
			t.Setenv("BASHY_HOME", t.TempDir())
			t.Setenv("USER", currentOSUser())
			auth := steward.Authority{Vacant: true, Epoch: 3}
			q := stewardQuestion{Type: "steward-start-v1", Member: "agent-a", Binding: "agent:a", Action: "claim the vacant steward seat", Authority: auth}
			b, _ := json.Marshal(q)
			title := fmt.Sprintf("Allow %s (%s) to %s at epoch %d? Answer this on the page or your phone.", q.Member, q.Binding, q.Action, q.Authority.Epoch)
			ttl := time.Duration(0)
			if tc.name == "expired" {
				ttl = time.Nanosecond
			}
			req := raiseNeed(t, ask.NeedSpec{TTL: ttl, Kind: ask.NeedApproval, At: "owner", Title: title, Key: "steward-start:" + string(b), Refs: []string{string(b)}, Options: []ask.ApprovalOption{{ID: "allow", Name: "Yes"}, {ID: "deny", Name: "No"}}})
			h := &answerHost{status: meet.StewardStatus{Authority: &auth, Bindings: map[string]string{"agent-a": "agent:a"}}}
			if tc.stale {
				h.status.Bindings["agent-a"] = "changed"
			}
			old := meet.StewardHost
			t.Cleanup(func() { meet.StewardHost = old })
			if tc.supported {
				meet.StewardHost = &conditionalAnswerHost{h}
			} else {
				meet.StewardHost = h
			}
			s := stewardDashboardServer(t.Context())
			handler := s.stewardHandler()
			value, err := s.sessions.Mint(currentOSUser())
			if err != nil {
				t.Fatal(err)
			}
			cookie := &http.Cookie{Name: sessionCookie, Value: value}
			w := postAnswer(handler, req.ID, tc.body, cookie)
			if w.Code != tc.want {
				t.Fatalf("answer %d: %s", w.Code, w.Body.String())
			}
			if len(h.calls) != tc.calls {
				t.Fatalf("calls %v", h.calls)
			}
			if tc.calls == 1 {
				c := h.calls[0]
				if c.Agent != q.Member || c.Binding != q.Binding || c.Action != q.Action || c.Authority.Epoch != 3 || c.RequestID != req.ID || c.Origin != "page-sign-in" {
					t.Fatalf("change %+v", c)
				}
			}
			if tc.name == "yes" {
				w = postAnswer(handler, req.ID, tc.body, cookie)
				if w.Code != 409 || len(h.calls) != 1 {
					t.Fatalf("duplicate %d calls %d: %s", w.Code, len(h.calls), strings.TrimSpace(w.Body.String()))
				}
			}
		})
	}
}
