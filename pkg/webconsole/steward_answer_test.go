package webconsole

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/steward"
	"github.com/qiangli/yoke/pkg/websession"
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
		{"epoch", `{"verdict":"allow"}`, true, false, 409, 0},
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
			title := fmt.Sprintf("Allow %s (%s) to %s at epoch %d? Answer this on this computer's page or a paired phone on the same network, not through dhnt.io.", q.Member, q.Binding, q.Action, q.Authority.Epoch)
			ttl := time.Duration(0)
			if tc.name == "expired" {
				ttl = time.Nanosecond
			}
			req := raiseNeed(t, ask.NeedSpec{TTL: ttl, Kind: ask.NeedApproval, At: "owner", Title: title, Key: "steward-start:" + string(b), Refs: []string{string(b)}, Options: []ask.ApprovalOption{{ID: "allow", Name: "Yes"}, {ID: "deny", Name: "No"}}})
			h := &answerHost{status: meet.StewardStatus{Authority: &auth, Bindings: map[string]string{"agent-a": "agent:a"}}}
			if tc.name == "epoch" {
				changed := auth
				changed.Epoch++
				h.status.Authority = &changed
			}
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
			if tc.name == "epoch" && !strings.Contains(w.Body.String(), "epoch changed") {
				t.Fatalf("missing epoch reason: %s", w.Body.String())
			}
			if len(h.calls) != tc.calls {
				t.Fatalf("calls %v", h.calls)
			}
			if tc.calls == 1 {
				c := h.calls[0]
				if c.Agent != q.Member || c.Binding != q.Binding || c.Action != q.Action || c.Authority.Epoch != 3 || c.RequestID != req.ID || !strings.HasPrefix(c.Origin, "page-sign-in:") || c.Owner != currentOSUser() || !c.ExpiresAt.Equal(req.Expires) {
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

func TestStewardPhoneIntegration(t *testing.T) {
	for _, tc := range []struct {
		name   string
		scope  []string
		revoke bool
		want   int
	}{
		{"paired", []string{"sprint"}, false, 200}, {"scope denied", []string{"today"}, false, 403}, {"pairing revoked", []string{"sprint"}, true, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateNeedsStore(t)
			t.Setenv("BASHY_HOME", t.TempDir())
			t.Setenv("USER", currentOSUser())
			auth := steward.Authority{Vacant: true, Epoch: 3}
			q := stewardQuestion{Type: "steward-start-v1", Member: "agent-a", Binding: "agent:a", Action: "claim the vacant steward seat", Authority: auth}
			b, _ := json.Marshal(q)
			title := fmt.Sprintf("Allow %s (%s) to %s at epoch %d? Answer this on this computer's page or a paired phone on the same network, not through dhnt.io.", q.Member, q.Binding, q.Action, q.Authority.Epoch)
			req := raiseNeed(t, ask.NeedSpec{Kind: ask.NeedApproval, At: "owner", Title: title, Key: "steward-start:" + string(b), Refs: []string{string(b)}, Options: []ask.ApprovalOption{{ID: "allow", Name: "Yes"}, {ID: "deny", Name: "No"}}})
			host := &answerHost{status: meet.StewardStatus{Authority: &auth, Bindings: map[string]string{q.Member: q.Binding}}}
			old := meet.StewardHost
			meet.StewardHost = &conditionalAnswerHost{host}
			t.Cleanup(func() { meet.StewardHost = old })
			h, store := pairEnv(t)
			cookie := redeemScan(t, h, store, tc.scope, time.Hour)
			if tc.revoke {
				if _, err := store.revokeAll(); err != nil {
					t.Fatal(err)
				}
			}
			var w *httptest.ResponseRecorder
			if tc.name == "paired" {
				results := make(chan *httptest.ResponseRecorder, 2)
				var wg sync.WaitGroup
				for i := 0; i < 2; i++ {
					wg.Add(1)
					go func() {
						defer wg.Done()
						results <- postAnswer(h, req.ID, `{"verdict":"allow","option":"allow"}`, cookie)
					}()
				}
				wg.Wait()
				close(results)
				codes := map[int]int{}
				for result := range results {
					codes[result.Code]++
					if result.Code == 200 {
						w = result
					}
				}
				if codes[200] != 1 || codes[409] != 1 {
					t.Fatalf("duplicate results %v", codes)
				}
			} else {
				w = postAnswer(h, req.ID, `{"verdict":"allow","option":"allow"}`, cookie)
			}
			if w.Code != tc.want {
				t.Fatalf("answer %d: %s", w.Code, w.Body.String())
			}
			if tc.want == 200 {
				if len(host.calls) != 1 || !strings.HasPrefix(host.calls[0].Origin, "paired-phone:") {
					t.Fatalf("calls %+v", host.calls)
				}
			} else if len(host.calls) != 0 {
				t.Fatalf("unexpected call %+v", host.calls)
			}
		})
	}
}

func TestStewardOldSessionReSignIn(t *testing.T) {
	isolateNeedsStore(t)
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("USER", currentOSUser())
	q := stewardQuestion{Type: "steward-start-v1", Member: "agent-a", Binding: "agent:a", Action: "claim the vacant steward seat", Authority: steward.Authority{Vacant: true, Epoch: 3}}
	b, _ := json.Marshal(q)
	title := fmt.Sprintf("Allow %s (%s) to %s at epoch %d? Answer this on this computer's page or a paired phone on the same network, not through dhnt.io.", q.Member, q.Binding, q.Action, q.Authority.Epoch)
	req := raiseNeed(t, ask.NeedSpec{Kind: ask.NeedApproval, At: "owner", Title: title, Key: "steward-start:" + string(b), Refs: []string{string(b)}})
	s := stewardDashboardServer(t.Context())
	secret := []byte("test legacy session secret")
	s.sessions = websession.NewStore(time.Hour, secret)
	user := currentOSUser()
	exp := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(user + "|" + exp))
	value := "v1|" + base64.RawURLEncoding.EncodeToString([]byte(user)) + "|" + exp + "|" + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if _, ok := s.sessions.Validate(value); !ok {
		t.Fatal("legacy session invalid")
	}
	if _, ok := s.sessions.AuditID(value); ok {
		t.Fatal("legacy session has audit id")
	}
	w := postAnswer(s.stewardHandler(), req.ID, `{"verdict":"allow"}`, &http.Cookie{Name: sessionCookie, Value: value})
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Sign in again on this page, then answer once more") || !strings.Contains(w.Body.String(), "not through dhnt.io") {
		t.Fatalf("legacy answer %d: %s", w.Code, w.Body.String())
	}
	if _, ok := ask.LoadDecision(req.ID); ok {
		t.Fatal("legacy answer settled")
	}
	fresh, err := s.sessions.Mint(user)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: fresh})
	r.Header.Set("X-Forwarded-Prefix", "/relay")
	_, err = s.stewardAnswer(r, req, user)
	if err == nil || !strings.Contains(err.Error(), "same network") || !strings.Contains(err.Error(), "not through dhnt.io") {
		t.Fatalf("relay refusal: %v", err)
	}
}
