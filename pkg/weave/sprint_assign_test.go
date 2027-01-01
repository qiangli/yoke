package weave

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/lens"
	todopkg "github.com/qiangli/yoke/pkg/todo"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/ladder"
	"github.com/spf13/cobra"
)

func seedAssignmentReady(t *testing.T, root string) {
	t.Helper()
	dir, err := weaveQueueDir(root)
	if err != nil {
		t.Fatal(err)
	}
	launch, err := weaveResolveAgent("agent-a")
	if err != nil {
		t.Fatal(err)
	}
	row, _ := fleetRowForEntry(dir, "agent-a", time.Now(), false, nil)
	if !row.Found {
		t.Fatalf("fixture tool not found: %+v", row)
	}
	fingerprint := fleetBindingFingerprint(launch, row.Path)
	saveFleetProbeCache(dir, map[string]fleetProbeEntry{"agent:" + launch.Binding(): {Capable: true, Path: row.Path, Binding: fingerprint, ProbedAt: time.Now()}})
}

func TestAssignDispatch(t *testing.T) {
	for _, tc := range []struct {
		name              string
		busy, dry, manual bool
		band              int
		want              string
		launches          int
	}{
		{name: "fit", band: 3, want: "match", launches: 1},
		{name: "busy", busy: true, dry: true, band: 3, want: "wait"},
		{name: "cascade", manual: true, band: 4, want: "manual override", launches: 1},
		{name: "L5 cascade", manual: true, band: 5, want: "manual override", launches: 1},
		{name: "dry-run", dry: true, band: 3, want: "match"},
		{name: "manual", manual: true, band: 3, want: "manual override", launches: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("BASHY_HOME", home)
			t.Setenv("BASHY_SPRINT_DIR", filepath.Join(home, "sprint"))
			t.Setenv("BASHY_ROOM_DIR", filepath.Join(home, "room"))
			pool := []ladder.Entrant{{Agent: "agent-a", Vendor: "tool-a", Band: 3, Free: !tc.busy, Standings: map[ladder.Duty]ladder.DutyStanding{ladder.DutyCode: {R: 1800, RD: 50}}}}
			var out bytes.Buffer
			cmd := &cobra.Command{}
			cmd.SetOut(&out)
			cmd.SetContext(context.Background())
			launches, events, fallbacks := 0, 0, 0
			deps := sprintAssignDeps{preflight: func(agent string) error {
				if agent != "agent-a" {
					t.Fatalf("preflight checked %s, actual pick is agent-a", agent)
				}
				if launches != 0 {
					t.Fatal("preflight ran after launch")
				}
				return nil
			}, launch: func(_ *cobra.Command, r sprintAssignLaunch) error {
				launches++
				if r.Env["BASHY_AGENT"] != "agent-a" {
					t.Fatalf("missing identity: %+v", r)
				}
				if r.IdleTimeout != 10*time.Minute {
					t.Fatalf("want IdleTimeout 10m, got %v", r.IdleTimeout)
				}
				return nil
			}, record: func(kind string, e sprintAssignEvent) error {
				if kind == "fallback" {
					fallbacks++
					if e.Seat != "worker" || e.WantedBand != tc.band || e.Band != 3 || e.ChosenAgent != "agent-a" {
						t.Fatalf("fallback: %+v", e)
					}
					return nil
				}
				events++
				if kind != "assign" || e.Run != 7 || e.Agent != "agent-a" {
					t.Fatalf("event: %s %+v", kind, e)
				}
				if tc.manual && !e.Manual {
					t.Fatal("override not logged")
				}
				return nil
			}, seed: func() (int64, error) { return 7, nil }}
			manual := ""
			if tc.manual {
				manual = "agent-a"
			}
			err := sprintAssignDispatch(cmd, ladder.StoryTask{ID: "story", Duty: ladder.DutyCode, Band: tc.band, Rating: 1550}, pool, ladder.Lines{L4Code: 1750}, manual, tc.dry, "repo", deps)
			if err != nil {
				t.Fatal(err)
			}
			if launches != tc.launches || events != tc.launches {
				t.Fatalf("launches=%d events=%d", launches, events)
			}
			if want := map[bool]int{true: 1, false: 0}[tc.band > 3 && tc.launches > 0]; fallbacks != want {
				t.Fatalf("fallbacks=%d want %d", fallbacks, want)
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Fatal(out.String())
			}
		})
	}
}

