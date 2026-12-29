// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"net/http"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/atlas"
)

// The list of all apps goes to someone who may see it, with its text escaped.
func TestPageLinksVisitors(t *testing.T) {
	page := func(auth string) string {
		h := newTestHandler(t, Options{Panels: []Panel{
			{Name: "today", Label: "Today", Path: "/today/", Mode: atlas.WebProxy, Port: 1, Available: true, Source: "registered", Auth: auth},
			{Name: "secret", Label: "<b>Secret</b>", Path: "/secret/", Mode: atlas.WebInProcess, Available: true},
		}})
		w := do(h, http.MethodGet, "/today/", "127.0.0.1:1234", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /today/ (%s) = %d", auth, w.Code)
		}
		return w.Body.String()
	}
	if body := page(""); !strings.Contains(body, `href="secret/" data-app="secret">&lt;b&gt;Secret&lt;/b&gt;</a>`) {
		t.Error("the owner's page does not list the app, or not escaped")
	}
	if body := page(AuthPublic); strings.Contains(body, "ecret") || !strings.Contains(body, `data-app="today"`) {
		t.Error("a public page names another app")
	}
}
