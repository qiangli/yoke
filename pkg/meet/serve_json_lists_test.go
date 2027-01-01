package meet

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/issue"
)

func assertJSONArray(t *testing.T, label string, raw json.RawMessage) {
	t.Helper()
	if len(raw) == 0 {
		t.Errorf("%s: missing key, want JSON array []", label)
		return
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(raw, &arr); err != nil {
		t.Errorf("%s: want JSON array, got %s (%v)", label, string(raw), err)
		return
	}
	if arr == nil {
		t.Errorf("%s: got JSON null, want []", label)
	}
}

func assertOptionalJSONArrayNotNull(t *testing.T, label string, obj map[string]json.RawMessage, key string) {
	t.Helper()
	raw, ok := obj[key]
	if !ok {
		return
	}
	assertJSONArray(t, label+"."+key, raw)
}

func assertStateListsNotNull(t *testing.T, label string, raw json.RawMessage) {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("%s: decode state object: %v (%s)", label, err, string(raw))
	}
	assertJSONArray(t, label+".participants", fields["participants"])
	for _, opt := range []string{"agenda", "observers", "context"} {
		assertOptionalJSONArrayNotNull(t, label, fields, opt)
	}
}

type nilAgentsStewardHost struct{}

func (nilAgentsStewardHost) Status(context.Context) (StewardStatus, error) {
	return StewardStatus{Seat: "vacant"}, nil
}
func (nilAgentsStewardHost) Start(context.Context, StewardStartRequest, string) (string, error) {
	return "", nil
}
func (nilAgentsStewardHost) Stop(context.Context, string) (string, error) { return "", nil }

