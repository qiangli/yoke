// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/coopauth"
)

func TestTodayMarks(t *testing.T) {
	h := newTestHandler(t, Options{})
	for _, size := range []int{16, 180} {
		read := func(badge string) image.Image {
			path := fmt.Sprintf("/assets/today-%s-%d.png", badge, size)
			w := do(h, "GET", path, "127.0.0.1:1234", nil)
			img, err := png.Decode(w.Body)
			if w.Code != 200 || w.Header().Get("Content-Type") != "image/png" || err != nil || img.Bounds() != image.Rect(0, 0, size, size) {
				t.Fatalf("bad %s: %d %v", path, w.Code, err)
			}
			return img
		}
		house, cloud := read("house"), read("cloud")
		var differences int
		for y := 0; y < size; y++ {
			for x := 0; x < size; x++ {
				a, b := house.At(x, y), cloud.At(x, y)
				_, _, _, ha := a.RGBA()
				_, _, _, ca := b.RGBA()
				if ha != 65535 || ca != 65535 {
					t.Fatal("transparent tile")
				}
				if a != b {
					if x < size/4 || y < size/4 {
						t.Fatal("base Today drawing changed")
					}
					// Count the difference in silhouette, independent of hue.
					if (color.GrayModel.Convert(a).(color.Gray).Y < 128) != (color.GrayModel.Convert(b).(color.Gray).Y < 128) {
						differences++
					}
				}
			}
		}
		if differences < size*size/25 {
			t.Fatal("badge difference too small")
		}
	}
}

func todayMarkPage(t *testing.T, relayed bool) string {
	t.Helper()
	_, s, _ := newTodayChatTestServer(t)
	h := s.todayFrameHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(`<!doctype html><html><head><title>Today</title></head><body><h1>Today</h1>my feed</body></html>`))
	}))
	r := httptest.NewRequest("GET", "/", nil)
	if relayed {
		r.Header.Set(coopauth.HdrForwardedPrefix, "/matrix/h/demo/app/apps/today")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	return w.Body.String()
}

func TestTodayComputerMark(t *testing.T) {
	page := todayMarkPage(t, false)
	head, body, ok := strings.Cut(page, "</head>")
	if !ok || !strings.Contains(head, `rel="icon" type="image/png" sizes="16x16" href="assets/today-house-16.png"`) ||
		!strings.Contains(head, `rel="apple-touch-icon" sizes="180x180" href="assets/today-house-180.png"`) ||
		!strings.Contains(body, `<img src="assets/today-house-180.png"`) || strings.Contains(page, "today-cloud") {
		t.Fatal("missing house on computer Today")
	}
}

func TestTodayTabName(t *testing.T) {
	if !strings.Contains(todayMarkPage(t, false), "<title>Today · this computer</title>") {
		t.Fatal("tab must identify this computer")
	}
}

func TestTodayRelayedMark(t *testing.T) {
	page := todayMarkPage(t, true)
	for _, want := range []string{"<title>Today · this computer</title>", "today-house-16.png", "today-house-180.png", "<img ", "my feed"} {
		if !strings.Contains(page, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(page, "today-chat-slot") || strings.Contains(page, "today-cloud") || strings.Count(page, "<title>") != 1 {
		t.Fatal("wrong identity on the relay")
	}
}

// Only successful HTML from the page root is decorated, even if streamed.
// The feed, its data and upstream errors retain their exact contents.
func TestTodayRelayResponses(t *testing.T) {
	const script = `<script>const fake="<title>one</title><h1>two</h1>"</script>`
	first := `<!doctype html><html><head>` + script + `<ti`
	last := `tle>Day</title></head><body><h1>Work</h1>` + strings.Repeat("x", 100000)
	for _, tc := range []struct {
		path, mime string
		code       int
		mark       bool
	}{
		{"/index.html", "text/html", 200, true}, {"/", "text/html", 503, false}, {"/", "application/json", 200, false}, {"/feed", "text/html", 200, false},
	} {
		r := httptest.NewRequest("GET", tc.path, nil)
		w := httptest.NewRecorder()
		serveRelayedToday(w, r, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", tc.mime)
			w.WriteHeader(tc.code)
			w.Write([]byte(first))
			w.Write([]byte(last))
		}))
		page := w.Body.String()
		if w.Code != tc.code || !strings.Contains(page, script) || !strings.HasSuffix(page, strings.Repeat("x", 100000)) {
			t.Fatal("relay damaged the response", tc)
		}
		if tc.mark {
			if !strings.Contains(page, "<title>Today · this computer</title>") || !strings.Contains(page, `<h1><img src="assets/today-house-180.png"`) {
				t.Fatal("missing mark on streamed response")
			}
		} else if page != first+last {
			t.Fatalf("changed response %v", tc)
		}
	}
}
