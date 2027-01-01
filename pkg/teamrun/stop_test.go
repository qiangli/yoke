package teamrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// computer is a stand-in with its own clock: no test waits.
type computer struct {
	mu     sync.Mutex
	now    time.Time
	gone   map[string]string
	order  []string
	asked  []string
	onTick func(elapsed time.Duration)
	stuck  map[string]bool // does not leave when told
	began  time.Time
	onExit func(Agent)
	onKill func(Agent)
	late   []Agent // starting when the door closed
}

func newComputer(t *testing.T) *computer {
	t.Setenv("BASHY_HOME", t.TempDir())
	at := time.Date(2027, 1, 2, 3, 0, 0, 0, time.UTC)
	return &computer{now: at, began: at, gone: map[string]string{}, stuck: map[string]bool{}}
}
func (c *computer) Ask(a Agent, _ string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked = append(c.asked, a.ID)
	return nil
}
func (c *computer) Alive(a Agent) bool { return c.gone[a.ID] == "" }
func (c *computer) Exit(a Agent) (string, error) {
	if c.onExit != nil {
		c.onExit(a)
	}
	if c.stuck[a.ID] {
		return "", errors.New("did not exit")
	}
	c.gone[a.ID], c.order = "exit", append(c.order, a.ID)
	return "conv-from-exit-" + a.ID, nil
}
func (c *computer) Kill(a Agent) error {
	if c.onKill != nil {
		c.onKill(a)
	}
	c.gone[a.ID], c.order = "kill", append(c.order, a.ID)
	return nil
}
func (c *computer) run(t *testing.T, o Options, agents ...Agent) (State, error) {
	t.Helper()
	o.Clock = func() time.Time { return c.now }
	o.Sleep = func(d time.Duration) {
		c.now = c.now.Add(d)
		if c.onTick != nil {
			c.onTick(c.now.Sub(c.began))
		}
		if c.now.Sub(c.began) > 2*time.Hour {
			t.Fatal("the stop never ends")
		}
	}
	listed := 0
	return Stop(context.Background(), c, func() ([]Agent, error) {
		if err := MayStart(); err != ErrDown {
			t.Errorf("the door is open while the agents are listed: %v", err)
		}
		if listed++; listed > 1 {
			return append(slices.Clone(agents), c.late...), nil
		}
		return agents, nil
	}, o)
}
func (c *computer) answer(t *testing.T, id, note string, more time.Duration) {
	t.Helper()
	if _, err := Answer([]string{id}, note, "conv-"+id, more, c.now); err != nil {
		t.Error(err)
	}
}
func find(st State, id string) Agent {
	return st.Agents[slices.IndexFunc(st.Agents, func(a Agent) bool { return a.ID == id })]
}

func TestStopOrder(t *testing.T) {
	c := newComputer(t)
	c.onTick = func(d time.Duration) {
		switch d {
		case 2 * time.Second: // the highest ranks answer first and still leave last
			c.answer(t, "assistant", "n", 0)
			c.answer(t, "manager", "n", 0)
		case 20 * time.Second:
			c.answer(t, "worker", "n", 0)
		}
	}
	st, err := c.run(t, Options{By: "owner", Kept: "caller"},
		Agent{ID: "assistant", Rank: Assistant}, Agent{ID: "steward", Rank: Steward},
		Agent{ID: "manager", Rank: Manager}, Agent{ID: "worker", Rank: Worker})
	if err != nil || st.State != Stopped || st.Kept != "caller" {
		t.Fatalf("%+v %v", st, err)
	}
	if got := strings.Join(c.order, " "); got != "worker manager steward assistant" {
		t.Fatalf("order: %s", got)
	}
	for id, how := range c.gone {
		if how != "exit" {
			t.Errorf("%s: %s", id, how)
		}
	}
	if slices.Contains(c.asked, "steward") {
		t.Error("the steward's own stop asks; it was asked twice")
	}
}