// TestServeFreshHomeJSONLists verifies that every JSON answer of `bashy meet
// serve` on a fresh HOME encodes empty lists as `[]` rather than `null`,
// matching pkg/meet/web/src/lib/contracts.ts without loosening client checks.
func TestServeFreshHomeJSONLists(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USER", "sample")
	t.Setenv("BASHY_HOME", filepath.Join(home, ".bashy"))
	t.Setenv("BASHY_MEET_DIR", filepath.Join(home, ".bashy", "meet"))
	t.Setenv("BASHY_ASK_DIR", filepath.Join(home, "ask"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(home, "run"))

	// Fresh home before any room exists: /api/rooms must return [] not null.
	srv := serveTest(t)
	resp0, body0 := doJSON(t, srv, "GET", "/api/rooms", nil)
	if resp0.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/rooms (empty): %d %s", resp0.StatusCode, body0)
	}
	assertJSONArray(t, "GET /api/rooms (empty)", body0)

	// Direct viewOf on an in-memory State with nil Participants must still marshal [].
	viewBytes, err := json.Marshal(viewOf(&State{ID: "mem-empty", Topic: "Mem", Status: "open"}))
	if err != nil {
		t.Fatalf("marshal viewOf: %v", err)
	}
	assertStateListsNotNull(t, "viewOf(nil participants)", viewBytes)

	// Fresh home boot: materialize the built-in steward room (no participants),
	// plus a new ad-hoc room with no participants, plus a legacy room whose
	// state.json already has `"participants": null` on disk.
	if _, err := EnsureConfiguredPermanentRooms(); err != nil {
		t.Fatalf("EnsureConfiguredPermanentRooms: %v", err)
	}
	freshRoom, err := Create(CreateOptions{
		Topic:       "Fresh Empty Room",
		NoSecretary: true,
		Out:         OutStore,
	})
	if err != nil {
		t.Fatalf("Create fresh room: %v", err)
	}
	legacyRoom, err := Create(CreateOptions{
		Topic:       "Legacy Null Participants",
		NoSecretary: true,
		Out:         OutStore,
	})
	if err != nil {
		t.Fatalf("Create legacy room: %v", err)
	}
	legacyPath := filepath.Join(home, ".bashy", "meet", legacyRoom.ID, "state.json")
	legacyBytes, err := os.ReadFile(legacyPath)
	if err != nil {
		t.Fatalf("read legacy state.json: %v", err)
	}
	var legacyMap map[string]any
	if err := json.Unmarshal(legacyBytes, &legacyMap); err != nil {
		t.Fatalf("unmarshal legacy state.json: %v", err)
	}
	legacyMap["participants"] = nil
	patched, err := json.MarshalIndent(legacyMap, "", "  ")
	if err != nil {
		t.Fatalf("marshal legacy state.json: %v", err)
	}
	if err := os.WriteFile(legacyPath, patched, 0o644); err != nil {
		t.Fatalf("write legacy state.json: %v", err)
	}

	// Isolate the action store so /actions and /actions/reconcile work offline.
	actionStore := &issue.Store{Root: filepath.Join(home, "issues"), Sub: "todo"}
	oldActionStore := ActionStore
	ActionStore = func() (*issue.Store, error) { return actionStore, nil }
	t.Cleanup(func() { ActionStore = oldActionStore })

	oldStewardHost := StewardHost
	StewardHost = nilAgentsStewardHost{}
	t.Cleanup(func() { StewardHost = oldStewardHost })

	// 1. Top-level list endpoints on a fresh home.
	resp, body := doJSON(t, srv, "GET", "/api/rooms", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/rooms: %d %s", resp.StatusCode, body)
	}
	assertJSONArray(t, "GET /api/rooms", body)
	var rawRooms []map[string]json.RawMessage
	if err := json.Unmarshal(body, &rawRooms); err != nil {
		t.Fatalf("decode /api/rooms: %v", err)
	}
	if len(rawRooms) < 2 {
		t.Fatalf("expected steward + new rooms, got %d (%s)", len(rawRooms), body)
	}
	for i, rm := range rawRooms {
		assertJSONArray(t, "GET /api/rooms["+string(rune('0'+i))+"].members", rm["members"])
	}

	resp, body = doJSON(t, srv, "GET", "/api/agents", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/agents: %d %s", resp.StatusCode, body)
	}
	assertJSONArray(t, "GET /api/agents", body)

	resp, body = doJSON(t, srv, "GET", "/api/dms", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/dms: %d %s", resp.StatusCode, body)
	}
	assertJSONArray(t, "GET /api/dms", body)

	resp, body = doJSON(t, srv, "GET", "/api/steward", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/steward: %d %s", resp.StatusCode, body)
	}
	var stewardObj map[string]json.RawMessage
	if err := json.Unmarshal(body, &stewardObj); err != nil {
		t.Fatalf("decode /api/steward: %v", err)
	}
	assertJSONArray(t, "GET /api/steward.agents", stewardObj["agents"])

	// 2. Room detail + /observe info frame for steward, fresh empty room, and legacy null room.
	for _, ref := range []string{"steward", freshRoom.ID, legacyRoom.ID} {
		resp, body = doJSON(t, srv, "GET", "/api/rooms/"+ref, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /api/rooms/%s: %d %s", ref, resp.StatusCode, body)
		}
		var detail map[string]json.RawMessage
		if err := json.Unmarshal(body, &detail); err != nil {
			t.Fatalf("decode /api/rooms/%s: %v", ref, err)
		}
		assertStateListsNotNull(t, "GET /api/rooms/"+ref+".state", detail["state"])

		conn := dialObserve(t, srv, ref)
		frame := readFrame(t, conn)
		conn.Close()
		if frame.Kind != "info" {
			t.Fatalf("/observe?room=%s: first frame kind = %q, want info", ref, frame.Kind)
		}
		assertStateListsNotNull(t, "/observe?room="+ref+" info.data", frame.Data)
	}

	// 3. Reopening a closed 0-participant room returns non-null participants.
	resp, body = doJSON(t, srv, "POST", "/api/rooms/"+freshRoom.ID+"/close", nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("POST /close: %d %s", resp.StatusCode, body)
	}
	resp, body = doJSON(t, srv, "POST", "/api/rooms/"+freshRoom.ID+"/open", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /open: %d %s", resp.StatusCode, body)
	}
	assertStateListsNotNull(t, "POST /api/rooms/"+freshRoom.ID+"/open", body)

	// 4. Brief, actions, reconcile, and DM detail on a fresh home.
	resp, body = doJSON(t, srv, "GET", "/api/rooms/steward/brief", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /brief: %d %s", resp.StatusCode, body)
	}
	var brief map[string]json.RawMessage
	if err := json.Unmarshal(body, &brief); err != nil {
		t.Fatalf("decode /brief: %v", err)
	}
	for _, sec := range []string{"changes", "decisions", "proposals", "objections", "owned"} {
		var s map[string]json.RawMessage
		if err := json.Unmarshal(brief[sec], &s); err != nil {
			t.Fatalf("decode /brief.%s: %v", sec, err)
		}
		assertJSONArray(t, "GET /brief."+sec+".items", s["items"])
	}
	assertJSONArray(t, "GET /brief.questions", brief["questions"])

	resp, body = doJSON(t, srv, "GET", "/api/rooms/steward/actions", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /actions: %d %s", resp.StatusCode, body)
	}
	var acts map[string]json.RawMessage
	if err := json.Unmarshal(body, &acts); err != nil {
		t.Fatalf("decode /actions: %v", err)
	}
	assertJSONArray(t, "GET /actions.actions", acts["actions"])

	resp, body = doJSON(t, srv, "POST", "/api/rooms/steward/actions/reconcile", map[string]any{"confirm": false})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /actions/reconcile: %d %s", resp.StatusCode, body)
	}
	var rec map[string]json.RawMessage
	if err := json.Unmarshal(body, &rec); err != nil {
		t.Fatalf("decode /actions/reconcile: %v", err)
	}
	assertJSONArray(t, "POST /actions/reconcile.affected", rec["affected"])

	resp, body = doJSON(t, srv, "GET", "/api/dms/steward", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/dms/steward: %d %s", resp.StatusCode, body)
	}
	var dm map[string]json.RawMessage
	if err := json.Unmarshal(body, &dm); err != nil {
		t.Fatalf("decode /api/dms/steward: %v", err)
	}
	assertJSONArray(t, "GET /api/dms/steward.events", dm["events"])

	// 5. Saved state.json on disk also writes [] rather than null.
	savedBytes, err := os.ReadFile(filepath.Join(home, ".bashy", "meet", freshRoom.ID, "state.json"))
	if err != nil {
		t.Fatalf("read saved state.json: %v", err)
	}
	assertStateListsNotNull(t, "state.json", savedBytes)
}

