// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFilesBrandingUsesTheFolderIcon(t *testing.T) {
	h, closer, err := filesPanel(t.TempDir(), false)
	if err != nil {
		t.Fatalf("filesPanel: %v", err)
	}
	t.Cleanup(func() { _ = closer() })

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/public/static/favicon.svg", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("logo status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "image/svg+xml") {
		t.Fatalf("logo content-type = %q, want image/svg+xml", ct)
	}
	body := rec.Body.String()
	if !strings.Contains(body, filesLogoPath) {
		t.Errorf("branded logo does not carry the folder icon path:\n%s", body)
	}
	for _, stock := range []string{"prefix__", "#2bbcff", "#006498", "<rect"} {
		if strings.Contains(body, stock) {
			t.Errorf("branded icon still looks like the stock one (%q)", stock)
		}
	}
}

func TestFilesBrandingLeavesEverythingElseAlone(t *testing.T) {
	h, closer, err := filesPanel(t.TempDir(), false)
	if err != nil {
		t.Fatalf("filesPanel: %v", err)
	}
	t.Cleanup(func() { _ = closer() })

	// The SPA shell and its other assets must pass through to fbembed.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("index status = %d, want 200", rec.Code)
	}
	if strings.Contains(rec.Body.String(), filesLogoPath) {
		t.Error("index page unexpectedly contains the folder icon path")
	}
}

func TestFilesInjectsAppsControlAndTheme(t *testing.T) {
	h, closer, err := filesPanel(t.TempDir(), false)
	if err != nil {
		t.Fatalf("filesPanel: %v", err)
	}
	t.Cleanup(func() { _ = closer() })

	for _, tc := range []struct {
		name     string
		path     string
		prefix   string
		wantHref string
	}{
		{"root", "/", "", `href="/"`},
		{"deep_path", "/a/b/c", "", `href="/"`},
		{"prefixed_mount", "/a/b", "/matrix/app/files", `href="/matrix/app/"`},
		{"escaped_prefix", "/", `/matrix/"app/files`, `href="/matrix/&amp;#34;app/"`},
	} {
		if tc.name == "escaped_prefix" {
			tc.wantHref = `href="/matrix/&#34;app/"`
		}
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req.Header.Set("Accept", "text/html")
			if tc.prefix != "" {
				req.Header.Set("X-Forwarded-Prefix", tc.prefix)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			body := rec.Body.String()
			for _, want := range []string{`class="apps-button" ` + tc.wantHref, `<rect x="3" y="3"`} {
				if !strings.Contains(body, want) {
					t.Errorf("Files HTML missing %q", want)
				}
			}
		})
	}
}

func TestFilesNewTabOmitsAppsControl(t *testing.T) {
	// Per-request mode check: switching to OpenNewTab omits the Apps button.
	mode := OpenNewTab
	hNewTab, closerNewTab, err := filesPanelWithMode(t.TempDir(), false, func() string { return mode })
	if err != nil {
		t.Fatalf("filesPanelWithMode: %v", err)
	}
	t.Cleanup(func() { _ = closerNewTab() })
	reqNT := httptest.NewRequest(http.MethodGet, "/", nil)
	reqNT.Header.Set("Accept", "text/html")
	recNT := httptest.NewRecorder()
	hNewTab.ServeHTTP(recNT, reqNT)
	if strings.Contains(recNT.Body.String(), `class="apps-button"`) {
		t.Error("new-tab mode should not inject .apps-button")
	}
	mode = OpenSameTab
	recST := httptest.NewRecorder()
	hNewTab.ServeHTTP(recST, reqNT)
	if !strings.Contains(recST.Body.String(), `class="apps-button"`) {
		t.Error("same-tab mode should inject .apps-button after dynamic mode switch")
	}
}