func TestStopReadyKeepsNoteAndConversation(t *testing.T) {
	c := newComputer(t)
	c.stuck["a"] = true
	c.onTick = func(d time.Duration) {
		if d == time.Second {
			c.answer(t, "a", "commit abc, next: test", 0)
		}
	}
	st, err := c.run(t, Options{}, Agent{ID: "a"}, Agent{ID: "s", Rank: Steward, Task: "watch"})
	if err != nil {
		t.Fatal(err)
	}
	a, s := find(st, "a"), find(st, "s")
	if a.State != Ended || a.Note != "commit abc, next: test" || a.Conversation != "conv-a" || a.Why == "" {
		t.Errorf("%+v", a)
	}
	if s.Conversation != "conv-from-exit-s" || !strings.Contains(s.Note, "written by bashy") || !strings.Contains(s.Note, "watch") {
		t.Errorf("%+v", s)
	}
	if again, err := Load(); err != nil || len(again.Agents) != 2 {
		t.Errorf("the list is not kept: %+v %v", again, err)
	}
}

func TestStopKillsTheSilent(t *testing.T) {
	c := newComputer(t)
	st, err := c.run(t, Options{}, Agent{ID: "a", Name: "a"})
	if err != nil || c.gone["a"] != "kill" || find(st, "a").State != Killed || find(st, "a").Note == "" {
		t.Fatalf("%+v %v", st, err)
	}
	if took := c.now.Sub(c.began).Round(time.Minute); took != DefaultLimit {
		t.Errorf("killed after %s", took)
	}
}

func TestStopExtensionHasALimit(t *testing.T) {
	c := newComputer(t)
	c.onTick = func(d time.Duration) {
		if d%(4*time.Minute) == 0 { // always wants more
			c.answer(t, "a", "tests run", 5*time.Minute)
		}
	}
	st, err := c.run(t, Options{}, Agent{ID: "a"})
	if err != nil || find(st, "a").State != Killed || !strings.Contains(find(st, "a").Why, "busy") {
		t.Fatalf("%+v %v", st, err)
	}
	if took := c.now.Sub(c.began).Round(time.Minute); took != DefaultMax {
		t.Errorf("ended after %s", took)
	}
}

func TestStopNow(t *testing.T) {
	c := newComputer(t)
	c.onTick = func(d time.Duration) {
		switch d {
		case 2 * time.Second:
			if c.gone["idle"] != "exit" {
				t.Error("the idle agent waits")
			}
			if _, err := Answer([]string{"busy"}, "why", "", time.Hour, c.now); err == nil {
				t.Error("now gave more time")
			}
		}
	}
	st, err := c.run(t, Options{Now: true}, Agent{ID: "idle", Idle: true}, Agent{ID: "busy"})
	if err != nil || c.gone["busy"] != "kill" || slices.Contains(c.asked, "idle") {
		t.Fatalf("%+v %v %v", st, c.gone, err)
	}
	if took := c.now.Sub(c.began).Round(time.Minute); took != NowLimit {
		t.Errorf("ended after %s", took)
	}
}

func TestStopCancel(t *testing.T) {
	c := newComputer(t)
	c.onTick = func(d time.Duration) {
		switch d {
		case time.Second:
			c.answer(t, "a", "n", 0)
		case 5 * time.Second:
			if _, err := Cancel(c.now); err != nil {
				t.Error(err)
			}
		}
	}
	st, err := c.run(t, Options{}, Agent{ID: "a"}, Agent{ID: "b"})
	if err != ErrCancelled || c.gone["b"] != "" || find(st, "a").State != Ended {
		t.Fatalf("%+v %v", st, err)
	}
	if err := MayStart(); err != nil {
		t.Error(err)
	}
	if _, err := Cancel(c.now); err == nil {
		t.Error("cancelled twice")
	}
}

