//go:build !windows

package webconsole

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// Off must hold even when the setting cannot be stored: a full disk may not
// leave a phone typing after the owner said off.
func TestPhoneTerminalOffUnsaved(t *testing.T) {
	pt := newPTYSuite(t)
	f := phoneTest(t)
	_, cookie := terminalPhone(t, f)
	base := fmt.Sprintf("http://127.0.0.1:%d", f.p.port)
	phone := *pt
	phone.url = "ws" + strings.TrimPrefix(base, "http") + "/api/today/terminal?key=" + pt.key
	phone.headers = http.Header{"Cookie": {cookie.String()}, "Origin": {base}}
	ws := phone.dial()
	phone.control(ws, "take", "held")

	// A directory in the setting's place makes the final rename fail for
	// every user, root included.
	blocked := f.p.path + ".terminal"
	if err := os.MkdirAll(blocked+"/x", 0700); err != nil {
		t.Fatal(err)
	}
	reply := f.post("/api/phone", `{"terminal":false}`, 200)
	if !strings.Contains(reply, `"terminal":false`) || !strings.Contains(reply, "off now, but the setting could not be saved") {
		t.Fatalf("unsaved off reported as %s", reply)
	}
	phone.expect(ws, "closed")
	viewerWait(t, "keyboard retained", func() bool { _, held := f.s.viewers.phones.Load(pt.key); return !held })
	phone.reject(phone.url, phone.headers)
	if state := f.status(); !strings.Contains(state, "could not be saved") {
		t.Fatalf("warning lost on the next read: %s", state)
	}

	// On is only on once it is stored.
	if reply := f.post("/api/phone", `{"terminal":true}`, 409); !strings.Contains(reply, "was not turned on") || !strings.Contains(reply, `"terminal":false`) {
		t.Fatalf("unsaved on reported as %s", reply)
	}
	phone.reject(phone.url, phone.headers)

	if err := os.RemoveAll(blocked); err != nil {
		t.Fatal(err)
	}
	if reply := f.post("/api/phone", `{"terminal":false}`, 200); strings.Contains(reply, "terminal_error") {
		t.Fatalf("saved off still warns: %s", reply)
	}
}

// The same for one phone: off holds even when the pairing list cannot be
// stored, and the other phone keeps its viewer.
func TestPhoneTerminalOffUnsavedForOnePhone(t *testing.T) {
	pt := newPTYSuite(t)
	f := phoneTest(t)
	base := func() string { return fmt.Sprintf("http://127.0.0.1:%d", f.p.port) }
	view := func(cookie *http.Cookie) ptySuite {
		phone := *pt
		phone.url = "ws" + strings.TrimPrefix(base(), "http") + "/api/today/terminal?key=" + pt.key
		phone.headers = http.Header{"Cookie": {cookie.String()}, "Origin": {base()}}
		return phone
	}
	d, cookie := terminalPhone(t, f)
	_, otherCookie := terminalPhone(t, f)
	phone, other := view(cookie), view(otherCookie)
	ws, otherWS := phone.dial(), other.dial()
	phone.control(ws, "take", "held")

	blocked := f.s.pairing.path + ".tmp"
	if err := os.MkdirAll(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	off := fmt.Sprintf(`{"device":%q,"terminal":false}`, d.ID)
	if reply := f.post("/api/phone", off, 409); !strings.Contains(reply, "off for this phone now, but the change could not be saved") {
		t.Fatalf("unsaved off reported as %s", reply)
	}
	phone.expect(ws, "closed")
	viewerWait(t, "keyboard retained", func() bool { _, held := f.s.viewers.phones.Load(pt.key); return !held })
	phone.reject(phone.url, phone.headers)
	other.control(otherWS, "take", "held")

	// Still off after an "on" that could not be stored, and on once it is.
	on := fmt.Sprintf(`{"device":%q,"terminal":true}`, d.ID)
	f.post("/api/phone", on, 409)
	phone.reject(phone.url, phone.headers)
	if err := os.RemoveAll(blocked); err != nil {
		t.Fatal(err)
	}
	f.post("/api/phone", on, 200)
	phone.dial()
}

func TestPairJSONNotice(t *testing.T) {
	port := pairTestPort(t)
	t.Setenv("BASHY_HOME", t.TempDir())
	notice := func(allow string) string {
		var out bytes.Buffer
		if err := runPair(context.Background(), &out, pairOptions{TTL: time.Hour, Window: time.Minute, Allow: []string{allow}, Host: "127.0.0.1", Port: port, JSON: true, NoWait: true}); err != nil {
			t.Fatal(err)
		}
		var got struct{ Notice string }
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got.Notice
	}
	if got := notice("team"); !strings.Contains(got, "add, start and stop your agents") {
		t.Errorf("notice for Team: %q", got)
	}
	if got := notice("sprint"); got != "" {
		t.Errorf("notice for a narrow pass: %q", got)
	}
	if got := pairNotice([]string{"team", "today", scopePhoneTerminal}); !strings.Contains(got, "answers to permission questions") || !strings.Contains(got, "stop your agents") {
		t.Errorf("notice for Today and Team: %q", got)
	}
}
