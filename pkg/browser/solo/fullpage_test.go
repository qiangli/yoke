package solo

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/browser/internal/shottest"
	"github.com/qiangli/yoke/pkg/browser/wire"
)

// Todo 15adb14a9582 over CDP (solo and probe share the stitcher): every row
// of the page is in the image once, or the capture fails.
func TestSoloFullPageReachesTheBottom(t *testing.T) {
	if os.Getenv("BASHY_BROWSER_LIVE") == "" {
		t.Skip("live Chrome test disabled; set BASHY_BROWSER_LIVE=1 to run (launches a real Chrome)")
	}
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("BASHY_SECRETS_TOKEN", "")
	t.Setenv("BASHY_API_KEY", "")
	pages := map[string]string{"/rows": shottest.Page(shottest.Cases[0])}
	for _, c := range shottest.Cases {
		pages["/"+strings.ReplaceAll(c.Name, " ", "-")] = shottest.Page(c)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, pages[r.URL.Path])
	}))
	defer srv.Close()
	ctx := context.Background()
	c := New(Config{})
	if !c.Available(ctx) {
		t.Skip("no Chrome or Chromium binary found")
	}
	defer c.Close()
	for _, tc := range shottest.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			if res, err := c.Execute(ctx, wire.Action{Type: wire.ActionNavigate, URL: srv.URL + "/" + strings.ReplaceAll(tc.Name, " ", "-")}); err != nil || !res.Success {
				t.Fatalf("navigate: %+v, %v", res, err)
			}
			shot := filepath.Join(t.TempDir(), "full.png")
			res, err := c.Execute(ctx, wire.Action{Type: wire.ActionScreenshot, FullPage: true, SavePath: shot})
			if err != nil {
				t.Fatal(err)
			}
			if tc.Refused != "" {
				if res.Success || !strings.Contains(res.Error, tc.Refused) {
					t.Fatalf("success=%t error=%q, want a refusal naming %q", res.Success, res.Error, tc.Refused)
				}
				return
			}
			if !res.Success {
				t.Fatal(res.Error)
			}
			if err := shottest.Said(tc, res.Content, res.Data); err != nil {
				t.Error(err)
			}
			if err := shottest.Check(decodeShot(t, shot), tc.Rows); err != nil {
				t.Fatalf("%v (%s)", err, res.Data)
			}
		})
	}
}
