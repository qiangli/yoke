// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/atlas"
)

// Each page says how it can be shown. The header and the frame rule read the same
// report, and a page that says nothing is a full page.
func TestPagesReportTheirViews(t *testing.T) {
	var beside []string
	for _, p := range stockPanels() {
		if slices.Contains(p.Views, atlas.WebViewBeside) {
			beside = append(beside, p.Name)
		}
	}
	slices.Sort(beside)
	if want := []string{"accounts", "inbox", "mb", "sprint", "team"}; !slices.Equal(beside, want) {
		t.Errorf("pages beside the chat = %v, want %v", beside, want)
	}

	both := []string{atlas.WebViewBeside, atlas.WebViewFull}
	panels := []Panel{
		{Name: "today", Label: "Today", Path: "/today/", Mode: atlas.WebProxy, Port: 1, Available: true},
		{Name: "inbox", Label: "Inbox", Path: "/inbox/", Mode: atlas.WebInProcess, Available: true, Views: both},
		{Name: "quiet", Label: "Quiet", Path: "/quiet/", Mode: atlas.WebInProcess, Available: true},
		{Name: "full", Label: "Full", Path: "/full/", Mode: atlas.WebInProcess, Available: true, Views: []string{atlas.WebViewFull}},
		{Name: "gone", Label: "Gone", Path: "/gone/", Mode: atlas.WebInProcess, Views: both},
		{Name: "odd", Label: "Odd", Path: "/odd/ *", Mode: atlas.WebInProcess, Available: true, Views: both},
	}
	h := newTestHandler(t, Options{Panels: panels, LookStorePath: filepath.Join(t.TempDir(), "ui.json")})
	w := do(h, http.MethodGet, "/today/", "127.0.0.1:1234", nil)
	if csp := w.Header().Get("Content-Security-Policy"); csp != "frame-src localhost/inbox/" {
		t.Errorf("frames = %q", csp)
	}
	body := w.Body.String()
	if !strings.Contains(body, `data-app="inbox" data-beside`) {
		t.Error("the header does not offer Inbox beside the chat")
	}
	for _, name := range []string{"quiet", "full", "odd"} {
		if !strings.Contains(body, `data-app="`+name+`"`) || strings.Contains(body, `data-app="`+name+`" data-beside`) {
			t.Errorf("%s must be listed as a full page", name)
		}
	}

	// Who chose to open apps in a new tab gets that, not the place beside the chat.
	if w := lookPut(t, h, OpenNewTab); w.Code != http.StatusOK {
		t.Fatalf("open apps in a new tab = %d", w.Code)
	}
	if body := do(h, http.MethodGet, "/today/", "127.0.0.1:1234", nil).Body.String(); !strings.Contains(body, `data-app="inbox" target="_blank" rel="noopener"`) {
		t.Error("Inbox does not follow the new-tab setting")
	}

	// An app's own description cannot ask for the place beside the chat.
	m, err := ParseMeta([]byte(`{"schema_version":"` + MetaSchema + `","name":"x","port":9,"views":["beside"]}`))
	if err != nil {
		t.Fatal(err)
	}
	m.Normalize("x", 0)
	if err := m.Validate(nil); err != nil {
		t.Errorf("an app that reports views is still an app: %v", err)
	}

	// A paired device is offered only what it was given.
	s := &server{panels: panels}
	r := httptest.NewRequest(http.MethodGet, "/today/", nil)
	if got := s.besidePaths(r); !slices.Equal(got, []string{"/inbox/"}) {
		t.Errorf("own computer = %v", got)
	}
	for scope, want := range map[string][]string{"mb": nil, "inbox": {"/inbox/"}} {
		r := r.WithContext(context.WithValue(r.Context(), pairedDeviceKey{}, device{Scope: []string{scope}}))
		if got := s.besidePaths(r); !slices.Equal(got, want) {
			t.Errorf("device with %s = %v, want %v", scope, got, want)
		}
	}
}
