package live

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// handoff sends one `shape_handoff` frame and returns the answer's params.
func handoff(t *testing.T, c *websocket.Conn, nonce, op, id string) map[string]any {
	t.Helper()
	frame, err := json.Marshal(wsResponse{Method: "shape_handoff", Result: mustJSON(map[string]string{"nonce": nonce, "op": op, "id": id})})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.WriteMessage(websocket.TextMessage, frame); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		_, raw, err := c.ReadMessage()
		if err != nil {
			t.Fatalf("no _shape_handoff: %v", err)
		}
		var req wsRequest
		if json.Unmarshal(raw, &req) != nil || req.Method != "_shape_handoff" {
			continue
		}
		if req.ID != 0 || req.Params["nonce"] != nonce {
			t.Fatalf("answer id %d nonce %v, want 0 and %q", req.ID, req.Params["nonce"], nonce)
		}
		return req.Params
	}
}

// The picker's list and the person's decision are the handler's; the hub
// carries them, and only for the extension.
func TestShapeHandoffFrameIsAnsweredForTheExtensionOnly(t *testing.T) {
	svc, dial := shapeHub(t)
	type call struct{ op, id string }
	calls := make(chan call, 4)
	SetShapeHandoffHandler(func(_ context.Context, op, id string) (map[string]any, error) {
		calls <- call{op, id}
		if op == "deny" {
			return nil, errors.New("there is no candidate to decide")
		}
		return map[string]any{"choices": []map[string]string{{"id": "assistant:one"}}}, nil
	})
	t.Cleanup(func() { SetShapeHandoffHandler(nil) })

	ext := dial("chrome-extension://abcdefghijklmnop")
	got := handoff(t, ext, "n1", "agents", "")
	if got["ok"] != true || len(got["choices"].([]any)) != 1 {
		t.Fatalf("agents: %v", got)
	}
	if c := <-calls; c != (call{"agents", ""}) {
		t.Fatalf("handler saw %+v", c)
	}
	got = handoff(t, ext, "n2", "deny", "r1\nx")
	if got["ok"] != false || got["error"] != "there is no candidate to decide" {
		t.Fatalf("a refusal is answered, not dropped: %v", got)
	}
	if c := <-calls; c != (call{"deny", "r1 x"}) {
		t.Fatalf("the id is cleaned like every page-reachable field: %+v", c)
	}
	if got = handoff(t, ext, "n3", "launch", ""); got["ok"] != false {
		t.Fatalf("an unknown op: %v", got)
	}

	if code, _ := dialHub(t, svc, "/ws?takeover=1", "", "https://evil.example"); code != http.StatusForbidden {
		t.Fatalf("a web page opened the socket: %d", code)
	}
	leave(t, svc, ext)
	program := dial("")
	got = handoff(t, program, "n4", "approve", "r1")
	if got["ok"] != false || !strings.Contains(got["error"].(string), "only from the bashy extension") {
		t.Fatalf("a program without an origin decided for the person: %v", got)
	}
	select {
	case c := <-calls:
		t.Fatalf("the handler was reached from a program or for an unknown op: %+v", c)
	default:
	}

	// Connect in the extension takes the hub over from the program.
	SetShapeHandoffHandler(nil)
	if got = handoff(t, dial("chrome-extension://abcdefghijklmnop"), "n5", "agents", ""); got["ok"] != false {
		t.Fatalf("no handler: %v", got)
	}
}

// A press that names a picked agent carries its choice id to the handler.
func TestShapePressCarriesThePickedAgent(t *testing.T) {
	_, dial := shapeHub(t)
	got := captureShape(t, ShapeReceipt{Via: "request", To: "@me.one", Status: "handed off"}, nil)
	res := press(t, dial("chrome-extension://abcdefghijklmnop"), extShape{Nonce: "p1", TabID: 3, Who: "assistant:one"})
	if res["ok"] != true || res["via"] != "request" {
		t.Fatalf("answer: %v", res)
	}
	if m := <-got; m.Who != "assistant:one" || m.To != "" {
		t.Fatalf("message: %+v", m)
	}
}

// The popup has the picker and the request rows, and still one textarea.
func TestPopupHasTheAgentPicker(t *testing.T) {
	html := extensionFile(t, "popup.html")
	for _, want := range []string{`<select id="shape-who"`, `<div id="shape-requests">`} {
		if !strings.Contains(html, want) {
			t.Errorf("popup.html lacks %s", want)
		}
	}
	who, to := strings.Index(html, `id="shape-who"`), strings.Index(html, `id="shape-to"`)
	if !(who > 0 && who < to) {
		t.Errorf("the picker comes before the typed recipient: who %d, to %d", who, to)
	}
}