func TestStopLooksAgainBeforeEachEnd(t *testing.T) {
	c := newComputer(t)
	c.onTick = func(d time.Duration) {
		if d == DefaultLimit-time.Second {
			c.answer(t, "slow", "n", 0)
		}
	}
	// Leaving takes a minute, and meanwhile the next one asks for more time.
	c.onExit = func(a Agent) {
		if a.ID == "slow" {
			c.answer(t, "busy", "tests run", 10*time.Minute)
			c.now = c.now.Add(time.Minute)
		}
	}
	st, err := c.run(t, Options{}, Agent{ID: "slow"}, Agent{ID: "busy"})
	if took := c.now.Sub(c.began); err != nil || find(st, "busy").State != Killed || took < DefaultLimit+9*time.Minute {
		t.Fatalf("the extension was not seen: %s %+v %v", took, st, err)
	}

	c = newComputer(t)
	c.onKill = func(a Agent) {
		if a.ID == "a" {
			if _, err := Cancel(c.now); err != nil {
				t.Error(err)
			}
		}
	}
	st, err = c.run(t, Options{}, Agent{ID: "a"}, Agent{ID: "b"})
	if err != ErrCancelled || c.gone["b"] != "" || MayStart() != nil {
		t.Fatalf("a stop that was called off went on: %+v %v", st, err)
	}
	if st, _ = Load(); find(st, "a").State != Killed {
		t.Errorf("who has left is not on record: %+v", st)
	}
}

