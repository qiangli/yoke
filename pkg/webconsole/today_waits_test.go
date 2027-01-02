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

	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/room"
)

func TestTodayWaitAnswersForbidden(t *testing.T) {
	isolateNeedsStore(t)
	h, s, cookie := newTodayChatTestServer(t)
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
	var previous string
	for _, tc := range []struct{ kind, screen string }{
		{"choice", "Choose a model:\n❯ 1. Alpha\n  2. Beta\n"},
		{"yesno", "Continue? (y/n)"},
		{"free", "Which file?"},
		// A line that only ends in a colon is a heading, not a question.
		{"quiet", "Files changed:"},
		{"permission", "Do you want to run this command?\n❯ 1. Allow once\n  2. Always allow\n  3. No\n"},
		{"signin", "Enter your API key:"},
		{"quiet", "some output"},
	} {
		write(tc.screen)
		now := time.Now()
		s.terminalWaits(now)
		waits := s.terminalWaits(now.Add(3 * time.Minute))
		if len(waits) != 1 || waits[0].WaitKind != tc.kind || len(waits[0].Options) != 0 {
			t.Fatalf("%s: %+v", tc.kind, waits)
		}
		w := waits[0]
		if tc.kind == "signin" && w.Description != "" {
			t.Fatal("sign-in text exposed")
		}
		if tc.kind == "choice" && w.Description != "Choose a model:" {
			t.Fatal("missing question")
		}
		for _, owner := range []bool{true, false} {
			if code, body := post(w.ID, `{"verdict":"allow","option":"2","text":"answer"}`, owner); code != http.StatusForbidden {
				t.Fatalf("%s: %d %s", tc.kind, code, body)
			}
		}
		if previous != "" {
			if code, _ := post(previous, `{"verdict":"deny"}`, true); code != http.StatusForbidden {
				t.Fatalf("stale: %d", code)
			}
		}
		previous = w.ID
	}
	write("❯ ask anything\n? for shortcuts\n")
	now := time.Now()
	s.terminalWaits(now)
	if got := s.terminalWaits(now.Add(3 * time.Minute)); len(got) != 0 {
		t.Fatalf("after prompt: %+v", got)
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

// Claude Code counts down beside its question and then blocks the request by
// itself. The wait shows within seconds and stays one entry, not one a second.
func TestTodayWaitCountdownIsOneUrgentEntry(t *testing.T) {
	isolateNeedsStore(t)
	_, s, _ := newTodayChatTestServer(t)
	dir := t.TempDir()
	screen := filepath.Join(dir, "screen")
	paint := "\x1b[2J\x1b[H Block this request in 1:59\r\x1b[2B Do\x1b[5Gyou\x1b[9Gwant\x1b[14Gto\x1b[17Gproceed?" +
		"\r\x1b[1B ❯ 1. Yes\r\x1b[1B   2. No\r\x1b[2B tab to amend · esc to cancel\x1b[24;1H"
	card := room.Card{ID: "wait-countdown", Mode: "interactive", Tool: "fixture", PID: os.Getpid(),
		CtlSock: filepath.Join(dir, "ctl"), LogPath: screen, Cols: 80, Rows: 24, Caps: []string{room.CapKeyboardControl}}
	if err := room.Join(card); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.Leave(card.ID) })
	start, id := time.Now(), ""
	for sec := 1; sec <= 9; sec++ {
		paint += "\x1b[H\r\x1b[25C5" + string(rune('9'-sec)) + "\x1b[24;1H"
		if err := os.WriteFile(screen, []byte(paint), 0o600); err != nil {
			t.Fatal(err)
		}
		waits := s.terminalWaits(start.Add(time.Duration(sec) * time.Second))
		if sec <= 3 {
			continue
		}
		if len(waits) != 1 || waits[0].WaitKind != "permission" || waits[0].Urgency != "high" {
			t.Fatalf("second %d: %+v", sec, waits)
		}
		if id != "" && waits[0].ID != id {
			t.Fatalf("second %d: the same question became a new entry", sec)
		}
		id = waits[0].ID
	}
}

