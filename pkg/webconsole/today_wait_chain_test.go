// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build !windows

package webconsole

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
)

// heldByRunningStarter never loops on a cycle and takes the starter's
// starter once the immediate one is gone.
func TestHeldByRunningStarterWalksAndStops(t *testing.T) {
	byName := map[string]team.Member{
		"A": {Name: "A", State: "live"},
		"B": {Name: "B", State: "idle", Starter: "A"},
		"C": {Name: "C", State: "idle", Starter: "B"},
		"D": {Name: "D", State: "idle", Starter: "E"},
		"E": {Name: "E", State: "idle", Starter: "D"},
		"G": {Name: "G", State: "idle"},
	}
	cases := []struct {
		name    string
		starter string
		want    bool
	}{
		{"immediate starter running", "A", true},
		{"two levels: starter gone, its starter runs", "B", true},
		{"cycle: nobody above ever runs", "D", false},
		{"unknown starter name", "ghost", false},
		{"no starter at all", "", false},
		{"starter known, idle, nothing above it", "G", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := heldByRunningStarter(c.starter, byName); got != c.want {
				t.Fatalf("heldByRunningStarter(%q) = %v, want %v", c.starter, got, c.want)
			}
		})
	}
}

func TestStartersByNamePrefersWorkingRow(t *testing.T) {
	members := []team.Member{
		{Name: "A", State: "idle", Starter: "old"},
		{Name: "A", State: "live", Starter: "new"},
	}
	byName := startersByName(members)
	m, ok := byName["A"]
	if !ok || !m.Working() || m.Starter != "new" {
		t.Fatalf("%+v", m)
	}
}

// A session a running team member started holds up the line: the owner is
// not asked, it is not counted and there is no desktop notice, until the
// chain breaks and nobody above still runs.
func TestTodayWaitHeldByRunningStarter(t *testing.T) {
	isolateNeedsStore(t)
	h, s, cookie := newTodayChatTestServer(t)
	old := waitStillFor
	waitStillFor = 0
	t.Cleanup(func() { waitStillFor = old })

	cat := fleet.New()
	if err := cat.SaveAgent(fleet.Agent{Name: "chain-rilke", Nick: "Rilke", Tool: "claude", Model: "m1"}); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveAgent(fleet.Agent{Name: "chain-quill", Nick: "Quill", Tool: "claude", Model: "m1"}); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	childScreen := filepath.Join(dir, "child-screen")
	if err := os.WriteFile(childScreen, []byte("Continue? (y/n)"), 0o600); err != nil {
		t.Fatal(err)
	}
	child := room.Card{
		ID: "wait-chain-child", Mode: "interactive", Tool: "fixture", PID: os.Getpid(),
		CtlSock: filepath.Join(dir, "child-ctl"), LogPath: childScreen, Cols: 80, Rows: 24,
		Caps: []string{room.CapKeyboardControl}, Member: "chain-quill", LaunchedBy: "chain-rilke",
	}
	if err := room.Join(child); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.Leave(child.ID) })

	starterScreen := filepath.Join(dir, "starter-screen")
	if err := os.WriteFile(starterScreen, []byte("working"), 0o600); err != nil {
		t.Fatal(err)
	}
	starter := room.Card{
		ID: "wait-chain-starter", Mode: "interactive", Tool: "fixture", PID: os.Getpid(),
		CtlSock: filepath.Join(dir, "starter-ctl"), LogPath: starterScreen, Cols: 80, Rows: 24,
		Caps: []string{room.CapKeyboardControl}, Member: "chain-rilke",
	}

	srv := httptest.NewServer(h)
	defer srv.Close()
	count := func() string {
		t.Helper()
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

	// No starter session exists at all: shown, exactly as today.
	if got := count(); !strings.Contains(got, `"count":1`) {
		t.Fatalf("no starter: %s", got)
	}
	if qs := s.openQuestions(time.Now()); len(qs) != 1 {
		t.Fatalf("no starter: %d desktop questions, want 1", len(qs))
	}

	// The starter is running: held up the line. Not on the board, not
	// counted, no desktop notice.
	if err := room.Join(starter); err != nil {
		t.Fatal(err)
	}
	if got := count(); !strings.Contains(got, `"count":0`) || strings.Contains(got, `"id":"wait-chain-child`) {
		t.Fatalf("running starter: %s", got)
	}
	if qs := s.openQuestions(time.Now()); len(qs) != 0 {
		t.Fatalf("running starter: %d desktop questions, want none", len(qs))
	}

	// The starter ends: nobody above runs, so the owner gets it as today.
	room.Leave(starter.ID)
	if got := count(); !strings.Contains(got, `"count":1`) {
		t.Fatalf("starter ended: %s", got)
	}
	if qs := s.openQuestions(time.Now()); len(qs) != 1 {
		t.Fatalf("starter ended: %d desktop questions, want 1", len(qs))
	}
}

