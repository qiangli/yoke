// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build !windows

package webconsole

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/room"
)

// A-192 (plus the surfacing half of A-190/A-194 at the server): a still
// prompt becomes one Needs you entry, an answer types exactly its keys
// only while the screen still shows that prompt, and a changed screen,
// a sign-in prompt and a signed-out caller each type nothing.
func TestTodayWaitAnswerRechecksScreen(t *testing.T) {
	isolateNeedsStore(t)
	h, s, cookie := newTodayChatTestServer(t)
	oldStill, oldQuiet := waitStillFor, waitQuietFor
	waitStillFor, waitQuietFor = 50*time.Millisecond, 300*time.Millisecond
	t.Cleanup(func() { waitStillFor, waitQuietFor = oldStill, oldQuiet })

	dir := t.TempDir()
	screen := filepath.Join(dir, "screen")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(screen, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("Choose a model:\n❯ 1. Alpha\n  2. Beta\n")
	card := room.Card{ID: "wait-fixture", Mode: "interactive", Tool: "fixture", PID: os.Getpid(),
		CtlSock: filepath.Join(dir, "ctl"), LogPath: screen, Cols: 80, Rows: 24, Caps: []string{room.CapKeyboardControl}}
	if err := room.Join(card); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.Leave(card.ID) })

	var typed [][]byte
	oldType := waitTypeKeys
	waitTypeKeys = func(_ room.Card, keys []byte) error {
		typed = append(typed, append([]byte(nil), keys...))
		return nil
	}
	t.Cleanup(func() { waitTypeKeys = oldType })

	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	post := func(id, body string, withCookie bool) (int, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/sprint/needs/"+id, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", srv.URL)
		if withCookie {
			req.AddCookie(cookie)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	waitsNow := func() []needView {
		t.Helper()
		// Prime stillness, then read again past the still bound.
		_ = s.terminalWaits(time.Now())
		time.Sleep(70 * time.Millisecond)
		return s.terminalWaits(time.Now())
	}

	waits := waitsNow()
	if len(waits) != 1 || waits[0].WaitKind != "choice" || !strings.Contains(waits[0].Title, "waits for your answer") ||
		waits[0].Description != "Choose a model:" || len(waits[0].Options) != 2 {
		t.Fatalf("waits = %+v, want one choice wait with its question and choices", waits)
	}
	id := waits[0].ID

	// No sign-in, no answer and nothing typed.
	if code, body := post(id, `{"verdict":"allow","option":"2"}`, false); code != http.StatusForbidden || len(typed) != 0 {
		t.Fatalf("signed-out answer = %d %s typed=%q, want 403 and no keys", code, body, typed)
	}
	// The shown answer types exactly its key.
	if code, body := post(id, `{"verdict":"allow","option":"2"}`, true); code != http.StatusOK || len(typed) != 1 || string(typed[0]) != "2\r" {
		t.Fatalf("answer = %d %s typed=%q, want 200 and \"2\\r\"", code, body, typed)
	}
	// The screen moved on: the same entry now answers nothing.
	write("❯ ask anything\n? for shortcuts\n")
	if code, body := post(id, `{"verdict":"allow","option":"2"}`, true); code != http.StatusConflict || !strings.Contains(body, "prompt changed") || len(typed) != 1 {
		t.Fatalf("changed-screen answer = %d %s typed=%q, want 409, told, no new keys", code, body, typed)
	}
	if got := waitsNow(); len(got) != 0 {
		t.Fatalf("waits after the prompt left = %+v, want none (no quiet at a composer either)", got)
	}
	// A different prompt at the same terminal is a different entry.
	write("Choose a model:\n❯ 1. Alpha\n  2. Gamma\n")
	waits = waitsNow()
	if len(waits) != 1 || waits[0].ID == id {
		t.Fatalf("waits for the new prompt = %+v, want one new entry", waits)
	}
	if code, _ := post(id, `{"verdict":"allow","option":"2"}`, true); code != http.StatusConflict || len(typed) != 1 {
		t.Fatalf("stale entry answer = %d typed=%q, want 409 and no keys", code, typed)
	}
	// A sign-in screen surfaces without its text and refuses keys here.
	write("Enter your API key:")
	waits = waitsNow()
	if len(waits) != 1 || waits[0].WaitKind != "signin" || waits[0].Description != "" || len(waits[0].Options) != 0 {
		t.Fatalf("sign-in wait = %+v, want a bare sign-in with no text or choices", waits)
	}
	if code, body := post(waits[0].ID, `{"verdict":"allow","option":"1"}`, true); code != http.StatusForbidden || !strings.Contains(body, "sign-in") || len(typed) != 1 {
		t.Fatalf("sign-in answer = %d %s typed=%q, want 403 and no keys", code, body, typed)
	}
	// The light Needs read counts the wait, so the chat alert can announce it.
	res, err := http.Get(srv.URL + "/api/sprint/needs")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var light map[string]any
	if err := json.NewDecoder(res.Body).Decode(&light); err != nil {
		t.Fatal(err)
	}
	if light["count"] != float64(1) {
		t.Fatalf("light needs = %v, want the one waiting prompt counted", light)
	}
}

