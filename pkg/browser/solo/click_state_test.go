package solo

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/qiangli/yoke/pkg/browser/wire"
)

// Todo f7c2549815c6 over CDP (solo and probe share it): a toggled checkbox
// and a client-side route change are effects; an inert click is not. The
// cases are covered in full by the live page tests, on the same page.js.
func TestSoloClickSeesStateAndRouteChanges(t *testing.T) {
	if os.Getenv("BASHY_BROWSER_LIVE") == "" {
		t.Skip("live Chrome test disabled; set BASHY_BROWSER_LIVE=1 to run (launches a real Chrome)")
	}
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("BASHY_SECRETS_TOKEN", "")
	t.Setenv("BASHY_API_KEY", "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `<!doctype html><input type="checkbox" id="terms"><button id="inert">Nothing</button>
<a id="late" href="/programs" onclick="event.preventDefault(); setTimeout(() => history.pushState({}, '', '/programs'), 600)">Programs</a>`)
	}))
	defer srv.Close()
	ctx := context.Background()
	c := New(Config{})
	if !c.Available(ctx) {
		t.Skip("no Chrome or Chromium binary found")
	}
	defer c.Close()
	if res, err := c.Execute(ctx, wire.Action{Type: wire.ActionNavigate, URL: srv.URL}); err != nil || !res.Success {
		t.Fatalf("navigate: %+v, %v", res, err)
	}
	for _, tc := range []struct{ selector, effect string }{
		{"#terms", "dom-changed"}, {"#inert", "no-effect"}, {"#late", "navigated"},
	} {
		res, err := c.Execute(ctx, wire.Action{Type: wire.ActionClick, Selector: tc.selector})
		if err != nil || res.Content != "clicked: "+tc.effect {
			t.Errorf("click %s = %+v, %v; want clicked: %s", tc.selector, res, err, tc.effect)
		}
	}
}