// TestServeFreshHomeBrowser opens the real embedded Meet SPA in headless Chrome
// against a fresh HOME (steward room + a new room with no participants) and
// verifies both open without the ZodError banner. Skipped unless
// MEET_BROWSER_CHROME points to a Chrome/Chromium binary.
func TestServeFreshHomeBrowser(t *testing.T) {
	chrome := strings.TrimSpace(os.Getenv("MEET_BROWSER_CHROME"))
	if chrome == "" {
		t.Skip("MEET_BROWSER_CHROME not set")
	}
	shotsDir := strings.TrimSpace(os.Getenv("MEET_BROWSER_SHOTS"))

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USER", "sample")
	t.Setenv("BASHY_HOME", filepath.Join(home, ".bashy"))
	t.Setenv("BASHY_MEET_DIR", filepath.Join(home, ".bashy", "meet"))
	t.Setenv("BASHY_ASK_DIR", filepath.Join(home, "ask"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(home, "run"))

	if _, err := EnsureConfiguredPermanentRooms(); err != nil {
		t.Fatalf("EnsureConfiguredPermanentRooms: %v", err)
	}
	newRoom, err := Create(CreateOptions{
		Topic:       "Fresh Pair Room",
		NoSecretary: true,
		Out:         OutStore,
	})
	if err != nil {
		t.Fatalf("Create new room: %v", err)
	}

	srv := serveTest(t)
	profile := filepath.Join(home, "chrome-profile")

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	in, send, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	out, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, chrome,
		"--headless", "--no-sandbox", "--disable-gpu", "--disable-dev-shm-usage",
		"--disable-background-networking", "--disable-sync", "--use-mock-keychain", "--password-store=basic",
		"--disable-default-apps", "--disable-extensions", "--disable-component-update",
		"--enable-automation", "--no-proxy-server", "--no-first-run", "--no-default-browser-check",
		"--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1, EXCLUDE localhost",
		"--window-size=1280,900", "--remote-debugging-pipe", "--user-data-dir="+profile, "about:blank")
	cmd.ExtraFiles = []*os.File{in, write}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start chrome: %v", err)
	}
	in.Close()
	write.Close()
	defer func() {
		cancel()
		_ = cmd.Wait()
		out.Close()
		send.Close()
	}()

	reader := bufio.NewReader(out)
	var mu sync.Mutex
	var reqSeq int
	var sessionID string
	call := func(method string, params map[string]any) map[string]any {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		reqSeq++
		id := reqSeq
		req := map[string]any{"id": id, "method": method, "params": params}
		if sessionID != "" {
			req["sessionId"] = sessionID
		}
		b, _ := json.Marshal(req)
		if _, err := send.Write(append(b, 0)); err != nil {
			t.Fatalf("%s write: %v", method, err)
		}
		for {
			msg, err := reader.ReadBytes(0)
			if err != nil {
				t.Fatalf("%s read: %v", method, err)
			}
			var resp struct {
				ID     int
				Error  map[string]any
				Result map[string]any
			}
			if err := json.Unmarshal(msg[:len(msg)-1], &resp); err != nil {
				t.Fatalf("%s decode: %v", method, err)
			}
			if resp.ID != id {
				continue
			}
			if resp.Error != nil || resp.Result["exceptionDetails"] != nil {
				t.Fatalf("%s error: %v %v", method, resp.Error, resp.Result["exceptionDetails"])
			}
			return resp.Result
		}
	}
	eval := func(expr string) any {
		return call("Runtime.evaluate", map[string]any{
			"expression": expr, "awaitPromise": true, "returnByValue": true,
		})["result"].(map[string]any)["value"]
	}
	waitFor := func(desc, cond string) {
		t.Helper()
		expr := fmt.Sprintf(`(async()=>{for(let i=0;i<100;i++){try{if(%s)return 'ok'}catch(e){}await new Promise(r=>setTimeout(r,100))}return 'timeout'})()`, cond)
		if eval(expr) != "ok" {
			body, _ := eval(`document.body ? document.body.innerText : ''`).(string)
			t.Fatalf("timed out waiting for %s\npage:\n%s", desc, body)
		}
	}
	shot := func(name string) {
		if shotsDir == "" {
			return
		}
		res := call("Page.captureScreenshot", map[string]any{"format": "png"})
		png, err := base64.StdEncoding.DecodeString(res["data"].(string))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(shotsDir, name), png, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	target := call("Target.createTarget", map[string]any{"url": "about:blank"})
	sessionID = call("Target.attachToTarget", map[string]any{"targetId": target["targetId"], "flatten": true})["sessionId"].(string)
	call("Page.enable", map[string]any{})
	call("Emulation.setDeviceMetricsOverride", map[string]any{"width": 1280, "height": 900, "deviceScaleFactor": 1, "mobile": false})

	// 1. Open the steward room on a fresh home.
	call("Page.navigate", map[string]any{"url": srv.URL + "/?room=steward"})
	waitFor("steward room loaded", `document.body && document.body.innerText.includes('Steward') && document.body.innerText.includes('what is running on this host') && document.body.innerText.includes('Room open') && !document.body.innerText.includes('Opening conversation')`)
	stewardText, _ := eval(`document.body.innerText`).(string)
	if strings.Contains(stewardText, "incompatible response") {
		t.Fatalf("steward room showed incompatible response error:\n%s", stewardText)
	}
	shot("steward-room-fresh-1280x900.png")

	// 2. Open the new 0-participant room on the same fresh home.
	call("Page.navigate", map[string]any{"url": srv.URL + "/?room=" + newRoom.ID})
	waitFor("new room loaded", `document.body && document.body.innerText.includes('Fresh Pair Room') && document.body.innerText.includes('Room open') && !document.body.innerText.includes('Opening conversation')`)
	newRoomText, _ := eval(`document.body.innerText`).(string)
	if strings.Contains(newRoomText, "incompatible response") {
		t.Fatalf("new room showed incompatible response error:\n%s", newRoomText)
	}
	shot("new-room-fresh-1280x900.png")
}
