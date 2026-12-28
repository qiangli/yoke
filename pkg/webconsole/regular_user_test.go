// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The pages link to Today only where it can open: the app is registered and
// what it points at is there. Otherwise one line says how to set it up.
func TestTodayLinkOnlyWhereTodayIsSetUp(t *testing.T) {
	const link, setup = `<a href="today/"`, `<code>bashy today install</code>`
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
