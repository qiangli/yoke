package weave

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/dispatch"
	"github.com/qiangli/yoke/pkg/ladder"
	"github.com/spf13/cobra"
)

// racingBackend lets something else happen while a member starts.
type racingBackend struct {
	*managerBackend
	meanwhile func()
}

func (b racingBackend) Start(ctx context.Context, a dispatch.Agent) (agentpool.Session, error) {
	b.meanwhile()
	return b.managerBackend.Start(ctx, a)
}

func TestHandoffFromConsole(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	scorecardEndFixture(t)
	old := managerReviewRoster
	t.Cleanup(func() { managerReviewRoster = old })
	available := false
	managerReviewRoster = func() ([]ladder.Entrant, error) {
		return []ladder.Entrant{{Agent: "builder", Vendor: "one", Band: 4}, {Agent: "other", Vendor: "one", Band: 4}, {Agent: "Ada", Vendor: "two", Band: 4, Free: available}}, nil
	}
	t.Setenv("BASHY_ASK_DIR", t.TempDir())
	t.Setenv("BASHY_COORD_DIR", t.TempDir())
	// The console has no terminal and holds no lease of the sprint.
	t.Setenv(sprintLeaseTokenEnv, "")
	asCaller(t, bus.ProvenCaller{}, refuseSteer)
	edit := func(change func(*weaveStory)) {
		t.Helper()
		dir, err := sprintStoreDir()
		if err != nil {
			t.Fatal(err)
		}
		if err := withWeaveQueueLock(dir, func(q *weaveQueue) error {
			change(findWeaveStory(q, 1))
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	set := func(reviewer string, roots ...string) {
		t.Helper()
		edit(func(s *weaveStory) { s.Reviewer, s.StoryRoots = reviewer, roots })
	}
	b := &managerBackend{t: t}
	p := &agentpool.Pool{Dir: t.TempDir(), Backend: b, Host: agentpool.Host{Measured: true, CPU: 2, MemoryBytes: 4 << 30, DiskBytes: 4 << 30}, Agents: []dispatch.Agent{
		{Name: "builder", MemberID: "m-1", Nick: "Bea", Tool: "fixture", Band: 4},
		{Name: "other", MemberID: "m-2", Nick: "Oz", Tool: "fixture", Band: 4},
	}}
	if err := os.WriteFile(filepath.Join(p.Dir, "settings.json"), []byte(`{"bindings":["builder"],"vendors":{"fixture":{"max":1}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	open := func(context.Context) (*agentpool.Pool, error) { return p, nil }
	before, err := sprintOwnerSnapshot(1)
	if err != nil || before.Lease == nil {
		t.Fatal(before, err)
	}

	// Each refusal starts nobody and leaves the manager in place.
	for _, tc := range []struct {
		name, owner, member, reviewer string
		root                          string
		want                          error
	}{
		{name: "signed out", member: "builder", reviewer: "Ada", root: root},
		{name: "no reviewer", owner: "sam", member: "builder", root: root, want: ErrSprintNoReviewer},
		{name: "the reviewer", owner: "sam", member: "Ada", reviewer: "Ada", root: root, want: ErrSprintReviewer},
		{name: "no folder", owner: "sam", member: "builder", reviewer: "Ada", want: ErrSprintNoFolder},
		{name: "not enabled", owner: "sam", member: "other", reviewer: "Ada", root: root},
	} {
		var roots []string
		if tc.root != "" {
			roots = []string{tc.root}
		}
		available = tc.name != "no reviewer"
		set(tc.reviewer, roots...)
		err := HandoffFromConsole(t.Context(), open, tc.owner, 1, tc.member)
		if err == nil || tc.want != nil && !errors.Is(err, tc.want) {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if s, err := sprintOwnerSnapshot(1); err != nil || s.Lease == nil || s.Lease.Holder != before.Lease.Holder || b.started != 0 {
			t.Fatalf("%s changed the sprint: %+v %v, %d started", tc.name, s, err, b.started)
		}
	}

	// An unread message is found before anybody is started.
	set("Ada", root)
	var owner string
	edit(func(s *weaveStory) { owner, s.Owner = s.Owner, "asked" })
	if err := bus.AppendPending("asked", bus.Pending{TS: time.Now().Add(time.Minute).UTC().Format(time.RFC3339), To: "conductor:1", Body: "Which bed first?"}); err != nil {
		t.Fatal(err)
	}
	err = HandoffFromConsole(t.Context(), open, "sam", 1, "builder")
	edit(func(s *weaveStory) { s.Owner = owner })
	if err == nil || !strings.Contains(err.Error(), "unanswered message") || b.started != 0 {
		t.Fatalf("unread message: %v, %d started", err, b.started)
	}

	// Another manager takes the sprint while this one starts: that one stays,
	// and the one just started is stopped.
	// A sprint with a remote worker keeps it; that is known beforehand.
	edit(func(s *weaveStory) { s.PoolLease = "circle:far" })
	err = HandoffFromConsole(t.Context(), open, "sam", 1, "builder")
	edit(func(s *weaveStory) { s.PoolLease = "" })
	if err == nil || !strings.Contains(err.Error(), errRemoteWorkerRetained.Error()) || b.started != 0 {
		t.Fatalf("remote worker: %v, %d started", err, b.started)
	}

	p.Backend = racingBackend{b, func() { edit(func(s *weaveStory) { s.PoolLease = "another" }) }}
	err = HandoffFromConsole(t.Context(), open, "sam", 1, "builder")
	if s, serr := sprintOwnerSnapshot(1); !errors.Is(err, ErrSprintManagerChanged) || serr != nil || s.PoolLease != "another" || s.Lease == nil || b.stopped != "manager-1" {
		t.Fatalf("race: %v %v %+v, stopped %q", err, serr, s, b.stopped)
	}
	edit(func(s *weaveStory) { s.PoolLease = "" })
	// Also when it is another conversation of the same member.
	var was string
	p.Backend = racingBackend{b, func() {
		edit(func(s *weaveStory) { was, s.Lease.Instance = s.Lease.Instance, "second" })
	}}
	err = HandoffFromConsole(t.Context(), open, "sam", 1, "builder")
	if s, serr := sprintOwnerSnapshot(1); !errors.Is(err, ErrSprintManagerChanged) || serr != nil || s.Lease == nil || s.Lease.Instance != "second" || b.stopped != "manager-2" {
		t.Fatalf("same name: %v %v, stopped %q", err, serr, b.stopped)
	}
	edit(func(s *weaveStory) { s.Lease.Instance = was })
	p.Backend = racingBackend{b, func() { edit(func(s *weaveStory) { s.Reviewer = "another" }) }}
	err = HandoffFromConsole(t.Context(), open, "sam", 1, "builder")
	if s, serr := sprintOwnerSnapshot(1); !errors.Is(err, ErrSprintManagerChanged) || serr != nil || s.Reviewer != "another" || s.Lease == nil || b.stopped != "manager-3" {
		t.Fatalf("reviewer race: %v %v %+v, stopped %q", err, serr, s, b.stopped)
	}
	oldRoles := bus.HostRoles
	t.Cleanup(func() { bus.HostRoles = oldRoles })
	for i, member := range []string{"builder", "Ada"} {
		set("assistant", root)
		p.Backend = racingBackend{b, func() {
			bus.HostRoles = func() []bus.HostRole { return []bus.HostRole{{Label: "steward", Holder: member}} }
		}}
		err = HandoffFromConsole(t.Context(), open, "sam", 1, "builder")
		if s, serr := sprintOwnerSnapshot(1); !errors.Is(err, ErrSprintManagerChanged) || serr != nil || s.Reviewer != "assistant" || s.Lease == nil || b.stopped != fmt.Sprintf("manager-%d", 4+i) {
			t.Fatalf("new steward %s: %v %v %+v, stopped %q", member, err, serr, s, b.stopped)
		}
		bus.HostRoles = oldRoles
	}
	p.Backend, b.started = b, 0
	set("assistant", root)

	if err := HandoffFromConsole(t.Context(), open, "sam", 1, "builder"); err != nil {
		t.Fatal(err)
	}
	s, err := sprintOwnerSnapshot(1)
	sessions, serr := p.Sessions()
	if err != nil || serr != nil || len(sessions) != 1 || s.Lease != nil || s.Reviewer != "Ada" || s.PoolLease != sessions[0].Lease || !strings.HasPrefix(s.Continuity, "to manager-1: Take sprint 1.") {
		t.Fatalf("%+v %+v %v %v", s, sessions, err, serr)
	}
	if r := sessions[0].Request; r.Member != "m-1" || r.Role != "manager" || r.Sprint != 1 || storyRootIdentity(r.Repo) != storyRootIdentity(root) {
		t.Fatalf("lease request: %+v", r)
	}
	var named bool
	for _, c := range s.Thread {
		named = named || strings.Contains(c.Body, "handoff requested by sam on the Team page")
	}
	if !named {
		t.Fatal("the card does not name who asked")
	}
}

// The command prints what went wrong and returns an exit code. The page still
// has to know a change that stands from one that was refused.
func TestConsoleHandoffError(t *testing.T) {
	for _, tc := range []struct{ err, want error }{
		{fmt.Errorf("%w but steer failed: gone", ErrHandoffRecorded), ErrHandoffRecorded},
		{fmt.Errorf("%w; see bashy sprint show 1", ErrSprintManagerChanged), ErrSprintManagerChanged},
		{errors.New("no capacity"), nil},
	} {
		var out bytes.Buffer
		cmd := &cobra.Command{Use: "sprint", SilenceErrors: true, SilenceUsage: true, RunE: reportingRunE(func(*cobra.Command, []string) error { return tc.err })}
		cmd.SetErr(&out)
		cmd.SetArgs(nil)
		got := consoleHandoffError(cmd.Execute(), out.String())
		if errors.Is(got, ErrHandoffRecorded) != (tc.want == ErrHandoffRecorded) || errors.Is(got, ErrSprintManagerChanged) != (tc.want == ErrSprintManagerChanged) || !strings.Contains(got.Error(), tc.err.Error()) {
			t.Errorf("%v became %v", tc.err, got)
		}
	}
}
