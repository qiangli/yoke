package webconsole

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/fleet/fleettest"
)

func TestVoiceProviderHelper(t *testing.T) {
	if os.Getenv("VOICE_TEST_PROVIDER") != "1" {
		return
	}
	req, err := os.ReadFile(os.Getenv("BASHY_SVC_REQUEST"))
	var input struct{ Audio, Format string }
	if err != nil || json.Unmarshal(req, &input) != nil || input.Format != "txt" {
		os.Exit(2)
	}
	data, err := os.ReadFile(input.Audio)
	if err != nil || string(data) != "clip" || filepath.Ext(input.Audio) != ".webm" {
		os.Exit(3)
	}
	if os.WriteFile(filepath.Join(os.Getenv("BASHY_SVC_OUT"), "result.txt"), []byte("review me\n"), 0600) != nil {
		os.Exit(4)
	}
	fmt.Println(`{"schema_version":"bashy-svc-rod-v1","outputs":[{"path":"result.txt","media_type":"text/plain"}],"text":"provider title"}`)
	os.Exit(0)
}

func TestVoiceTranscribe(t *testing.T) {
	fleettest.Ring(t)
	t.Setenv("VOICE_TEST_PROVIDER", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	register := func(route string) {
		err := fleet.New().SaveCommand(fleet.Command{Name: "voice-" + route, Provides: []string{"transcribe"}, Route: route, Effects: []string{"read", "write"}, Exec: []string{exe, "-test.run=^TestVoiceProviderHelper$"}})
		if err != nil {
			t.Fatal(err)
		}
	}
	server := stewardDashboardServer(t.Context())
	request := func(method, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/voice/transcribe", strings.NewReader(body))
		r.Header.Set("Content-Type", "audio/webm;codecs=opus")
		r.RemoteAddr, r.Host = "127.0.0.1:1234", "127.0.0.1"
		r.ContentLength = -1
		w := httptest.NewRecorder()
		server.handleVoiceTranscribe(w, r)
		return w
	}
	register("api")
	t.Run("missing local provider", func(t *testing.T) {
		for _, method := range []string{"GET", "POST"} {
			w := request(method, "clip")
			if (method == "GET" && (w.Code != 200 || !strings.Contains(w.Body.String(), `"available":false`))) || (method == "POST" && w.Code != 503) || !strings.Contains(w.Body.String(), "bashy src fetch bashy") {
				t.Fatalf("%s %d %s", method, w.Code, w.Body)
			}
		}
	})
	register("oss")
	t.Run("transcript", func(t *testing.T) {
		w := request("GET", "")
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"available":true`) {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		w = request("POST", "clip")
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"text":"review me"`) {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	})
	t.Run("owner only", func(t *testing.T) {
		server.stewardWindow = false
		defer func() { server.stewardWindow = true }()
		if w := request("POST", "clip"); w.Code != http.StatusForbidden {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	})
	t.Run("size cap", func(t *testing.T) {
		if w := request("POST", strings.Repeat("x", voiceLimit+1)); w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	})
}
