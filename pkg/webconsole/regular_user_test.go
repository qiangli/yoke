// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/board"
)

// The pages link to Today only where it can open: the app is registered and
// what it points at is there. Otherwise one line says how to set it up.
func TestTodayLinkOnlyWhereTodayIsSetUp(t *testing.T) {
	const link, setup = `<a href="today/"`, `<code>bashy brief install</code>`
	source := t.TempDir()
	for _, c := range []struct {
		name   string
		source string
		linked bool
	}{
		{"not registered", "", false},
		{"registered, its folder is gone", filepath.Join(source, "gone"), false},
		{"registered", source, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("BASHY_APPS_DIR", t.TempDir())
			if c.source != "" {
				writeAppRecord(t, "today", "name: today\ntype: shaped\nsource: "+strconv.Quote(c.source)+"\n")
			}
			h := newTestHandler(t, Options{})
			for _, page := range []string{"/sprint/", "/team/"} {
				body := do(h, "GET", page, "127.0.0.1:5555", nil).Body.String()
				if strings.Contains(body, link) != c.linked || strings.Contains(body, setup) == c.linked {
					t.Errorf("%s: link=%t setup line=%t, want link=%t", page,
						strings.Contains(body, link), strings.Contains(body, setup), c.linked)
				}
			}
		})
	}
}

func putLook(h http.Handler, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("PUT", "/api/look", strings.NewReader(body))
	r.RemoteAddr, r.Host = "127.0.0.1:5555", "localhost"
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// Bashy's own sprints are off by default and switched in the same settings
// document as "Open apps"; one setting never resets the other.
func TestBashySprintsSetting(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	var hides []bool
	orig := collectBoardFn
	t.Cleanup(func() { collectBoardFn = orig })
	collectBoardFn = func(context.Context) (*board.Board, error) {
		hide := boardOptions().HideBashy
		hides = append(hides, hide)
		return &board.Board{BashyHidden: hide}, nil
	}
	h := newTestHandler(t, Options{})
	overview := func(want string) {
		t.Helper()
		if body := do(h, "GET", "/api/sprint", "127.0.0.1:5555", nil).Body.String(); !strings.Contains(body, want) {
			t.Fatalf("overview lacks %s: %s", want, body)
		}
	}
	if v := lookGet(t, h)["bashy_sprints"]; v != "hide" {
		t.Fatalf("default bashy_sprints = %v, want hide", v)
	}
	overview(`"bashy_hidden":true`)
	if w := lookPut(t, h, OpenNewTab); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body)
	}
	if w := putLook(h, `{"bashy_sprints":"show"}`); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body)
	}
	overview(`"bashy_hidden":false`) // at once, not after the board's TTL
	if w := lookPut(t, h, OpenSameTab); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body)
	}
	if m := lookGet(t, h); m["open_apps"] != OpenSameTab || m["bashy_sprints"] != "show" {
		t.Fatalf("one setting reset the other: %v", m)
	}
	for _, bad := range []string{`{"bashy_sprints":"yes"}`, `{}`} {
		if w := putLook(h, bad); w.Code != http.StatusBadRequest {
			t.Errorf("PUT %s = %d, want 400", bad, w.Code)
		}
	}
	if len(hides) != 2 || !hides[0] || hides[1] {
		t.Errorf("boards collected with hide = %v, want [true false]", hides)
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("BASHY_HOME"), "console", "ui.json")); err != nil {
		t.Error(err)
	}
}