func TestTodayWaitClaudeBoard(t *testing.T) {
	isolateNeedsStore(t)
	h, s, cookie := newTodayChatTestServer(t)
	dir := t.TempDir()
	screen := filepath.Join(dir, "screen")
	if err := os.WriteFile(screen, []byte("Bash command\n rm -rf \"$VARIABLE\"\nDo you want to proceed?\n❯ 1. Yes\n  2. No\nEsc to cancel · Tab to amend\n"), 0600); err != nil {
		t.Fatal(err)
	}
	card := room.Card{ID: "wait-claude", Mode: "interactive", Tool: "claude", PID: os.Getpid(), CtlSock: filepath.Join(dir, "ctl"), LogPath: screen, Cols: 80, Rows: 24, Caps: []string{room.CapKeyboardControl}}
	if err := room.Join(card); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.Leave(card.ID) })
	srv := httptest.NewServer(h)
	defer srv.Close()
	read := func(path string, owner bool) string {
		req, err := http.NewRequest("GET", srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if owner {
			req.AddCookie(cookie)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != 200 {
			t.Fatalf("%d %v", res.StatusCode, err)
		}
		return string(b)
	}
	s.boards.mu.Lock()
	s.boards.board, s.boards.at = fakeBoard(t), time.Now()
	s.boards.mu.Unlock()
	s.terminalWaits(time.Now().Add(-waitStillFor))
	initial := s.terminalWaits(time.Now())
	if len(initial) != 1 {
		t.Fatalf("got %d permission waits", len(initial))
	}
	for _, path := range []string{"/api/sprint/needs", "/api/sprint"} {
		b := read(path, true)
		if !strings.Contains(b, initial[0].ID) {
			t.Errorf("permission ID changed on %s", path)
		}
		if !strings.Contains(b, "waits for your answer") || strings.Contains(b, "VARIABLE") {
			t.Fatalf("%s: missing wait or command exposed", path)
		}
		if path == "/api/sprint" && (strings.Count(b, "Do you want to proceed?") != 1 || !strings.Contains(b, `"wait_kind":"permission"`)) {
			t.Fatal("want one terminal-only question")
		}
		if strings.Contains(read(path, false), "waits for your answer") {
			t.Fatal("permission visible without terminal rights")
		}
	}

	// The same menu shown again after a different screen is a new arrival.
	now := time.Now()
	s.waits.observe(initial[0].SessionKey, "composer", now)
	if got := s.terminalWaits(now); len(got) != 0 {
		t.Fatal("new screen has not stood still")
	}
	if next := s.terminalWaits(now.Add(waitStillFor)); len(next) != 1 || next[0].ID == initial[0].ID {
		t.Fatal("repeated permission needs a new ID")
	}
}
