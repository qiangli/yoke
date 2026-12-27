package live

import (
	"bytes"
	"context"
	"encoding/base64"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/qiangli/yoke/pkg/browser/internal/shottest"
	"github.com/qiangli/yoke/pkg/browser/wire"
)

// Todo 15adb14a9582: a full-page capture repeated the first viewport, never
// reached the bottom, and reported success. Every row must be in the image
// once, or the capture must fail.
func TestExtensionE2EFullPageReachesTheBottom(t *testing.T) {
	fixtures := map[string]string{"/rows": shottest.Page(shottest.Cases[0])}
	for _, c := range shottest.Cases {
		fixtures["/"+strings.ReplaceAll(c.Name, " ", "-")] = shottest.Page(c)
	}
	// Another origin: only the extension can look into this frame.
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(fixtures["/rows"]))
	}))
	defer foreign.Close()
	framed := shottest.Case{Name: "framed from another site", Refused: "frame",
		Body: `<style>body{margin:0}</style><iframe src="` + strings.Replace(foreign.URL, "127.0.0.1", "localhost", 1) + `" style="border:0;width:100%;height:100vh;display:block"></iframe>`}
	fixtures["/framed-from-another-site"] = shottest.Page(framed)
	svc, tab := startExtensionE2E(t, fixtures, "/rows")
	var origin string
	if err := chromedp.Run(tab, chromedp.Evaluate("location.origin", &origin)); err != nil {
		t.Fatal(err)
	}
	// Both kinds of capture also run first, before Chrome's debugger bar is up:
	// it resizes the page under them.
	cases := append(shottest.Cases[:len(shottest.Cases):len(shottest.Cases)], framed, shottest.Cases[0], shottest.Cases[2])
	for i, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			if i > len(shottest.Cases) {
				time.Sleep(6 * time.Second) // the bar goes away 5 s after the last use
			}
			if err := chromedp.Run(tab, chromedp.Navigate(origin+"/"+strings.ReplaceAll(c.Name, " ", "-"))); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			res, err := svc.Execute(ctx, wire.Action{Type: wire.ActionScreenshot, FullPage: true})
			if err != nil {
				t.Fatal(err)
			}
			if c.Refused != "" {
				if res.Success || !strings.Contains(res.Error, c.Refused) {
					t.Fatalf("success=%t error=%q, want a refusal naming %q", res.Success, res.Error, c.Refused)
				}
				return
			}
			if !res.Success {
				t.Fatal(res.Error)
			}
			raw, err := base64.StdEncoding.DecodeString(res.Image)
			if err != nil {
				t.Fatal(err)
			}
			img, err := png.Decode(bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			if err := shottest.Said(c, res.Content, res.Data); err != nil {
				t.Error(err)
			}
			if err := shottest.Check(img, c.Rows); err != nil {
				t.Fatalf("%v (%s)", err, res.Data)
			}
		})
	}
}
