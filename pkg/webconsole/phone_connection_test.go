package webconsole

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/dispatch"
)

func TestPhoneStartConnection(t *testing.T) {
	for _, tc := range []struct {
		mode string
		want int
	}{{"disconnect", 201}, {"suspend", 201}, {"off", 403}, {"stopped", 403}, {"revoked", 403}, {"failure", 503}} {
		t.Run(tc.mode, func(t *testing.T) {
			h, s, owner, _, _ := phoneWorkBoard(t)
			choice := readWorkChoices(t, h, owner)[0]
			id, c := phoneTeamWriteCookie(t, s, "team", scopeTeamWrite, "today")
			p, err := teamPoolOpen(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			body := `{"name":"yara-tm","sprint":"` + choice.ID + `","request_id":"first","task":"check"}`
			r := managedPhoneReq("POST", "/api/today/chat/session", body, c)
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			b := p.Backend.(teamFakeBackend)
			start := b.start
			launches := 0
			b.start = func(lease context.Context, a dispatch.Agent) (agentpool.Session, error) {
				launches++
				if launches == 1 {
					switch tc.mode {
					case "off", "stopped":
						s.opts.phone.mu.Lock()
						if tc.mode == "off" {
							s.opts.phone.disarm("")
						} else {
							s.opts.phone.stopped = true
						}
						s.opts.phone.mu.Unlock()
						cancel()
					case "disconnect", "suspend":
						if tc.mode == "suspend" {
							s.opts.phone.mu.Lock()
							s.opts.phone.suspend("network lost")
							s.opts.phone.mu.Unlock()
						}

						cancel()
						if deadline, ok := lease.Deadline(); !ok || time.Until(deadline) > time.Minute {
							t.Error("missing independent start deadline")
						}
						if err := lease.Err(); err != nil {
							return agentpool.Session{}, err
						}
					case "revoked":
						if _, err := s.pairing.revoke(id); err != nil {
							t.Fatal(err)
						}
					case "failure":
						return agentpool.Session{}, errors.New("private server diagnostic")
					}
				}
				return start(lease, a)
			}
			p.Backend = b
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r.WithContext(ctx))
			if w.Code != tc.want || launches == 0 {
				t.Fatalf("starts %d, status %d: %s", launches, w.Code, w.Body.String())
			}
			if tc.mode == "failure" && (!strings.Contains(w.Body.String(), "computer") || strings.Contains(w.Body.String(), "bashy") || strings.Contains(w.Body.String(), "private")) {
				t.Error(w.Body.String())
			}
			if tc.want == 201 {
				w = httptest.NewRecorder()
				h.ServeHTTP(w, managedPhoneReq("POST", "/api/today/chat/session", body, c))
				if w.Code != 201 || launches != 1 {
					t.Fatalf("retry: %d, %d starts", w.Code, launches)
				}
			}
			sessions, err := p.Sessions()
			if err != nil {
				t.Fatal(err)
			}
			leases := 0
			for _, x := range sessions {
				if x.Lease != "" {
					leases++
				}
			}
			if (tc.want == 201) != (leases == 1) || leases > 1 {
				t.Fatalf("unexpected active leases: %d", leases)
			}
		})
	}
}