// A permission question is for the person alone: a running starter cannot
// grant it, so the chain of command never holds one back.
func TestTodayWaitPermissionStaysWithPersonEvenWhenHeld(t *testing.T) {
	for kind, screen := range map[string]string{
		"permission": "Do you want to run this command?\n❯ 1. Allow once\n  2. Always allow\n  3. No\n",
		"sign-in":    "Enter your API key: ",
	} {
		t.Run(kind, func(t *testing.T) { waitStaysWithPerson(t, screen, true) })
		t.Run(kind+" in a terminal the page cannot control", func(t *testing.T) { waitStaysWithPerson(t, screen, false) })
	}
}

func waitStaysWithPerson(t *testing.T, screen string, control bool) {
	t.Helper()
	isolateNeedsStore(t)
	h, s, cookie := newTodayChatTestServer(t)
	old := waitStillFor
	waitStillFor = 0
	t.Cleanup(func() { waitStillFor = old })

	cat := fleet.New()
	if err := cat.SaveAgent(fleet.Agent{Name: "chain-rilke-2", Nick: "Rilke", Tool: "claude", Model: "m1"}); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveAgent(fleet.Agent{Name: "chain-quill-2", Nick: "Quill", Tool: "claude", Model: "m1"}); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	childScreen := filepath.Join(dir, "child-screen")
	if err := os.WriteFile(childScreen, []byte(screen), 0o600); err != nil {
		t.Fatal(err)
	}
	child := room.Card{
		ID: "wait-chain-child-2", Mode: "interactive", Tool: "claude", PID: os.Getpid(),
		CtlSock: filepath.Join(dir, "child-ctl"), LogPath: childScreen, Cols: 80, Rows: 24,
		Caps: []string{room.CapKeyboardControl}, Member: "chain-quill-2", LaunchedBy: "chain-rilke-2",
	}
	if !control {
		child.CtlSock, child.Caps = "", nil
		child.Joined = time.Now().Add(-time.Minute).Format(time.RFC3339)
		old := time.Now().Add(-time.Minute)
		if err := os.Chtimes(childScreen, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := room.Join(child); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.Leave(child.ID) })

	starterScreen := filepath.Join(dir, "starter-screen")
	if err := os.WriteFile(starterScreen, []byte("working"), 0o600); err != nil {
		t.Fatal(err)
	}
	starter := room.Card{
		ID: "wait-chain-starter-2", Mode: "interactive", Tool: "fixture", PID: os.Getpid(),
		CtlSock: filepath.Join(dir, "starter-ctl"), LogPath: starterScreen, Cols: 80, Rows: 24,
		Caps: []string{room.CapKeyboardControl}, Member: "chain-rilke-2",
	}
	if err := room.Join(starter); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.Leave(starter.ID) })

	srv := httptest.NewServer(h)
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL+"/api/sprint/needs", nil)
	req.AddCookie(cookie)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(b), `"count":1`) {
		t.Fatalf("a question only the person can answer, held by a running starter must still reach the person: %s", b)
	}
	if qs := s.openQuestions(time.Now()); control && len(qs) != 1 {
		t.Fatalf("question missing from the desktop notice: %d", len(qs))
	}
}

// Above a starter that has gone or a session the person started comes the
// running steward, else the running personal assistant. Sprint members always
// have their sprint manager as boss (even when nobody above runs).
func TestWaitGoesUpToTheAssistant(t *testing.T) {
	oldAsst, oldStew := currentAssistant, currentSteward
	currentAssistant = func() (string, string) { return "assistant", "" }
	currentSteward = func() string { return "" }
	t.Cleanup(func() { currentAssistant, currentSteward = oldAsst, oldStew })
	running := team.Member{Name: "assistant", State: "live"}
	resting := team.Member{Name: "assistant", State: "idle"}
	manager := team.Member{Name: "manager", State: "idle"}
	for _, tc := range []struct {
		what      string
		m         team.Member
		assistant team.Member
		want      bool
	}{
		{"its manager has gone", team.Member{Name: "builder", Starter: "manager"}, running, true},
		{"on a sprint, starter not recorded", team.Member{Name: "builder", Sprint: 7}, running, true},
		{"on a sprint, nobody above runs", team.Member{Name: "builder", Starter: "manager", Sprint: 7}, resting, true},
		{"unsprinted, nobody above runs", team.Member{Name: "builder", Starter: "manager"}, resting, false},
		{"the person started it with running assistant", team.Member{Name: "helper", Starter: "the-person"}, running, true},
		{"the person started it with nobody above running", team.Member{Name: "helper", Starter: "the-person"}, resting, false},
		// Whoever is on a sprint reports to its manager.
		{"the person started it on a sprint", team.Member{Name: "helper", Starter: "the-person", Sprint: 7}, running, true},
		{"nothing is known about it with running assistant", team.Member{Name: "helper"}, running, true},
		{"nothing is known about it with nobody above running", team.Member{Name: "helper"}, resting, false},
		{"the assistant itself", team.Member{Name: "assistant", State: "live", Sprint: 7}, running, false},
	} {
		if got := heldAbove(tc.m, startersByName([]team.Member{tc.assistant, manager, tc.m})); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.what, got, tc.want)
		}
	}
}