func TestReviewDispatchDominanceAndEscalation(t *testing.T) {
	author := ladder.DutyStanding{R: 1800, RD: 50}
	pool := []ladder.Entrant{{Agent: "agent-b", Vendor: "tool-b", Band: 4, Free: true, Standings: map[ladder.Duty]ladder.DutyStanding{ladder.DutyCode: {R: 1950, RD: 50}}}}
	for _, dry := range []bool{true, false} {
		var out bytes.Buffer
		cmd := &cobra.Command{}
		cmd.SetOut(&out)
		events := 0
		checked := false
		record := func(kind string, e sprintAssignEvent) error {
			if !checked {
				t.Fatal("review recorded before readiness preflight")
			}
			events++
			if kind != "review-assign" || e.Agent != "agent-b" {
				t.Fatalf("%s %+v", kind, e)
			}
			return nil
		}
		if err := sprintReviewDispatch(cmd, "story", author, 3, "tool-a", pool, dry, record, func(agent string) error {
			if agent != "agent-b" {
				t.Fatalf("preflight checked %s", agent)
			}
			checked = true
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "agent-b") || events != map[bool]int{true: 0, false: 1}[dry] {
			t.Fatal(out.String(), events)
		}
	}
	pool[0].Standings[ladder.DutyCode] = ladder.DutyStanding{R: 1800, RD: 50}
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	if err := sprintReviewDispatch(cmd, "story", author, 3, "tool-a", pool, true, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "agent-b") {
		t.Fatal(out.String())
	}
}

func TestAssignBusyUsesLiveQueueCheck(t *testing.T) {
	q := &weaveQueue{Items: []*weaveItem{{ID: 4, State: "working", WrapperPid: os.Getpid(), LaunchSpec: &weaveLaunchSpec{Agent: "agent-a"}}}}
	if !sprintAssignBusy([]*weaveQueue{q}, []string{"agent-a"}) {
		t.Fatal("live run not excluded")
	}
	q.Items[0].State = "done"
	if sprintAssignBusy([]*weaveQueue{q}, []string{"agent-a"}) {
		t.Fatal("terminal run excluded")
	}
}

func TestAssignCommandSeedsLinksAndInjectsIdentity(t *testing.T) {
	t.Setenv("WEAVE_CONDUCTOR", "coordinator")
	root := setupIsolationFixture(t)
	t.Chdir(root)
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_SPRINT_DIR", filepath.Join(home, "sprint"))
	t.Setenv("BASHY_ROOM_DIR", filepath.Join(home, "room"))
	t.Setenv("BASHY_FLEET_SEEDS", "off")
	t.Setenv("BASHY_AGENTS_PATH", "")
	t.Setenv("BASHY_MODELS_PATH", "")
	cat := fleet.New(fleet.WithRoot(t.TempDir()))
	old := fleetCatalog
	fleetCatalog = func() *fleet.Catalog { return cat }
	t.Cleanup(func() { fleetCatalog = old })
	for _, err := range []error{cat.SaveTool(fleet.Tool{Name: "tool-a", Kind: fleet.ToolKindCLI, CLI: fleet.ToolCLI{Binary: "sh", Launch: fleet.ToolLaunch{Exec: "sh --model {model} {prompt}"}}}), cat.SaveModel(fleet.Model{Name: "model-a", Band: 3, CostMicro: 100}), cat.SaveAgent(fleet.Agent{Name: "agent-a", Tool: "tool-a", Model: "model-a", Band: 3})} {
		if err != nil {
			t.Fatal(err)
		}
	}
	board, _ := sprintStoreDir()
	if err := withWeaveQueueLock(board, func(q *weaveQueue) error {
		q.Stories = append(q.Stories, &weaveStory{ID: 1, Title: "dispatch", Column: "doing"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	story, err := todopkg.Add(todopkg.RepoStore(root), "implement", "story body", "p1", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	story.Sprint = 1
	markStoryReady(story) // prepared; dispatch requires it only on a require:prepared sprint
	if _, err = todopkg.RepoStore(root).Save(story); err != nil {
		t.Fatal(err)
	}
	seedAssignmentReady(t, root)
	launched := 0
	guarded := 0
	oldLaunch := sprintAssignLaunchWorker
	t.Cleanup(func() { sprintAssignLaunchWorker = oldLaunch })
	sprintAssignLaunchWorker = func(_ *cobra.Command, r sprintAssignLaunch) error {
		launched++
		if r.Agent != "agent-a" || r.Env["BASHY_AGENT"] != "agent-a" || r.Repo != root || r.IdleTimeout != 10*time.Minute {
			t.Fatalf("launch %+v", r)
		}
		dir, _ := weaveQueueDir(root)
		q, err := loadWeaveQueue(dir)
		if err != nil {
			t.Fatal(err)
		}
		run := findWeaveItem(q, r.Run)
		if run == nil || run.Points != 5 || run.Register != story.ID || !strings.Contains(run.Body, "story body") || !strings.Contains(run.Body, "Story-ID: "+story.ID) {
			t.Fatalf("run %+v", run)
		}
		// Every worker brief carries the collaboration rules: a worker is the
		// agent most likely to meet a diff it did not make.
		for _, want := range []string{"bashy skill show collaborate", "bashy claim who", "never stash, revert, reset", "bashy claim request"} {
			if !strings.Contains(run.Body, want) {
				t.Fatalf("worker brief missing %q:\n%s", want, run.Body)
			}
		}
		b, err := loadWeaveQueue(board)
		if err != nil {
			t.Fatal(err)
		}
		s := findWeaveStory(b, 1)
		if len(s.Runs) != 1 || s.Runs[0].ID != r.Run {
			t.Fatalf("links %+v", s.Runs)
		}
		data, _ := json.Marshal(s)
		if !bytes.Contains(data, []byte("assign")) {
			t.Fatalf("missing assignment before launch: %s", data)
		}
		var event sprintAssignEvent
		for _, entry := range s.Thread {
			if entry.Kind == "assign" {
				if err := json.Unmarshal([]byte(entry.Body), &event); err != nil {
					t.Fatal(err)
				}
			}
		}
		route := event.Route
		if route == nil || event.Agent != r.Agent || event.Run != r.Run || event.Story != story.ID || route.Scope != story.ID+" "+story.Title || route.ReportTo != "coordinator" || route.Evidence == "" || time.Until(route.Checkpoint) < 29*time.Minute || time.Until(route.Checkpoint) > 30*time.Minute || !strings.Contains(run.Body, route.brief()) {
			t.Fatalf("incomplete delegation %+v / %+v", event, route)
		}
		if r.beforeLaunch == nil {
			t.Fatal("assignment lost its local launch guard")
		}
		run.LaunchSpec = &weaveLaunchSpec{Agent: r.Agent}
		return r.beforeLaunch(run)
	}
	for _, tc := range []struct {
		name, env, reason       string
		flags                   []string
		shadow, probe, cooldown bool
	}{
		{name: "tool flags", flags: []string{"--exclude-tool", "tool-a", "--exclude-tool", "other"}, reason: "tool:tool-a"},
		{name: "agent flags", flags: []string{"--exclude-agent", "agent-a", "--exclude-agent", "other"}, reason: "agent:agent-a"},
		{name: "tool env", env: " tool:tool-a , agent:other ", reason: "tool:tool-a"},
		{name: "agent env", env: "agent:agent-a", reason: "agent:agent-a"},
		{name: "binding env", env: "agent:tool-a:model-a", reason: "agent:tool-a:model-a"},
		{name: "additive", env: "tool:tool-a", flags: []string{"--exclude-agent", "other"}, reason: "tool:tool-a"},
		{name: "shadow", shadow: true, reason: "shadow"},
		{name: "probe", probe: true, reason: "cached probe: unusable"},
		{name: "quota cooldown", cooldown: true, reason: "quota-exhausted until "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BASHY_SPRINT_DISPATCH_EXCLUDE", tc.env)
			if tc.cooldown {
				dir, err := weaveQueueDir(root)
				if err != nil {
					t.Fatal(err)
				}
				if err := recordToolCooldownCause(dir, "tool-a", time.Now().Add(time.Hour), weaveCooldownQuota); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := saveToolCooldowns(dir, toolCooldowns{Tools: map[string]string{}}); err != nil {
						t.Error(err)
					}
				})
			}
			if tc.shadow {
				if err := cat.SaveAgent(fleet.Agent{Name: "agent-a", Tool: "tool-a", Model: "model-a", Band: 3, Role: &fleet.AgentRole{Scope: "shadow"}}); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := cat.SaveAgent(fleet.Agent{Name: "agent-a", Tool: "tool-a", Model: "model-a", Band: 3}); err != nil {
						t.Error(err)
					}
				})
			}
			if tc.probe {
				dir, err := weaveQueueDir(root)
				if err != nil {
					t.Fatal(err)
				}
				saveFleetProbeCache(dir, map[string]fleetProbeEntry{"tool-a": {Capable: false, ProbedAt: time.Now()}})
				t.Cleanup(func() { saveFleetProbeCache(dir, nil) })
			}
			for _, manual := range []bool{false, true} {
				cmd := newSprintAssignCmd()
				args := append([]string{"1", story.ID, "--repo", root, "--dry-run"}, tc.flags...)
				if manual {
					args = append(args, "--agent", "agent-a")
				}
				cmd.SetArgs(args)
				var out bytes.Buffer
				cmd.SetOut(&out)
				cmd.SetErr(&out)
				err := cmd.Execute()
				if manual {
					if err == nil || !strings.Contains(err.Error(), "not an eligible fleet binding") {
						t.Fatalf("manual exclusion: %v", err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(out.String(), "excluded=agent-a") || !strings.Contains(out.String(), tc.reason) || (!manual && !strings.Contains(out.String(), "capacity wait: no agent available")) {
					t.Fatal(out.String())
				}
				if launched != 0 {
					t.Fatal("excluded entrant launched")
				}
			}
		})
	}
	capCmd := newSprintAssignCmd()
	capCmd.SetArgs([]string{"1", story.ID, "--repo", root, "--dry-run", "--require-capability", "image"})
	var capOut bytes.Buffer
	capCmd.SetOut(&capOut)
	capCmd.SetErr(&capOut)
	if err := capCmd.Execute(); err != nil || !strings.Contains(capOut.String(), "missing declared capability image") || !strings.Contains(capOut.String(), "capacity wait") {
		t.Fatalf("capability filter: %v, %s", err, capOut.String())
	}
	refusal := newSprintAssignCmd()
	refusal.SetArgs([]string{"1", story.ID, "--repo", root, "--agent", "agent-a"})
	refusal.SetOut(&bytes.Buffer{})
	refusal.SetErr(&bytes.Buffer{})
	if err := refusal.Execute(); err == nil || !strings.Contains(err.Error(), "--probe") {
		t.Fatalf("missing probe did not refuse before seed: %v", err)
	}
	if pending, err := todopkg.RepoStore(root).Resolve(story.ID); err != nil || pending.Weave != 0 || launched != 0 {
		t.Fatalf("refusal seeded or launched work: %+v, %v, launches=%d", pending, err, launched)
	}
	seedAssignmentReady(t, root)
	t.Run("protected role cannot be picked or forced", func(t *testing.T) {
		deliveryGuardRoles(t, "agent-a")
		for _, manual := range []string{"", "agent-a", "tool-a:model-a"} {
			cmd := newSprintAssignCmd()
			args := []string{"1", story.ID, "--repo", root}
			if manual != "" {
				args = append(args, "--agent", manual)
			}
			cmd.SetArgs(args)
			var out bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			err := cmd.Execute()
			if err == nil || manual != "" && !strings.Contains(err.Error(), "coordinates") || manual == "" && !strings.Contains(err.Error(), "capacity wait") {
				t.Fatalf("manual=%q: %v %s", manual, err, out.String())
			}
			if pending, err := todopkg.RepoStore(root).Resolve(story.ID); err != nil || pending.Weave != 0 || pending.Assignee != "" || launched != 0 {
				t.Fatalf("protected assignment had side effects: %+v %v launches=%d", pending, err, launched)
			}
		}
	})
	for _, dry := range []bool{true, false} {
		cmd := NewSprintCmd()
		WithSprintAssignGuard(cmd, func(run int64, born time.Time, registered, selected string) error {
			if dry || run < 1 || born.IsZero() || registered != story.ID || selected != "agent-a" {
				t.Fatal("guard received a different worker")
			}
			guarded++
			return nil
		})
		args := []string{"assign", "1", story.ID, "--repo", root, "--points", "5", "--agent", "agent-a"}
		if dry {
			args = append(args, "--dry-run")
		}
		cmd.SetArgs(args)
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		if dry && launched != 0 {
			t.Fatal("dry run launched")
		}
	}
	if launched != 1 || guarded != 1 {
		t.Fatal(launched, guarded)
	}
	loaded, err := todopkg.RepoStore(root).Resolve(story.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Assignee != "agent-a" || loaded.Weave == 0 {
		t.Fatalf("story %+v", loaded)
	}
	if _, err := os.Stat(ladder.DefaultStorePath()); !os.IsNotExist(err) {
		t.Fatal("dispatch must not write ladder events", err)
	}
}

func TestAssignPoolReplayProbeAndBusyClone(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_SPRINT_DIR", filepath.Join(home, "sprint"))
	t.Setenv("BASHY_ROOM_DIR", filepath.Join(home, "room"))
	t.Setenv("BASHY_FLEET_SEEDS", "off")
	t.Setenv("BASHY_AGENTS_PATH", "")
	t.Setenv("BASHY_MODELS_PATH", "")
	cat := fleet.New(fleet.WithRoot(t.TempDir()))
	old := fleetCatalog
	fleetCatalog = func() *fleet.Catalog { return cat }
	t.Cleanup(func() { fleetCatalog = old })
	for _, err := range []error{cat.SaveTool(fleet.Tool{Name: "tool-a"}), cat.SaveModel(fleet.Model{Name: "model-a", Band: 3, CostMicro: 100}), cat.SaveAgent(fleet.Agent{Name: "agent-a", Tool: "tool-a", Model: "model-a", Band: 3}), cat.SaveAgent(fleet.Agent{Name: "agent-a-copy", Tool: "tool-a", Model: "model-a", ClonedFrom: "agent-a", Ephemeral: true})} {
		if err != nil {
			t.Fatal(err)
		}
	}
	root := t.TempDir()
	now := time.Now()
	pool, _, err := sprintAssignPool(root, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(pool) != 1 || pool[0].Band != 3 || !pool[0].Free || pool[0].CostPerPoint != 100 {
		t.Fatalf("pool %+v", pool)
	}
	store, err := ladder.OpenStore(ladder.DefaultStorePath())
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Append(ladder.Event{Kind: ladder.EventKindSeat, Agent: "tool-a:model-a", At: now, Season: ladder.SeasonOf(now), Provisional: 5}); err != nil {
		t.Fatal(err)
	}
	events, err := sprintAssignReadEvents()
	if err != nil {
		t.Fatal(err)
	}
	pool, _, err = sprintAssignPool(root, events, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(pool) != 1 || pool[0].Band != 3 {
		t.Fatalf("provisional event changed the band %+v", pool)
	}
	dir, _ := weaveQueueDir(root)
	if err = withWeaveQueueLock(dir, func(q *weaveQueue) error {
		q.Items = append(q.Items, &weaveItem{ID: 1, State: "working", WrapperPid: os.Getpid(), LaunchSpec: &weaveLaunchSpec{Agent: "agent-a-copy"}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	pool, _, err = sprintAssignPool(root, events, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(pool) != 1 || pool[0].Free {
		t.Fatalf("busy clone %+v", pool)
	}
	saveFleetProbeCache(dir, map[string]fleetProbeEntry{"tool-a": {Capable: false, ProbedAt: now}})
	pool, _, err = sprintAssignPool(root, events, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(pool) != 0 {
		t.Fatalf("unusable tool %+v", pool)
	}
}

func TestReviewCommandUnknownStandingEscalates(t *testing.T) {
	root := setupIsolationFixture(t)
	t.Chdir(root)
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_SPRINT_DIR", filepath.Join(home, "sprint"))
	t.Setenv("BASHY_ROOM_DIR", filepath.Join(home, "room"))
	t.Setenv("BASHY_FLEET_SEEDS", "off")
	t.Setenv("BASHY_AGENTS_PATH", "")
	t.Setenv("BASHY_MODELS_PATH", "")
	cat := fleet.New(fleet.WithRoot(t.TempDir()))
	old := fleetCatalog
	fleetCatalog = func() *fleet.Catalog { return cat }
	t.Cleanup(func() { fleetCatalog = old })
	board, _ := sprintStoreDir()
	if err := withWeaveQueueLock(board, func(q *weaveQueue) error {
		q.Stories = append(q.Stories, &weaveStory{ID: 1, Title: "review"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	story, err := todopkg.Add(todopkg.RepoStore(root), "task", "body", "p1", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	story.Sprint = 1
	markStoryReady(story) // prepared; dispatch requires it only on a require:prepared sprint
	if _, err = todopkg.RepoStore(root).Save(story); err != nil {
		t.Fatal(err)
	}
	cmd := newSprintReviewCmd()
	cmd.SetArgs([]string{"1", story.ID, "--author", "tool-a:model-a", "--author-band", "3"})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	if err = cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "capacity wait: no agent available") {
		t.Fatal(out.String())
	}
	q, err := loadWeaveQueue(board)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(findWeaveStory(q, 1))
	if bytes.Contains(data, []byte("review-assign")) {
		t.Fatalf("capacity wait recorded an assignment: %s", data)
	}
}

func TestSprintAssignIdleTimeout(t *testing.T) {
	root := setupIsolationFixture(t)
	t.Chdir(root)
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_SPRINT_DIR", filepath.Join(home, "sprint"))
	t.Setenv("BASHY_ROOM_DIR", filepath.Join(home, "room"))
	t.Setenv("BASHY_FLEET_SEEDS", "off")
	t.Setenv("BASHY_AGENTS_PATH", "")
	t.Setenv("BASHY_MODELS_PATH", "")
	cat := fleet.New(fleet.WithRoot(t.TempDir()))
	oldFleet := fleetCatalog
	fleetCatalog = func() *fleet.Catalog { return cat }
	t.Cleanup(func() { fleetCatalog = oldFleet })
	for _, err := range []error{
		cat.SaveTool(fleet.Tool{Name: "tool-a", Kind: fleet.ToolKindCLI, CLI: fleet.ToolCLI{Binary: "sh", Launch: fleet.ToolLaunch{Exec: "sh --model {model} {prompt}"}}}),
		cat.SaveModel(fleet.Model{Name: "model-a", Band: 3, CostMicro: 100}),
		cat.SaveAgent(fleet.Agent{Name: "agent-a", Tool: "tool-a", Model: "model-a", Band: 3}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	seedAssignmentReady(t, root)
	board, _ := sprintStoreDir()
	if err := withWeaveQueueLock(board, func(q *weaveQueue) error {
		q.Stories = append(q.Stories, &weaveStory{ID: 1, Title: "dispatch", Column: "doing"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	script := []byte("echo test\n")
	task := lens.ScriptTask{Schema: "lens-script-task-v1", Artifact: lens.CompiledScriptArtifact{Name: lens.ScriptArtifactName(script), Digest: lens.ScriptArtifactDigest(script), Script: script}, Caps: []string{"read-only"}, Effects: []string{"pure"}, Help: "script", NoInput: true}
	taskBody, err := json.Marshal(task)
	if err != nil {
		t.Fatal(err)
	}
	taskFile := filepath.Join(home, "task.json")
	if err := os.WriteFile(taskFile, taskBody, 0600); err != nil {
		t.Fatal(err)
	}
	runner, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	var captured sprintAssignLaunch
	oldLaunch := sprintAssignLaunchWorker
	t.Cleanup(func() { sprintAssignLaunchWorker = oldLaunch })
	sprintAssignLaunchWorker = func(_ *cobra.Command, r sprintAssignLaunch) error {
		captured = r
		return nil
	}

	for _, tc := range []struct {
		name        string
		script      bool
		flag        string
		wantTimeout time.Duration
	}{
		{name: "model default", flag: "", wantTimeout: 10 * time.Minute},
		{name: "model custom flag", flag: "7m", wantTimeout: 7 * time.Minute},
		{name: "model zero keeps default", flag: "0", wantTimeout: 10 * time.Minute},
		{name: "script default", script: true, flag: "", wantTimeout: 10 * time.Minute},
		{name: "script custom flag", script: true, flag: "15m", wantTimeout: 15 * time.Minute},
		{name: "script zero keeps default", script: true, flag: "0", wantTimeout: 10 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			captured = sprintAssignLaunch{}
			story, err := todopkg.Add(todopkg.RepoStore(root), "task-"+tc.name, "body", "p1", nil, "", "")
			if err != nil {
				t.Fatal(err)
			}
			story.Sprint = 1
			markStoryReady(story) // prepared; dispatch requires it only on a require:prepared sprint
			if _, err = todopkg.RepoStore(root).Save(story); err != nil {
				t.Fatal(err)
			}
			cmd := newSprintAssignCmd()
			var args []string
			if tc.script {
				args = []string{"1", story.ID, "--repo", root, "--script-task", taskFile, "--script-runner", runner}
			} else {
				args = []string{"1", story.ID, "--repo", root, "--points", "3", "--agent", "agent-a"}
			}
			if tc.flag != "" {
				args = append(args, "--idle-timeout", tc.flag)
			}
			cmd.SetArgs(args)
			var buf bytes.Buffer
			cmd.SetOut(&buf)
			cmd.SetErr(&buf)
			if err := cmd.Execute(); err != nil {
				t.Fatalf("cmd.Execute: %v\nOutput: %s", err, buf.String())
			}
			if captured.IdleTimeout != tc.wantTimeout {
				t.Fatalf("launch IdleTimeout = %v, want %v", captured.IdleTimeout, tc.wantTimeout)
			}
		})
	}
}
