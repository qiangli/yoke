package weave

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/room"
)

func asCaller(t *testing.T, c bus.ProvenCaller, may func(room.Card) error) {
	t.Helper()
	oldCaller, oldMay := proveSprintCaller, maySteer
	t.Cleanup(func() { proveSprintCaller, maySteer = oldCaller, oldMay })
	proveSprintCaller, maySteer = func() (bus.ProvenCaller, error) { return c, nil }, may
}

func refuseSteer(room.Card) error { return errors.New("no right") }

// A handoff names a session; it gives no right to type into it.
func TestHandoffDoesNotSteer(t *testing.T) {
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	t.Setenv("BASHY_MB_DIR", t.TempDir())
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("WEAVE_CONDUCTOR", "planner")
	seedLiveAgent(t, "planner")
	for _, args := range [][]string{{"add", "loop"}, {"start", "1", "--owner", "planner", "--for", "1h"}} {
		if out, code := runSprint(t, args...); code != 0 {
			t.Fatal(out)
		}
	}
	sock := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(sock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := room.Join(room.Card{ID: "victim", Tool: "claude", Mode: "interactive", PID: os.Getpid(), CtlSock: sock}); err != nil {
		t.Fatal(err)
	}
	if err := bus.InitializeReaderAtHead("victim"); err != nil {
		t.Fatal(err)
	}
	asCaller(t, bus.ProvenCaller{Session: "stranger", Start: "t1"}, refuseSteer)
	t.Setenv(sprintLeaseTokenEnv, "")
	brief := strings.Repeat("do this now ", 200) // longer than one mail
	if out, code := runSprint(t, "handoff", "1", "--to", "victim", "-m", brief); code != 0 {
		t.Fatal(out)
	}
	typed, _ := os.ReadFile(sock)
	if strings.Contains(string(typed), "do this now") {
		t.Fatalf("typed into the session: %q", typed)
	}
	posts, err := bus.Posts()
	if err != nil {
		t.Fatal(err)
	}
	mailed := false
	for _, p := range posts {
		mailed = mailed || p.To == "victim" && p.From == "stranger" && strings.Contains(p.Body, "bashy sprint show 1")
	}
	if !mailed {
		t.Fatalf("no mail from the caller: %+v", posts)
	}
	s, err := sprintOwnerSnapshot(1)
	if err != nil {
		t.Fatal(err)
	}
	named := false
	for _, c := range s.Thread {
		named = named || strings.Contains(c.Body, "handoff requested by stranger")
	}
	if !named {
		t.Fatal("the card does not name who asked")
	}
}

// Only the sprint's manager, a supervisor, a host seat or the person leases
// the next manager.
func TestHandoffLeaseRights(t *testing.T) {
	p := &agentpool.Pool{Dir: t.TempDir()}
	oldRank := agentpool.SeatRank
	t.Cleanup(func() { agentpool.SeatRank = oldRank })
	agentpool.SeatRank = func(names []string) string {
		return map[string]string{"steward-1": "host", "manager-of-9": "manager"}[names[0]]
	}
	held := &weaveStory{ID: 1, Lease: &weaveStoryLease{Holder: "Ada"}}
	for _, tc := range []struct {
		caller bus.ProvenCaller
		ok     bool
	}{
		{bus.ProvenCaller{Person: true}, true},
		{bus.ProvenCaller{Session: "s1", Names: []string{"ada"}}, true},
		{bus.ProvenCaller{Session: "steward-1"}, true},
		{bus.ProvenCaller{Session: "manager-of-9"}, false},
		{bus.ProvenCaller{Session: "worker"}, false},
		{bus.ProvenCaller{Tool: "claude"}, false},
	} {
		err := error(nil)
		if !sprintCallerHolds(held, tc.caller) {
			err = p.MayAppoint(tc.caller, nil)
		}
		if (err == nil) != tc.ok {
			t.Errorf("%+v: %v", tc.caller, err)
		}
	}
	if err := p.MayAppoint(bus.ProvenCaller{Person: true}, errors.New("unproven")); err == nil {
		t.Error("an unproven caller appointed a manager")
	}
	asCaller(t, bus.ProvenCaller{Session: "worker"}, refuseSteer)
	b := &managerBackend{t: t}
	p.Backend = b
	mustStoryRoot(t)
	scorecardEndFixture(t)
	cmd := NewSprintCmd(WithSprintPool(func(context.Context) (*agentpool.Pool, error) { return p, nil }))
	var out strings.Builder
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	t.Setenv(sprintLeaseTokenEnv, "")
	cmd.SetArgs([]string{"handoff", "1", "--to", "band:L4", "--reviewer", "Ada", "-m", "fixture"})
	if err := cmd.Execute(); err == nil || !strings.Contains(out.String()+err.Error(), "only the sprint's manager") || b.started != 0 {
		t.Fatalf("a worker leased a manager: %v %s, %d started", err, out.String(), b.started)
	}
}

// A line for a stopped run is typed when it resumes, so it is checked too.
func TestSayToStoppedRunIsChecked(t *testing.T) {
	var asked room.Card
	asCaller(t, bus.ProvenCaller{}, func(c room.Card) error { asked = c; return errors.New("no right") })
	it := &weaveItem{ID: 3, State: "paused", Instance: "i", LaunchedBy: "boss", LaunchStart: "t1"}
	if err := weaveMaySteer(it); err == nil || asked.LaunchedBy != "boss" || asked.LaunchStart != "t1" || asked.ID != "weave-3" {
		t.Fatalf("%v, asked about %+v", err, asked)
	}
}