func TestStopKillsTheLowestRankFirst(t *testing.T) {
	c := newComputer(t)
	c.onKill = func(a Agent) {
		if st, err := Load(); err != nil || find(st, a.ID).Note == "" {
			t.Errorf("%s would be killed without a record: %v", a.ID, err)
		}
	}
	if _, err := c.run(t, Options{}, Agent{ID: "assistant", Rank: Assistant}, Agent{ID: "manager", Rank: Manager}, Agent{ID: "worker"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(c.order, " "); got != "worker manager assistant" {
		t.Fatal(got)
	}
}

func TestStopFindsWhoWasJustStarting(t *testing.T) {
	c := newComputer(t)
	c.late = []Agent{{ID: "late", PID: 7}}
	st, err := c.run(t, Options{}, Agent{ID: "a"})
	if err != nil || c.gone["late"] != "kill" || !slices.Contains(c.asked, "late") {
		t.Fatalf("%+v %v", st, err)
	}
}

func TestStopThatCannotListKeepsWhoWaits(t *testing.T) {
	c := newComputer(t)
	if _, err := Update(func(s *State) error {
		s.State, s.Agents = Running, []Agent{{ID: "left", Name: "left", Kind: "foreman", State: Ended}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, err := Stop(context.Background(), c, func() ([]Agent, error) {
		if st, err := Load(); err != nil || len(st.Back()) != 1 {
			t.Errorf("a crash now would lose the list: %+v %v", st, err)
		}
		return nil, fmt.Errorf("no list")
	}, Options{})
	if st, lerr := Load(); err == nil || lerr != nil || len(st.Back()) != 1 {
		t.Fatalf("%+v %v", st, lerr)
	}
}

func TestLateArrivalComesBackOnce(t *testing.T) {
	c := newComputer(t)
	if _, err := Update(func(s *State) error {
		s.State, s.Agents = Running, []Agent{{ID: "x", Name: "x", Kind: "foreman", Rank: Manager, PID: 5, State: Ended}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	c.late = []Agent{{ID: "x2", Name: "x", Kind: "foreman", Rank: Manager, PID: 7}}
	st, err := c.run(t, Options{})
	back := st.Back()
	if err != nil || len(back) != 1 || back[0].PID != 7 {
		t.Fatalf("%+v %v", back, err)
	}
	if err := CameBack(back[0], ""); err != nil { // the start failed: still one to bring back
		t.Fatal(err)
	}
	if st, err = Load(); err != nil || len(st.Back()) != 1 {
		t.Fatalf("%+v %v", st.Back(), err)
	}
	if again := st.Restore(back, nil); len(again) != 1 { // also when it was cut off itself
		t.Fatalf("%+v", again)
	}
}

func TestStopKeepsWhoStillWaits(t *testing.T) {
	c := newComputer(t)
	if _, err := Update(func(s *State) error {
		*s = State{State: Stopping, Driver: 1 << 30, DriverStart: "gone", Agents: []Agent{
			{ID: "left", Name: "left", Kind: "foreman", State: Ended, Note: "n", Conversation: "c"}, {ID: "a", Name: "a", Kind: "foreman", State: Asked}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	st, err := c.run(t, Options{}, Agent{ID: "a", Name: "a", Kind: "foreman", Rank: Manager})
	if err != nil || len(st.Agents) != 2 || find(st, "left").Conversation != "c" || c.gone["left"] != "" {
		t.Fatalf("%+v %v", st, err)
	}
}

func TestStopListFails(t *testing.T) {
	c := newComputer(t)
	_, err := Stop(context.Background(), c, func() ([]Agent, error) { return nil, fmt.Errorf("no list") }, Options{})
	if err == nil || MayStart() != nil {
		t.Fatalf("a failed order left the computer closed: %v", err)
	}
}

func TestWhoComesBack(t *testing.T) {
	st := State{Agents: []Agent{
		{ID: "w", Name: "w", Kind: "oneshot", State: Ended},
		{ID: "m", Name: "m", Kind: "foreman", Rank: Manager, State: Killed},
		{ID: "empty", Name: "e", Kind: "foreman", Rank: Manager, State: Ended, Empty: true},
		{ID: "s", Name: "s", Kind: "steward", Rank: Steward, State: Ended},
		{ID: "a", Name: "a", Kind: "interactive", Rank: Assistant, State: Ended},
		{ID: "here", Name: "h", Kind: "foreman", Rank: Manager, State: Failed},
		{ID: "done", Name: "d", Kind: "foreman", Rank: Manager, State: Ended, Back: "yes"},
	}}
	var ids []string
	for _, a := range st.Back() {
		ids = append(ids, a.ID)
	}
	if got := strings.Join(ids, " "); got != "a s m" {
		t.Fatal(got)
	}
}

func TestCutOffSessionsComeBack(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	now := time.Now()
	env := map[string]string{"CLAUDE_CODE_SESSION_ID": "parent-conversation", "CODEX_THREAD_ID": "own-conversation"}
	track := func(id string, pid int) string {
		t.Helper()
		key, err := Track(Agent{ID: id, Name: id, Kind: "foreman", Rank: Manager, Tool: "codex", PID: pid, Start: map[bool]string{true: "", false: "gone"}[pid == os.Getpid()], Began: now})
		if err != nil {
			t.Fatal(err)
		}
		env[SessionEnv] = key
		NoteConversation(func(k string) string { return env[k] })
		return key
	}
	track("running", os.Getpid())
	track("crashed", 1<<30)
	left := track("left", 1<<30)
	Untrack(left)
	lost, err := Lost(now)
	if err != nil || len(lost) != 1 || lost[0].ID != "crashed" || lost[0].Conversation != "own-conversation" || lost[0].Note == "" {
		t.Fatalf("%+v %v", lost, err)
	}
	if err := KeepConversation("crashed", 1<<30, "loaded-again"); err != nil {
		t.Fatal(err)
	}
	if again, err := Lost(now); err != nil || len(again) != 1 || again[0].Conversation != "loaded-again" {
		t.Errorf("the conversation a start loaded is not kept: %+v %v", again, err)
	}
	lost[0].Conversation = ""
	st := State{Agents: []Agent{{ID: "s", Name: "stopped", Kind: "foreman", Rank: Manager, State: Ended}}}
	if got := st.Restore(lost, nil); len(got) != 2 {
		t.Errorf("%+v", got)
	}
	if got := st.Restore(lost, []Agent{{Name: "crashed", Rank: Manager}}); len(got) != 1 || got[0].Name != "stopped" {
		t.Errorf("a running agent came back twice: %+v", got)
	}
	came := State{Agents: []Agent{{ID: "crashed", Name: "crashed", Kind: "foreman", Rank: Steward, State: Ended, Back: "yes"}}}
	if got := came.Restore(lost, nil); len(got) != 1 || got[0].State != Killed || got[0].Rank != Steward {
		t.Errorf("an agent that came back once and crashed then was forgotten: %+v", got)
	}
	if err := CameBack(lost[0], "yes"); err != nil {
		t.Fatal(err)
	}
	Forget(lost[0])
	if again, err := Lost(now); err != nil || len(again) != 0 {
		t.Errorf("%+v %v", again, err)
	}
	old, _, _ := strings.Cut(track("old", 1<<30), ":")
	dir, _ := ledgerDir()
	month := now.Add(-30 * 24 * time.Hour)
	raw, _ := os.ReadFile(filepath.Join(dir, old+".json"))
	var a Agent
	if err := json.Unmarshal(raw, &a); err != nil {
		t.Fatal(err)
	}
	a.Began = month // it ran for a month and was cut off today
	raw, _ = json.Marshal(a)
	if err := os.WriteFile(filepath.Join(dir, old+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := Lost(now); err != nil || len(got) != 1 {
		t.Errorf("a long session was forgotten: %+v %v", got, err)
	}
	if got, err := Lost(now.Add(lostFor + time.Hour)); err != nil || len(got) != 0 {
		t.Errorf("a session of last week came back: %+v %v", got, err)
	}
}

func TestStopThatWasCutOff(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	if _, err := Update(func(s *State) error {
		*s = State{State: Stopping, Driver: 1 << 30, DriverStart: "gone", Agents: []Agent{{ID: "a", Name: "a", Kind: "foreman", State: Asked}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	st, err := Open()
	if err != nil || st.State != Running || len(st.Back()) != 1 {
		t.Fatalf("%+v %v", st, err)
	}
}

func TestEmptyForemanStopsImmediately(t *testing.T) {
	c := newComputer(t)
	var ended time.Duration
	c.onExit = func(a Agent) {
		if a.Empty {
			ended = c.now.Sub(c.began)
		}
	}
	st, err := c.run(t, Options{Limit: 10 * time.Minute}, Agent{ID: "empty", Name: "empty", Kind: "foreman", Empty: true, Idle: true, Rank: Worker}, Agent{ID: "working", Name: "busy", Kind: "foreman", Rank: Manager})
	if err != nil {
		t.Fatal(err)
	}
	if c.gone["empty"] != "exit" || ended != 0 || slices.Contains(c.asked, "empty") || c.gone["working"] != "kill" || c.now.Sub(c.began) < 10*time.Minute || len(st.Back()) != 1 || st.Back()[0].ID != "working" {
		t.Fatalf("ended at %v, asked %v, result %v, back %v", ended, c.asked, c.gone, st.Back())
	}
}

func TestNamedCountdown(t *testing.T) {
	c := newComputer(t)
	a := Agent{ID: "a", Name: "A", Kind: "interactive", Rank: Manager}
	st, err := Stop(context.Background(), c, func() ([]Agent, error) { return []Agent{a}, MayStart() }, Options{Named: true, Clock: func() time.Time { return c.now }, Sleep: func(d time.Duration) {
		c.now = c.now.Add(d)
		if c.Alive(a) {
			c.answer(t, "a", "work saved", 0)
		}
	}})
	if err != nil || len(st.Back()) != 1 || st.Back()[0].Note != "work saved" || c.gone["a"] != "exit" {
		t.Fatal(st, err)
	}
	root, err := Load()
	if err != nil || root.State != Running || len(root.Agents) != 0 || root.Named == nil || MayStart() != nil {
		t.Fatal(root, err)
	}
	if err := Pause("owner", "pause", c.now); err != nil {
		t.Fatal(err)
	}
	if err := Resume(); err != nil {
		t.Fatal(err)
	}
	root, _ = Load()
	if root.Named == nil || len(root.Named.Back()) != 1 {
		t.Fatal("pause lost the named note")
	}
	if err := NamedReturn(a, "started"); err != nil {
		t.Fatal(err)
	}
	root, _ = Load()
	if len(root.Named.Back()) != 0 {
		t.Fatal("restored twice")
	}
}

func TestWholeStopWins(t *testing.T) {
	c := newComputer(t)
	a := Agent{ID: "alpha", Name: "agent", Session: "live", Kind: "interactive", Rank: Manager, State: Ready, Note: "saved work", Conversation: "thread"}
	_, e := Update(func(s *State) error {
		s.Named = &State{Scoped: true, Driver: os.Getpid(), State: Stopping, Agents: []Agent{a}}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
	st, e := c.run(t, Options{Now: true}, Agent{ID: a.ID, Name: a.Name, Kind: a.Kind, Rank: a.Rank, Session: a.Session})
	if e != nil || st.State != Stopped || len(st.Back()) != 1 || st.Back()[0].Note != a.Note || st.Back()[0].Conversation != "thread" || c.gone[a.ID] != "exit" {
		t.Fatal(st, e)
	}
}