// A question the CLI handed over is answered in its own request, so the same
// question on the screen is not listed a second time. Another open request of
// that session hides nothing.
func TestTodayWaitHandedOverQuestionShowsOnce(t *testing.T) {
	isolateNeedsStore(t)
	h, _, cookie := newTodayChatTestServer(t)
	dir := t.TempDir()
	screen := filepath.Join(dir, "screen")
	if err := os.WriteFile(screen, []byte("Do you want to proceed?\n❯ 1. Yes\n  2. No\nEsc to cancel\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	card := room.Card{ID: "wait-handed", Mode: "interactive", Tool: "claude", PID: os.Getpid(),
		CtlSock: filepath.Join(dir, "ctl"), LogPath: screen, Cols: 80, Rows: 24, Caps: []string{room.CapKeyboardControl}}
	if err := room.Join(card); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.Leave(card.ID) })
	t.Setenv("BASHY_AGENT", card.ID)
	srv := httptest.NewServer(h)
	defer srv.Close()
	count := func() string {
		req, _ := http.NewRequest("GET", srv.URL+"/api/sprint/needs", nil)
		req.AddCookie(cookie)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return string(b)
	}
	old := waitStillFor
	waitStillFor = 0
	t.Cleanup(func() { waitStillFor = old })
	raise := func(key string, labels ...string) {
		if _, err := ask.RaiseNeed(ask.NeedSpec{Kind: "approval", Title: "Question " + key, Key: key, Risk: []string{"access"}, Labels: labels}); err != nil {
			t.Fatal(err)
		}
	}
	if got := count(); !strings.Contains(got, `"count":1`) {
		t.Fatalf("on the screen only: %s", got)
	}
	raise("other")
	if got := count(); !strings.Contains(got, `"count":2`) {
		t.Fatalf("with an unrelated request: %s", got)
	}
	raise("handed", "terminal-question")
	if got := count(); !strings.Contains(got, `"count":2`) || strings.Contains(got, `"id":"wait-`) {
		t.Fatalf("handed over: %s, want the two requests and no screen entry", got)
	}
}

func TestTodaySignInWaitClearsAfterSuccess(t *testing.T) {
	isolateNeedsStore(t)
	_, s, _ := newTodayChatTestServer(t)
	dir := t.TempDir()
	screen := filepath.Join(dir, "screen")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(screen, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("Login\nPaste code here if prompted\n>\nesc to cancel")
	card := room.Card{ID: "signin-fixture", Mode: "interactive", Tool: "fixture", PID: os.Getpid(), CtlSock: filepath.Join(dir, "ctl"), LogPath: screen, Cols: 80, Rows: 24, Caps: []string{room.CapKeyboardControl}}
	if err := room.Join(card); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.Leave(card.ID) })
	now := time.Now()
	s.terminalWaits(now)
	if got := s.terminalWaits(now.Add(waitStillFor)); len(got) != 1 || got[0].WaitKind != "signin" || got[0].NeedContext.Description != "" {
		t.Fatalf("missing/redaction: %+v", got)
	}
	for i, body := range []string{
		"✔ Login successful. Press Enter to continue",
		"❯ /login\n⎿ Login successful\n❯\n? for shortcuts",
		"Has the computer shown any\npassword or login keychain window since restarting? If you answer no\n❯\nesc to interrupt",
		"The token was rotated.\n❯\n? for shortcuts",
	} {
		write(body)
		at := now.Add(time.Duration(i+1) * 10 * time.Second)
		if got := s.terminalWaits(at); len(got) != 0 {
			t.Fatalf("old sign-in survived screen change %d: %+v", i, got)
		}
		if got := s.terminalWaits(at.Add(waitStillFor)); len(got) != 0 {
			t.Fatalf("sign-in returned %d: %+v", i, got)
		}
		if i > 0 {
			if got := s.terminalWaits(at.Add(waitQuietFor + time.Minute)); len(got) != 0 {
				t.Fatalf("quiet/wait surfaced on composer screen %d: %+v", i, got)
			}
		}
	}
}

func TestTodaySensitivePromptNeverLeaksDescription(t *testing.T) {
	isolateNeedsStore(t)
	_, s, _ := newTodayChatTestServer(t)
	dir := t.TempDir()
	screen := filepath.Join(dir, "screen")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(screen, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	card := room.Card{ID: "signin-redact", Mode: "interactive", Tool: "fixture", PID: os.Getpid(), CtlSock: filepath.Join(dir, "ctl"), LogPath: screen, Cols: 80, Rows: 24, Caps: []string{room.CapKeyboardControl}}
	if err := room.Join(card); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.Leave(card.ID) })
	now := time.Now()
	for i, body := range []string{
		"Enter your OpenAI API key? SYNTH-WEB-1",
		"Save password SYNTH-WEB-2? (y/n)",
		"Choose your API key SYNTH-WEB-3:\n❯ 1. Alpha\n  2. Beta",
		"Enter your password:\n>\nshift+tab to show",
		"Password:\n> try SYNTH-WEB-DEFAULT\n? for shortcuts",
		"PIN:\n>\nshift+tab to go back · esc to go back",
	} {
		write(body)
		at := now.Add(time.Duration(i) * time.Minute)
		s.terminalWaits(at)
		got := s.terminalWaits(at.Add(waitStillFor))
		if len(got) != 1 || got[0].WaitKind != "signin" || got[0].NeedContext.Description != "" {
			t.Fatalf("case %d: got %+v, want redacted signin", i, got)
		}
		raw, _ := json.Marshal(got)
		if strings.Contains(string(raw), "SYNTH-WEB-") {
			t.Fatalf("case %d leaked marker in %s", i, raw)
		}
	}
	write("Did the script ask for a password SYNTH-WEB-4?\n❯\n? for shortcuts")
	at := now.Add(5 * time.Minute)
	s.terminalWaits(at)
	if got := s.terminalWaits(at.Add(waitStillFor)); len(got) != 0 {
		t.Fatalf("suppressed prose above empty composer raised wait: %+v", got)
	}
}
