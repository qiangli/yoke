package live

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/shape/state"
)

func TestVisitFramePrivate(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	svc, dial := shapeHub(t)
	messages := captureShape(t, ShapeReceipt{}, nil)
	send := func(origin, title string) {
		t.Helper()
		conn := dial(origin)
		if err := conn.WriteJSON(wsResponse{Method: "_visit", Result: mustJSON(map[string]string{"address": "https://example.invalid/read", "title": title})}); err != nil {
			t.Fatal(err)
		}
		// A following hello is a barrier on the same socket. A visit has no reply.
		if err := conn.WriteJSON(wsResponse{Method: "_hello", Result: mustJSON(extHello{Version: "99." + title})}); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(3 * time.Second); svc.hub.ExtVersion() != "99."+title; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("visit barrier failed")
			}
		}
		leave(t, svc, conn)
	}
	file := filepath.Join(home, "shape", "visits.jsonl")
	// Unattended shaping is opt-in (off by default): nothing is written.
	send(extOrigin, "default-off")
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("visit file written with auto off: err=%v", err)
	}
	if err := state.SetAuto(home, true); err != nil {
		t.Fatal(err)
	}
	if code, _ := dialHub(t, svc, "/ws", "", "https://example.invalid"); code != http.StatusForbidden {
		t.Fatalf("a web page opened the socket: %d", code)
	}
	send("", "forged")
	send(extOrigin, "private")
	if err := state.SetAuto(home, false); err != nil {
		t.Fatal(err)
	}
	send(extOrigin, "disabled")
	noShape(t, messages)
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Address, Title string
		Time           time.Time
	}
	if err = json.Unmarshal(data, &got); err != nil || got.Title != "private" || got.Address != "https://example.invalid/read" || got.Time.IsZero() {
		t.Fatalf("unexpected visits %s (%v)", data, err)
	}
}

func TestVisitDownloadDisclosure(t *testing.T) {
	readme := extensionFile(t, "README.md")
	for _, word := range []string{"address, title", "time", "stays on this machine", "bashy shape auto off"} {
		if !strings.Contains(readme, word) {
			t.Errorf("download README lacks %q", word)
		}
	}
}

func TestExtensionE2EVisits(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	if err := state.SetAuto(home, true); err != nil { // off by default: nothing is recorded
		t.Fatal(err)
	}
	_, ctx := startExtensionE2E(t, map[string]string{"/": "<title>start</title>", "/read": "<title>Read one</title>"}, "/")
	var base string
	if err := chromedp.Run(ctx, chromedp.Location(&base)); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(ctx, chromedp.Navigate(base+"read")); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		data, _ := os.ReadFile(filepath.Join(home, "shape", "visits.jsonl"))
		if strings.Contains(string(data), base+"read") && strings.Contains(string(data), "Read one") {
			return
		}
	}
	t.Fatal("the extension did not record the completed page")
}
