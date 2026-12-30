// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"net/http"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/atlas"
)

// A page open to strangers does not say what else this computer has, and the
// record of open requests is one small answer.
func TestTopBarOnlyForReaders(t *testing.T) {
	sprint := Panel{Name: "sprint", Label: "Sprint", Path: "/sprint/", Available: true, Views: []string{atlas.WebViewBeside}, Mode: atlas.WebInProcess}
	team := Panel{Name: "team", Label: "Team", Path: "/team/", Available: true, Views: []string{atlas.WebViewBeside}, Mode: atlas.WebInProcess}
	for _, public := range []bool{false, true} {
		if public {
			team.Auth = AuthPublic
		}
		h := newTestHandler(t, Options{Panels: []Panel{sprint, team}})
		body := do(h, "GET", "/team/", "127.0.0.1:5555", nil).Body.String()
		if got := strings.Contains(body, `id="needs-btn"`); got == public {
			t.Errorf("public=%v: bell written = %v", public, got)
		}
	}
	w := do(newTestHandler(t, Options{Panels: []Panel{sprint}}), "GET", "/api/sprint/needs", "127.0.0.1:5555", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"approvals"`) || w.Body.Len() > 1000 {
		t.Errorf("/api/sprint/needs = %d %.300s", w.Code, w.Body.String())
	}
}
