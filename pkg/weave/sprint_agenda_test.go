// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

package weave

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/feedback"
	"github.com/qiangli/yoke/pkg/issue"
	todopkg "github.com/qiangli/yoke/pkg/todo"
)

// agendaEnv points every store the agenda reads at a scratch tree and runs
// the test inside a scratch repository. It returns the tree's root, the
// repository and the bashy home.
func agendaEnv(t *testing.T) (root, repo, bashyHome string) {
	t.Helper()
	root = t.TempDir()
	repo = filepath.Join(root, "repo")
	bashyHome = filepath.Join(root, "home")
	for _, d := range []string{filepath.Join(repo, ".git"), bashyHome} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("BASHY_HOME", bashyHome)
	t.Setenv("BASHY_TODO_DIR", filepath.Join(bashyHome, "todo"))
	t.Setenv("BASHY_SPRINT_DIR", filepath.Join(bashyHome, "sprint"))
	t.Setenv("BASHY_ASK_DIR", filepath.Join(bashyHome, "ask"))
	t.Chdir(repo)
	return root, repo, bashyHome
}

func agendaAdd(t *testing.T, st *issue.Store, title string, edit func(*issue.Issue)) *issue.Issue {
	t.Helper()
	it, err := todopkg.Add(st, title, "", "", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if edit != nil {
		edit(it)
		if _, err := st.Save(it); err != nil {
			t.Fatal(err)
		}
	}
	return it
}

func runAgendaJSON(t *testing.T) (sprintAgenda, string) {
	t.Helper()
	var out, errb bytes.Buffer
	cmd := NewSprintCmd()
	cmd.SetOut(&out)
	cmd.SetErr(&errb)
	cmd.SetArgs([]string{"agenda", "--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("sprint agenda: %v\n%s", err, errb.String())
	}
	var env struct {
		Result sprintAgenda `json:"result"`
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("parse: %v\n%s", err, out.String())
	}
	if env.Result.Schema != sprintAgendaSchema {
		t.Fatalf("schema = %q, want %q", env.Result.Schema, sprintAgendaSchema)
	}
	return env.Result, out.String()
}

func TestAgendaOneOfEachSeverity(t *testing.T) {
	now := time.Now().UTC()
	a := buildAgenda(agendaInput{
		Needs: []agendaNeed{
			{ID: "r1", Kind: "decision", Title: "Pick the release name", Urgency: "normal", State: "open", Created: now.Add(-time.Hour)},
			{ID: "r2", Kind: "info", Title: "The disk is nearly full", Urgency: "urgent", State: "open", Created: now.Add(-time.Minute)},
		},
		Proposals: []agendaProposal{{At: now.Add(-2 * time.Hour), Action: "retire", Subject: "old app", id: "proposal-1"}},
	}, now)
	if a.Needs.Count != 3 || a.Needs.Severity != "red" {
		t.Fatalf("count/severity = %d/%s, want 3/red", a.Needs.Count, a.Needs.Severity)
	}
	if want := "The disk is nearly full and 2 more"; a.Needs.Line != want {
		t.Fatalf("line = %q, want %q", a.Needs.Line, want)
	}
	if got := a.Needs.BySeverity; got != (agendaSeverities{Red: 1, Amber: 1, Grey: 1}) {
		t.Fatalf("by_severity = %+v, want 1/1/1", got)
	}
}

// Sprint 938, story 3d2d5050: the record carries how many requests wait on
// the person and the newest of them, once, for today and the board's box;
// count, severity and line keep their meaning.
func TestAgendaCarriesApprovalsWaitingAndNewest(t *testing.T) {
	now := time.Now().UTC()
	a := buildAgenda(agendaInput{
		Needs: []agendaNeed{
			{ID: "r-new", Kind: "approval", Title: "Authorize the  handoff", Urgency: "normal", State: "open", Created: now.Add(-time.Minute)},
			{ID: "r-old", Kind: "info", Title: "The disk is nearly full", Urgency: "urgent", State: "open", Created: now.Add(-time.Hour)},
		},
		Proposals: []agendaProposal{{At: now.Add(-2 * time.Hour), Action: "retire", Subject: "old app", id: "proposal-1"}},
	}, now)
	if a.Needs.Approvals != 2 || a.Needs.NewestApproval == nil ||
		*a.Needs.NewestApproval != (agendaApprovalRef{ID: "r-new", Title: "Authorize the handoff"}) {
		t.Fatalf("approvals = %d newest = %+v, want 2 and r-new with its plain title", a.Needs.Approvals, a.Needs.NewestApproval)
	}
	if a.Needs.Count != 3 || a.Needs.Severity != "red" || a.Needs.Line != "The disk is nearly full and 2 more" {
		t.Fatalf("count/severity/line changed meaning: %d/%s/%q", a.Needs.Count, a.Needs.Severity, a.Needs.Line)
	}
	none := buildAgenda(agendaInput{Proposals: []agendaProposal{{At: now, Action: "retire", Subject: "old app", id: "p"}}}, now)
	if none.Needs.Approvals != 0 || none.Needs.NewestApproval != nil {
		t.Fatalf("no request open: approvals = %d newest = %+v, want 0 and none", none.Needs.Approvals, none.Needs.NewestApproval)
	}
	raw, err := json.Marshal(none.Needs)
	if err != nil || !strings.Contains(string(raw), `"approvals":0`) || strings.Contains(string(raw), "newest_approval") {
		t.Fatalf("record json = %s (%v), want approvals 0 and no newest_approval", raw, err)
	}
}

// A report needs no decision, so it is an agenda item but not a request: the
// count the board's badge and top bar draw (Approvals), the severity and the
// newest request take real requests only, and a list of reports alone waits on
// nobody. Count keeps every item, reports included, so they keep their count.
func TestAgendaCountsRealRequestsOnly(t *testing.T) {
	now := time.Now().UTC()
	a := buildAgenda(agendaInput{Needs: []agendaNeed{
		{ID: "r1", Kind: "approval", Title: "Deploy the hotfix", Urgency: "normal", State: "open", Created: now.Add(-time.Hour)},
		{ID: "fb1", Kind: "triage", Title: "Report one", Urgency: "low", State: "open", Created: now.Add(-time.Minute), Report: true},
		{ID: "fb2", Kind: "triage", Title: "Report two", Urgency: "low", State: "open", Created: now.Add(-2 * time.Minute), Report: true},
	}}, now)
	if a.Needs.Approvals != 1 || a.Needs.NewestApproval == nil || a.Needs.NewestApproval.ID != "r1" {
		t.Fatalf("approvals = %d newest = %+v, want the one real request", a.Needs.Approvals, a.Needs.NewestApproval)
	}
	if a.Needs.Count != 3 || a.Needs.Severity != "amber" || a.Needs.BySeverity != (agendaSeverities{Amber: 1}) {
		t.Fatalf("count/severity/by_severity = %d/%s/%+v, want 3 (every item) and the real request's amber once",
			a.Needs.Count, a.Needs.Severity, a.Needs.BySeverity)
	}
	only := buildAgenda(agendaInput{Needs: []agendaNeed{
		{ID: "fb1", Kind: "triage", Title: "Report one", Urgency: "low", State: "open", Created: now, Report: true},
	}}, now)
	if only.Needs.Approvals != 0 || only.Needs.NewestApproval != nil || only.Needs.Severity != "none" || only.Needs.Count != 1 {
		t.Fatalf("reports alone: approvals = %d newest = %+v severity = %s count = %d, want 0, none, none, 1",
			only.Needs.Approvals, only.Needs.NewestApproval, only.Needs.Severity, only.Needs.Count)
	}
}

func TestAgendaNothingWaiting(t *testing.T) {
	a := buildAgenda(agendaInput{}, time.Now())
	if a.Needs.Count != 0 || a.Needs.Severity != "none" || a.Needs.Line == "" {
		t.Fatalf("needs = %+v, want count 0, severity none and a line", a.Needs)
	}
}

func TestAgendaCountsHostStoreIntakeInsideRepository(t *testing.T) {
	_, repo, _ := agendaEnv(t)
	agendaAdd(t, todopkg.RepoStore(repo), "a repository chore", nil)
	host, err := todopkg.UserStore("steward")
	if err != nil {
		t.Fatal(err)
	}
	it := agendaAdd(t, host, "a captured runtime failure", func(it *issue.Issue) {
		it.Origin, it.Kind = "feedback:runtime", "runtime"
	})
	a, _ := runAgendaJSON(t)
	if a.Needs.Count != 1 || a.Needs.Items[0].ID != it.ID || a.Needs.Items[0].Source != "intake" || a.Needs.Severity != "red" {
		t.Fatalf("needs = %+v, want the host intake item as one red item", a.Needs)
	}
}

func TestAgendaBacklogGroups(t *testing.T) {
	now := time.Now().UTC()
	day := 24 * time.Hour
	todos := []*issue.Issue{
		{ID: "a1", Title: "Fix the  Login", Status: "todo", Priority: "p1", Created: now.Add(-time.Hour)},
		{ID: "a2", Title: "fix the login", Status: "todo", Priority: "p1", Created: now.Add(-2 * day)},
		{ID: "a3", Title: "flaky test", Status: "doing", Priority: "p0", Origin: "feedback:ci", Created: now.Add(-10 * day)},
		{ID: "a4", Title: "old idea", Status: "todo", Created: now.Add(-40 * day)},
		{ID: "a5", Title: "sprint story", Status: "todo", Priority: "p2", Sprint: 7, Created: now.Add(-50 * day)},
		{ID: "a6", Title: "finished", Status: "done", Created: now.Add(-60 * day)},
	}
	b := buildAgendaBacklog(todos, now)
	if b.Count != 4 {
		t.Fatalf("count = %d, want 4", b.Count)
	}
	if want := map[string]int{"person": 3, "feedback:ci": 1}; !reflect.DeepEqual(b.BySource, want) {
		t.Fatalf("by_source = %v, want %v", b.BySource, want)
	}
	if want := (agendaAges{Under7d: 2, D7To30d: 1, Over30d: 1}); b.ByAge != want {
		t.Fatalf("by_age = %+v, want %+v", b.ByAge, want)
	}
	if want := map[string]int{"p0": 1, "p1": 2, "none": 1}; !reflect.DeepEqual(b.ByPriority, want) {
		t.Fatalf("by_priority = %v, want %v", b.ByPriority, want)
	}
	if d := b.Grooming.Duplicates; len(d) != 1 || !reflect.DeepEqual(d[0].IDs, []string{"a1", "a2"}) {
		t.Fatalf("duplicates = %+v, want one group a1,a2", d)
	}
	if s := b.Grooming.Stale; s.Count != 1 || !reflect.DeepEqual(s.IDs, []string{"a4"}) {
		t.Fatalf("stale = %+v, want a4", s)
	}
}

// writeAgendaRequest files a waiting decision directly in the request store,
// with an argv and a working directory the agenda must never carry.
func writeAgendaRequest(t *testing.T, argv, cwd string) {
	t.Helper()
	now := time.Now().UTC()
	r := map[string]any{
		"schema_version": "test", "id": "agendareq1", "prompt": "p", "name": "n",
		"created": now.Add(-time.Hour), "expires": now.Add(24 * time.Hour), "kind": "approval",
		"requester": map[string]any{"cwd": cwd, "argv": []string{argv}},
		"approval": map[string]any{"token": "t", "source": "test", "argv": []string{argv},
			"need": map[string]any{"kind": "decision", "title": "Pick the release name", "urgency": "normal", "human": "person", "route": "owner"}},
	}
	b, _ := json.Marshal(r)
	dir := filepath.Join(os.Getenv("BASHY_ASK_DIR"), "agendareq1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "request.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAgendaCarriesNoRequestArgvOrCwd(t *testing.T) {
	agendaEnv(t)
	const argv, cwd = "secret-argv-marker", "secret-cwd-marker"
	writeAgendaRequest(t, argv, cwd)
	a, raw := runAgendaJSON(t)
	if a.Needs.Count != 1 || a.Needs.Items[0].Source != "request" || a.Needs.Severity != "amber" {
		t.Fatalf("needs = %+v, want the request as one amber item", a.Needs)
	}
	if strings.Contains(raw, argv) || strings.Contains(raw, cwd) {
		t.Fatalf("agenda JSON carries the request's argv or cwd:\n%s", raw)
	}
}

func TestAgendaWritesNothing(t *testing.T) {
	root, repo, bashyHome := agendaEnv(t)
	agendaAdd(t, todopkg.RepoStore(repo), "a repository chore", nil)
	host, _ := todopkg.UserStore("steward")
	agendaAdd(t, host, "a captured failure", func(it *issue.Issue) { it.Origin = "feedback:runtime" })
	writeAgendaRequest(t, "argv", "cwd")
	if err := os.MkdirAll(filepath.Join(bashyHome, "shape"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bashyHome, "shape", "proposals.jsonl"),
		[]byte(`{"at":"2026-12-01T00:00:00Z","action":"retire","subject":"old app","reason":"unused","by":"steward"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := saveWeaveQueue(filepath.Join(bashyHome, "sprint"), &weaveQueue{NextID: 2, Stories: []*weaveStory{{
		ID: 1, Title: "late sprint", Column: "doing", Created: now.Add(-48 * time.Hour),
		Boxes: []weaveStoryBox{{StartedAt: now.Add(-48 * time.Hour), Cutoff: now.Add(-time.Hour), Planned: 47 * time.Hour}},
	}}}); err != nil {
		t.Fatal(err)
	}

	snapshot := func() map[string][32]byte {
		m := map[string][32]byte{}
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, rerr := os.ReadFile(p)
			if rerr != nil {
				return rerr
			}
			m[p] = sha256.Sum256(b)
			return nil
		})
		return m
	}
	before := snapshot()
	a, _ := runAgendaJSON(t)
	if a.Needs.Count != 4 || len(a.Sprints) != 1 || !a.Sprints[0].Overdue {
		t.Fatalf("agenda = %+v, want request, intake, sprint and proposal waiting", a.Needs)
	}
	if after := snapshot(); !reflect.DeepEqual(before, after) {
		t.Fatalf("sprint agenda changed the stores:\nbefore %v\nafter  %v", before, after)
	}
}

// The text form is for a conversation: the worst ten items and a count of
// the rest, never the whole list.
func TestAgendaTextShowsTenAndCountsTheRest(t *testing.T) {
	now := time.Now().UTC()
	var in agendaInput
	for i := 0; i < 12; i++ {
		in.Needs = append(in.Needs, agendaNeed{ID: fmt.Sprintf("r%d", i), Kind: "decision",
			Title: fmt.Sprintf("decision %d", i), Urgency: "normal", State: "open", Created: now})
	}
	var out bytes.Buffer
	renderAgenda(&out, buildAgenda(in, now))
	text := out.String()
	if got := strings.Count(text, "  amber "); got != 10 {
		t.Fatalf("items shown = %d, want 10\n%s", got, text)
	}
	if !strings.Contains(text, "and 2 more: bashy sprint agenda --json") {
		t.Fatalf("no count of the rest:\n%s", text)
	}
}

// One event is one item: a feedback record and the triage request raised
// for it are counted once, as the request the person answers, and a runtime
// record keeps its red.
func TestAgendaCountsARecordAndItsRequestOnce(t *testing.T) {
	now := time.Now().UTC()
	a := buildAgenda(agendaInput{
		Needs: []agendaNeed{
			{ID: "r1", Kind: "triage", Title: "the widget crashed", Urgency: "normal", State: "open", Refs: []string{"todo:fb-1"}},
			{ID: "r2", Kind: "triage", Title: "a typo", Urgency: "normal", State: "open", Refs: []string{"todo:fb-2"}},
		},
		Todos: []*issue.Issue{
			{ID: "fb-1", Title: "the widget crashed", Status: todopkg.StatusTodo, Kind: "runtime", Origin: "feedback:service"},
			{ID: "fb-2", Title: "a typo", Status: todopkg.StatusTodo, Kind: "bug", Origin: "feedback:cli"},
			{ID: "fb-3", Title: "no request yet", Status: todopkg.StatusTodo, Kind: "bug", Origin: "feedback:cli"},
		},
	}, now)
	if a.Needs.Count != 3 {
		t.Fatalf("count = %d, want 3 (two answered through their request, one intake only): %+v", a.Needs.Count, a.Needs.Items)
	}
	if got := a.Needs.BySeverity; got != (agendaSeverities{Red: 1, Grey: 2}) {
		t.Fatalf("by_severity = %+v, want the runtime record's request red", got)
	}
}

// Sprint 996, story 3e618b65 (correction 3e618b652f5a): a new computer must
// not say "Needs you" about bashy's own errors. An automatic self-report
// (pkg/feedback/drain.go's fileLocal, Origin "feedback:feedback") carries
// issue.BashySourceLabel and is not a request to the person unless it is a
// runtime crash; a person or agent filing the same label on purpose (`bashy
// feedback request --source bashy-source`, Origin "feedback:bashy-source")
// still counts, next to such records, and so does a person's own wish and a
// runtime crash (even with the label).
func TestAgendaOwnSourceAutomaticRecordsDoNotCountAsNeeds(t *testing.T) {
	agendaEnv(t)
	// Isolate the actor bus.ResolveAuthoredActor resolves, like
	// TestRequestFilesTodoAndPrintsID does: an ambient agent-harness stamp
	// (BASHY_PRINCIPAL) must not decide who files these records.
	t.Setenv("USER", "agenda-tester")
	t.Setenv("BASHY_PRINCIPAL", "")
	t.Setenv("BASHY_INSTANCE", "")
	now := time.Now().UTC()

	// The automatic record, filed through the real path: Capture -> fileLocal.
	feedback.Capture(nil, "bashy app", nil, 1, "self-heal", "a stuck lock was retried")

	in, err := collectAgenda(now, false)
	if err != nil {
		t.Fatal(err)
	}
	onlyAutomatic := buildAgenda(in, now)
	if onlyAutomatic.Needs.Count != 0 {
		t.Fatalf("needs = %+v, want 0 for a self-heal record alone", onlyAutomatic.Needs)
	}

	// A bashy-source report filed on purpose (`bashy feedback request
	// --source bashy-source`, Origin "feedback:bashy-source") still counts.
	reqCmd := feedback.NewFeedbackCmd()
	reqCmd.SetOut(io.Discard)
	reqCmd.SetArgs([]string{"request", "--source", issue.BashySourceLabel, "a wish filed on purpose"})
	if err := reqCmd.Execute(); err != nil {
		t.Fatal(err)
	}

	in, err = collectAgenda(now, false)
	if err != nil {
		t.Fatal(err)
	}
	// A runtime crash still counts even with the label. issue.File normalizes
	// a filed "runtime" kind to kind "bug"/priority "p0" before it is ever
	// saved (pkg/issue/intake.go), so there is no real path from Capture to a
	// stored item whose Kind is literally "runtime" — this one case is a
	// literal record next to the two real-filed ones above.
	in.Todos = append(in.Todos, &issue.Issue{ID: "fb-crash", Title: "the widget crashed",
		Status: todopkg.StatusTodo, Kind: "runtime", Origin: "feedback:feedback",
		Labels: []string{issue.BashySourceLabel}, Created: now})
	withMore := buildAgenda(agendaInput{
		Needs: []agendaNeed{
			{ID: "r1", Kind: "decision", Title: "Pick the release name", Urgency: "normal", State: "open", Created: now},
		},
		Todos: in.Todos,
	}, now)
	if withMore.Needs.Count != 3 {
		t.Fatalf("needs = %+v, want 3 (the decision, the bashy-source wish and the crash; the self-heal record excluded)",
			withMore.Needs)
	}
	for _, it := range withMore.Needs.Items {
		if strings.Contains(it.Title, "stuck lock") {
			t.Fatalf("item %+v is an automatic self-report, want it excluded: %+v", it, withMore.Needs.Items)
		}
	}
}

func TestAgendaScansEachStoreOnce(t *testing.T) {
	root, repo, home := agendaEnv(t)
	shared := filepath.Join(root, "shared")
	local := agendaAdd(t, todopkg.RepoStore(repo), "in the checkout", func(it *issue.Issue) { it.Sprint = 1 })
	host, err := todopkg.UserStore("steward")
	if err != nil {
		t.Fatal(err)
	}
	personal := agendaAdd(t, host, "on this host", func(it *issue.Issue) { it.Sprint = 1 })
	first := agendaAdd(t, todopkg.RepoStore(shared), "first sprint", func(it *issue.Issue) { it.Sprint = 1 })
	last := agendaAdd(t, todopkg.RepoStore(shared), "last sprint", func(it *issue.Issue) { it.Sprint = 27 })
	agendaAdd(t, todopkg.RepoStore(shared), "not attached", nil)
	q := &weaveQueue{}
	for i := int64(1); i <= 27; i++ {
		q.Stories = append(q.Stories, &weaveStory{ID: i, Title: fmt.Sprint(i), Column: "backlog", StoryRoots: []string{shared}})
	}
	if err := saveWeaveQueue(filepath.Join(home, "sprint"), q); err != nil {
		t.Fatal(err)
	}
	scans := map[string]int{}
	in, err := collectAgendaWithList(time.Now().UTC(), false, func(st *issue.Store, status string) ([]*issue.Issue, error) {
		scans[st.Dir()]++
		return todopkg.List(st, status)
	})
	if err != nil {
		t.Fatal(err)
	}
	check := func(got []*issue.Issue, want ...*issue.Issue) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("got %d issues, want %d", len(got), len(want))
		}
		for i, it := range want {
			if got[i].ID != it.ID {
				t.Fatalf("issue %d = %q, want %q", i, got[i].Title, it.Title)
			}
		}
	}
	check(in.Todos, local, personal)
	if len(in.Sprints) != 27 {
		t.Fatalf("got %d sprints", len(in.Sprints))
	}
	check(in.Sprints[0].Stories, local, personal, first)
	for _, sp := range in.Sprints[1:26] {
		check(sp.Stories)
	}
	check(in.Sprints[26].Stories, last)
	for _, st := range []*issue.Store{todopkg.RepoStore(repo), host, todopkg.RepoStore(shared)} {
		if n := scans[st.Dir()]; n != 1 {
			t.Errorf("%s scanned %d times, want 1", st.Dir(), n)
		}
	}
}
