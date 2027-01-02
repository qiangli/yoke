// Copyright (c) 2027 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/board"
	"github.com/qiangli/yoke/pkg/team"
	todopkg "github.com/qiangli/yoke/pkg/todo"
	"github.com/qiangli/yoke/pkg/weave"
)

// showPrivateSecret stands in every text field of every private item of the
// store below. With "Show private" off it must be in no answer.
const showPrivateSecret = "ZEBRASECRET"

// showPrivateStore fills a real sprint store and two repositories' story
// stores through the commands a person uses:
//
//	#1 public   "Open demo sprint", marked --with-stories when it had two
//	     story  "Open story"                     public (marked with the sprint)
//	     story  "... hidden story"               marked private before that
//	     story  "... other repository story"     repository B, unmarked
//	     story  "... later story"                added after the mark, unmarked
//	#2 private  marked private, one story
//	#3 unknown  no mark, one story
//	a todo of no sprint
//
// The public card quotes the secret word in every free-text field it has.
type showPrivateStore struct {
	repoA, repoB string
	public       string   // the public story's id
	private      []string // ids of every story that is not public
	marked       string   // what `visibility 1 public --with-stories` printed
}

func newShowPrivateStore(t *testing.T) *showPrivateStore {
	t.Helper()
	home := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "BASHY_HOME"} {
		t.Setenv(key, home)
	}
	for _, key := range []string{"BASHY_ROOM_DIR", "BASHY_MEET_DIR", "BASHY_MB_DIR", "BASHY_SPRINT_DIR", "BASHY_COORD_DIR", "XDG_RUNTIME_DIR"} {
		t.Setenv(key, t.TempDir())
	}
	for _, key := range []string{"BASHY_PRINCIPAL", "BASHY_AGENT_ID", "BASHY_AGENT", "BASHY_INSTANCE_UUID", "BASHY_SESSION_CLAIM", "BASHY_SPRINT_LEASE_TOKEN", "WEAVE_CONDUCTOR"} {
		t.Setenv(key, "")
	}
	t.Setenv("BASHY_SPRINT_ENFORCE", "should")
	t.Setenv("BASHY_SPRINT_ANNOUNCE", "0")
	s := &showPrivateStore{repoA: filepath.Join(t.TempDir(), "open-repo"), repoB: filepath.Join(t.TempDir(), "closed-repo")}
	for _, root := range []string{s.repoA, s.repoB} {
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.CommandContext(t.Context(), "git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
			t.Fatalf("git init: %v: %s", err, out)
		}
	}
	t.Chdir(s.repoA)

	secret := showPrivateSecret
	s.sprint(t, "add", "Open demo sprint", "--primary-goal", "Show the pages with real work",
		"--epic", secret+" epic", "--spec", "docs/"+secret+"-plan.md", "--acceptance", secret+" acceptance")
	s.sprint(t, "add", secret+" private sprint", "--primary-goal", secret+" goal", "--epic", secret+" epic")
	s.sprint(t, "add", secret+" unmarked sprint", "--primary-goal", secret+" goal")
	s.sprint(t, "comment", "1", "-m", secret+" comment on the public card")
	s.sprint(t, "directive", "add", "1", secret+" directive on the public card", "--by", "owner")
	// The continuity note is written at a handoff; put one on the card as
	// that does.
	queue := filepath.Join(os.Getenv("BASHY_SPRINT_DIR"), "queue.json")
	raw, err := os.ReadFile(queue)
	if err != nil {
		t.Fatal(err)
	}
	var card map[string]any
	if err := json.Unmarshal(raw, &card); err != nil {
		t.Fatal(err)
	}
	card["stories"].([]any)[0].(map[string]any)["continuity"] = "STATE: " + secret + " continuity note"
	if raw, err = json.Marshal(card); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(queue, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	add := func(root, title string, args ...string) string {
		out := s.todo(t, root, append([]string{"add", title, "--note", title + " body " + home + "/notes.txt", "--json"}, args...)...)
		var got struct {
			ID     string `json:"id"`
			Result struct {
				ID string `json:"id"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("todo add: %v: %s", err, out)
		}
		if got.ID == "" {
			got.ID = got.Result.ID
		}
		if got.ID == "" {
			t.Fatalf("todo add gave no id: %s", out)
		}
		return got.ID
	}
	s.public = add(s.repoA, "Open story", "--sprint", "1")
	hidden := add(s.repoA, secret+" hidden story", "--sprint", "1")
	// Explicit private wins over --with-stories; the sprint's stories of this
	// moment are the two in repository A.
	s.sprint(t, "visibility", "1", "--story", hidden, "private")
	s.marked = s.sprint(t, "visibility", "1", "public", "--with-stories")
	s.private = []string{
		hidden,
		add(s.repoB, secret+" other repository story", "--sprint", "1"),
		add(s.repoA, secret+" later story", "--sprint", "1"),
		add(s.repoA, secret+" story of the private sprint", "--sprint", "2"),
		add(s.repoA, secret+" story of the unmarked sprint", "--sprint", "3"),
		add(s.repoA, secret+" todo of no sprint", "--no-sprint"),
	}

	s.sprint(t, "visibility", "2", "private")
	// A public mark does not lift a story out of a private sprint.
	s.sprint(t, "visibility", "2", "--story", s.private[3], "public")
	return s
}

func (s *showPrivateStore) sprint(t *testing.T, args ...string) string {
	t.Helper()
	cmd := weave.NewSprintCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("sprint %v: %v: %s", args, err, out.String())
	}
	return out.String()
}

func (s *showPrivateStore) todo(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := todopkg.NewTodoCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(append([]string{"--base-dir", root}, args...))
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("todo %v: %v: %s", args, err, out.String())
	}
	return out.String()
}

// serve collects the board from the store, as the console does, and returns
// the console.
func (s *showPrivateStore) serve(t *testing.T) http.Handler {
	t.Helper()
	orig := collectBoardFn
	t.Cleanup(func() { collectBoardFn = orig })
	collectBoardFn = func(ctx context.Context) (*board.Board, error) {
		return collectBoardFrom(ctx, []board.Source{board.NewSprintSource(), board.NewTodoSource()})
	}
	return newTestHandler(t, Options{})
}

// teamPublicTask is the text of a task for a public story.
const teamPublicTask = "Open story task text"

const showPrivatePeer = "127.0.0.1:50000"

// The one test of the switch's promise: a store with a private sprint, a
// private story in a public sprint, an unmarked sprint and the secret word in
// every text field; with the switch off the word is in no answer.
func TestShowPrivateOffLeavesNoPrivateWord(t *testing.T) {
	s := newShowPrivateStore(t)
	h := s.serve(t)
	home := os.Getenv("HOME")

	get := func(path string) (int, string) {
		w := do(h, "GET", path, showPrivatePeer, nil)
		return w.Code, w.Body.String()
	}
	clean := func(what, body string) {
		t.Helper()
		if strings.Contains(body, showPrivateSecret) {
			i := strings.Index(body, showPrivateSecret)
			t.Errorf("%s: the secret word is in the answer: …%s…", what, body[max(0, i-80):min(len(body), i+60)])
		}
		for _, id := range s.private {
			if strings.Contains(body, id) {
				t.Errorf("%s: the id of a private story (%s) is in the answer", what, id)
			}
		}
		if strings.Contains(body, home) || strings.Contains(body, s.repoA) {
			t.Errorf("%s: a path under the home folder or a checkout is in the answer", what)
		}
	}

	// Switch on (the default): the owner sees everything. This also proves
	// that the secret reaches the record, so its absence below means something.
	code, whole := get("/api/sprint?all=1")
	if code != http.StatusOK || !strings.Contains(whole, showPrivateSecret+" private sprint") ||
		!strings.Contains(whole, showPrivateSecret+" hidden story") || !strings.Contains(whole, showPrivateSecret+" continuity") {
		t.Fatalf("switch on: the whole board is not served (%d): %.400s", code, whole)
	}

	code, body := get("/api/sprint?all=1&facet=visitor")
	if code != http.StatusOK {
		t.Fatalf("switch off: %d %s", code, body)
	}
	clean("overview", body)
	var v struct {
		Facet       string `json:"facet"`
		SprintTotal int    `json:"sprint_total"`
		TodoTotal   int    `json:"todo_total"`
		Summary     struct {
			Todos, Sprints int
		} `json:"summary"`
		Sprints []struct {
			ID                        int64
			Title                     string
			StoryTotal                int `json:"story_total"`
			StoryOpen                 int `json:"story_open"`
			Continuity, Epic, SpecRef string
			StoryRoots                []string `json:"story_roots"`
		} `json:"sprints"`
		Todos  []struct{ ID, Title string } `json:"todos"`
		Rollup struct {
			ByState map[string]int `json:"by_state"`
		} `json:"rollup"`
		NeedsYou []json.RawMessage `json:"needs_you"`
	}
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatal(err)
	}
	if v.Facet != "visitor" {
		t.Error("the answer does not say it is the public view")
	}
	if len(v.Sprints) != 1 || v.Sprints[0].ID != 1 || v.Sprints[0].Title != "Open demo sprint" {
		t.Fatalf("switch off: want the one public sprint with its title, got %+v", v.Sprints)
	}
	if len(v.Todos) != 1 || v.Todos[0].ID != s.public || v.Todos[0].Title != "Open story" {
		t.Errorf("switch off: want the one public story, got %+v", v.Todos)
	}
	// Counts, totals and progress figures are figures of the public items.
	if v.SprintTotal != 1 || v.TodoTotal != 1 || v.Summary.Sprints != 1 || v.Summary.Todos != 1 {
		t.Errorf("totals count private items: sprint_total %d todo_total %d summary %+v", v.SprintTotal, v.TodoTotal, v.Summary)
	}
	if sp := v.Sprints[0]; sp.StoryTotal != 1 || sp.StoryOpen != 1 {
		t.Errorf("the public sprint's progress counts its private stories: total %d open %d", sp.StoryTotal, sp.StoryOpen)
	}
	n := 0
	for _, c := range v.Rollup.ByState {
		n += c
	}
	if n != 2 {
		t.Errorf("the rollup counts %d records, want 2 (one sprint, one story): %v", n, v.Rollup.ByState)
	}
	if len(v.NeedsYou) != 0 {
		t.Errorf("requests to the person are in the public view: %d", len(v.NeedsYou))
	}

	// Every panel, in full.
	var panels struct {
		Panels []struct{ ID string } `json:"panels"`
	}
	_ = json.Unmarshal([]byte(body), &panels)
	if len(panels.Panels) == 0 {
		t.Error("the public view has no panels")
	}
	for _, p := range panels.Panels {
		code, body := get("/api/sprint/panel/" + p.ID + "?facet=visitor&limit=2000")
		if code != http.StatusOK {
			t.Errorf("panel %s: %d", p.ID, code)
		}
		clean("panel "+p.ID, body)
	}
	_, wholePanels := get("/api/sprint?all=1")
	var all struct {
		Panels []struct{ ID string } `json:"panels"`
	}
	_ = json.Unmarshal([]byte(wholePanels), &all)
	for _, p := range all.Panels {
		_, body := get("/api/sprint/panel/" + p.ID + "?facet=visitor&limit=2000")
		clean("panel "+p.ID+" by its address", body)
	}

	// Detail by direct address: a private story answers exactly as one that
	// does not exist.
	code, body = get("/api/sprint/story/" + s.public + "?facet=visitor")
	if code != http.StatusOK || !strings.Contains(body, "Open story") {
		t.Errorf("the public story's detail: %d %s", code, body)
	}
	clean("public story detail", body)
	const nobody = "0123456789ab"
	missCode, miss := get("/api/sprint/story/" + nobody + "?facet=visitor")
	for _, id := range s.private {
		code, body := get("/api/sprint/story/" + id + "?facet=visitor")
		if code != missCode || body != strings.ReplaceAll(miss, nobody, id) {
			t.Errorf("private story %s answers %d %q, a missing one %d %q", id, code, body, missCode, miss)
		}
		if on, _ := get("/api/sprint/story/" + id); on != http.StatusOK {
			t.Errorf("switch on: story %s is not served (%d)", id, on)
		}
	}

	// Records with no public view answer as if they did not exist.
	for _, path := range []string{"/api/sprint/agenda", "/api/sprint/needs", "/api/sprint/runbooks", "/api/sprint/runbook/x",
		"/api/sprint/leaderboard", "/api/sprint/leaderboard/duty", "/api/sprint/leaderboard/duty/agent?name=x"} {
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		code, body := get(path + sep + "facet=visitor")
		if code != http.StatusNotFound {
			t.Errorf("%s with the switch off: %d, want 404", path, code)
		}
		clean(path, body)
	}

	// The live updates: the first event is the same public record.
	srv := httptest.NewServer(h)
	defer srv.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/sprint/stream?all=1&facet=visitor", nil)
	req.Host = "localhost"
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	rd := bufio.NewReaderSize(res.Body, 1<<20)
	var event string
	for {
		line, err := rd.ReadString('\n')
		if err != nil {
			t.Fatalf("stream: %v (status %d)", err, res.StatusCode)
		}
		if strings.HasPrefix(line, "data: ") {
			event = line
			break
		}
	}
	if !strings.Contains(event, "Open demo sprint") || !strings.Contains(event, `"facet":"visitor"`) {
		t.Errorf("the stream's snapshot is not the public record: %.300s", event)
	}
	clean("stream snapshot", event)
	cancel()

	// The command: one option, the same record.
	cmd := board.NewCommand([]board.Source{board.NewSprintSource(), board.NewTodoSource()})
	for _, args := range [][]string{{"--json", "--public-only"}, {"--public-only", "--expand", "all"}} {
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			t.Fatalf("board %v: %v: %s", args, err, out.String())
		}
		if !strings.Contains(out.String(), "Open demo sprint") {
			t.Errorf("board %v: the public sprint is missing: %.300s", args, out.String())
		}
		clean("board "+strings.Join(args, " "), out.String())
	}
}

// The mark is a record of its own: a program that rewrites the card whole,
// as an older bashy does, cannot lose it.
func TestShowPrivateMarkSurvivesCardRewrite(t *testing.T) {
	s := newShowPrivateStore(t)
	dir := os.Getenv("BASHY_SPRINT_DIR")
	before, err := os.ReadFile(filepath.Join(dir, "visibility.json"))
	if err != nil {
		t.Fatal(err)
	}
	card, err := os.ReadFile(filepath.Join(dir, "queue.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(card, []byte(`"public"`)) || bytes.Contains(card, []byte("visibility")) {
		t.Error("the mark is written on the card, where an older program would drop it")
	}
	// Another agent edits the card; then a program that knows only some of
	// the card's fields writes it back.
	s.sprint(t, "edit", "1", "--acceptance", "changed by another agent")
	s.sprint(t, "comment", "1", "-m", "a later comment")
	raw, _ := os.ReadFile(filepath.Join(dir, "queue.json"))
	var old struct {
		Stories []struct {
			ID     int64  `json:"id"`
			UUID   string `json:"uuid"`
			Title  string `json:"title"`
			Column string `json:"column"`
		} `json:"stories"`
		NextID int64 `json:"next_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &old); err != nil {
		t.Fatal(err)
	}
	rewritten, _ := json.Marshal(old)
	if err := os.WriteFile(filepath.Join(dir, "queue.json"), rewritten, 0o600); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "visibility.json"))
	if !bytes.Equal(before, after) {
		t.Errorf("the marks changed:\n%s\n%s", before, after)
	}
	marks, err := weave.LoadSprintVisibility()
	if err != nil {
		t.Fatal(err)
	}
	if !marks.SprintPublic(1, old.Stories[0].UUID) || marks.SprintPublic(2, old.Stories[1].UUID) || marks.SprintPublic(3, old.Stories[2].UUID) {
		t.Errorf("after the rewrite: #1 public %v, #2 public %v, #3 public %v",
			marks.SprintPublic(1, old.Stories[0].UUID), marks.SprintPublic(2, old.Stories[1].UUID), marks.SprintPublic(3, old.Stories[2].UUID))
	}
	// The number alone proves nothing: another card of the same number, or a
	// caller that does not know the card.
	if marks.SprintPublic(1, "") || marks.SprintPublic(1, "another-card") {
		t.Error("sprint #1 is public without its card's uuid")
	}
	// Setting a mark changes nothing else: the card is byte for byte as it was.
	s.sprint(t, "visibility", "3", "public")
	if now, _ := os.ReadFile(filepath.Join(dir, "queue.json")); !bytes.Equal(now, rewritten) {
		t.Error("sprint visibility wrote to the card")
	}
}

// The Team page's assignments with the switch off. Team shows ROLES IN
// SPRINTS, not tasks: a role of a public sprint stays, a role of a private
// or unmarked sprint is gone, and the text of a task is left out for a
// visitor whatever the task is, because the record does not say which story
// a task text belongs to. So an agent with a public and a private task in
// the SAME public sprint keeps its role there and neither text; the same
// agent's role in a private sprint is gone. A mark counts only for the card
// with its uuid.
func TestShowPrivateOffTeamAssignments(t *testing.T) {
	marks := &weave.SprintVisibility{Sprints: map[string]weave.SprintMark{
		"1": {Mark: weave.VisibilityPublic, UUID: "card-1"}, "2": {Mark: weave.VisibilityPrivate, UUID: "card-2"},
		"4": {Mark: weave.VisibilityPublic, UUID: "card-4-old"}}}
	uuids := map[int64]string{1: "card-1", 2: "card-2", 3: "card-3", 4: "card-4-new"}
	members := []teamMemberView{
		{Name: "ada", Sprint: 1, StopSprint: 1, Task: showPrivateSecret + " task", Todo: showPrivateSecret},
		{Name: "bo", Sprint: 2, StopSprint: 2, Task: showPrivateSecret, StopReason: showPrivateSecret, Window: showPrivateSecret},
		{Name: "cy", Sprint: 3, Progress: showPrivateSecret},
		{Name: "dee", Sprint: 4},
		// "fay" has a public and a private task in the same public sprint.
		{Name: "fay", Sprint: 1, Task: teamPublicTask, Todo: "aaaaaaaaaaaa"},
	}
	chain := []teamChainRow{
		{ReportLine: team.ReportLine{Role: "steward", Kind: "steward", Task: showPrivateSecret}},
		{ReportLine: team.ReportLine{Role: "conductor:1", Kind: "manager", Sprint: 1, SprintTitle: "Open demo sprint", Task: showPrivateSecret}},
		{ReportLine: team.ReportLine{Role: "conductor:2", Kind: "manager", Sprint: 2, SprintTitle: showPrivateSecret}},
		{ReportLine: team.ReportLine{Role: "conductor:3", Kind: "manager", Sprint: 3, SprintTitle: showPrivateSecret}},
		{ReportLine: team.ReportLine{Role: "conductor:4", Kind: "manager", Sprint: 4, SprintTitle: showPrivateSecret}},
		// One agent, "eve", works in the public sprint and in a private one.
		{ReportLine: team.ReportLine{Role: "worker:1", Kind: "worker", Sprint: 1, SprintTitle: "Open demo sprint", Member: "eve", Name: "eve", Task: showPrivateSecret}},
		{ReportLine: team.ReportLine{Role: "worker:2", Kind: "worker", Sprint: 2, SprintTitle: showPrivateSecret, Member: "eve", Name: "eve", Task: showPrivateSecret}},
		// One agent, "fay", has two tasks in the SAME public sprint: a public
		// story's and a private story's.
		{ReportLine: team.ReportLine{Role: "worker:1", Kind: "worker", Sprint: 1, SprintTitle: "Open demo sprint", Member: "fay", Name: "fay", Task: teamPublicTask}},
		{ReportLine: team.ReportLine{Role: "worker:1", Kind: "worker", Sprint: 1, SprintTitle: "Open demo sprint", Member: "fay", Name: "fay", Task: showPrivateSecret + " hidden story"}},
	}
	members, chain = publicTeam(members, chain, marks, uuids)
	raw, err := json.Marshal(map[string]any{"members": members, "chain": chain})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), showPrivateSecret) {
		t.Errorf("the secret word is in the team record: %s", raw)
	}
	// The narrowed claim: no task text at all, also not a public story's.
	if strings.Contains(string(raw), teamPublicTask) || strings.Contains(string(raw), `"task"`) || strings.Contains(string(raw), `"todo"`) {
		t.Errorf("task text is in the visitor's team record: %s", raw)
	}
	if len(members) != 5 || members[0].Sprint != 1 || members[1].Sprint != 0 || members[1].StopSprint != 0 || members[2].Sprint != 0 {
		t.Errorf("members: %+v", members)
	}
	if members[3].Sprint != 0 {
		t.Error("a mark made for another card of number 4 shows the new sprint 4")
	}
	if members[4].Name != "fay" || members[4].Sprint != 1 {
		t.Errorf("the member with mixed tasks in one public sprint lost its public sprint: %+v", members[4])
	}
	if len(chain) != 5 || chain[1].Sprint != 1 || chain[1].SprintTitle != "Open demo sprint" {
		t.Fatalf("chain: %+v", chain)
	}
	if chain[2].Member != "eve" || chain[2].Sprint != 1 {
		t.Errorf("the agent with a public and a private sprint lost its role in the public one: %+v", chain[2])
	}
	for _, row := range chain[3:] {
		if row.Member != "fay" || row.Sprint != 1 || row.SprintTitle != "Open demo sprint" || row.Task != "" {
			t.Errorf("mixed tasks in one public sprint: want the public sprint role without task text, got %+v", row)
		}
	}
}

// An unmarked story in a public sprint is absent, and --with-stories marks
// the stories of that moment only and prints them.
func TestShowPrivateUnmarkedStoryIsPrivate(t *testing.T) {
	s := newShowPrivateStore(t)
	if !strings.Contains(s.marked, s.public) || !strings.Contains(s.marked, "Open story") {
		t.Errorf("--with-stories did not print the story it marked: %s", s.marked)
	}
	if !strings.Contains(s.marked, s.private[0]+": stays private") {
		t.Errorf("--with-stories does not say that the story marked private stays private: %s", s.marked)
	}
	for _, id := range s.private[1:] {
		if strings.Contains(s.marked, id) {
			t.Errorf("--with-stories names story %s, which the sprint did not have then or does not own", id)
		}
	}
	marks, err := weave.LoadSprintVisibility()
	if err != nil {
		t.Fatal(err)
	}
	uuid := weave.SprintUUIDs()[1]
	if uuid == "" || !marks.SprintPublic(1, uuid) {
		t.Fatalf("sprint 1 is not public for its card %q", uuid)
	}
	if !marks.StoryPublic(s.public, 1, uuid) {
		t.Error("the story marked with the sprint is not public")
	}
	for i, id := range s.private {
		sprint := map[int]int64{3: 2, 4: 3, 5: 0}[i]
		if i < 3 {
			sprint = 1
		}
		if marks.StoryPublic(id, sprint, weave.SprintUUIDs()[sprint]) {
			t.Errorf("story %s of sprint %d is public", id, sprint)
		}
	}
	// A public sprint without --with-stories shows no story at all.
	s.sprint(t, "visibility", "3", "public")
	b, err := board.Collect(t.Context(), board.Options{All: true, Facet: board.FacetVisitor}, []board.Source{board.NewSprintSource(), board.NewTodoSource()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Sprints) != 2 || len(b.Todos) != 1 || b.Todos[0].ID != s.public {
		t.Errorf("want sprints 1 and 3 and the one marked story, got %d sprints, todos %+v", len(b.Sprints), b.Todos)
	}
}

// Facet names: no word and owner are the whole board; visitor, member and
// every unknown word are the visitor's. A narrowed request for a record
// without a visitor view answers 404, whatever the record.
func TestShowPrivateFacetNames(t *testing.T) {
	for word, want := range map[string]board.Facet{"": board.FacetOwner, "owner": board.FacetOwner, "visitor": board.FacetVisitor,
		"member": board.FacetVisitor, "account": board.FacetVisitor, "anonymous": board.FacetVisitor, "nobody-knows": board.FacetVisitor, "OWNER ": board.FacetOwner} {
		if got := board.ParseFacet(word); got != want {
			t.Errorf("facet %q: %s, want %s", word, got, want)
		}
	}
	s := newShowPrivateStore(t)
	h := s.serve(t)
	get := func(path string) (int, string) {
		w := do(h, "GET", path, showPrivatePeer, nil)
		return w.Code, w.Body.String()
	}
	_, visitor := get("/api/sprint?all=1&facet=visitor")
	for _, word := range []string{"member", "nobody-knows"} {
		code, body := get("/api/sprint?all=1&facet=" + word)
		if code != http.StatusOK || strings.Contains(body, showPrivateSecret) {
			t.Errorf("facet=%s: %d, or the secret word is in the answer", word, code)
		}
		if a, b := sameBut(visitor, body); a != b {
			t.Errorf("facet=%s does not answer like visitor:\n%s\n%s", word, a, b)
		}
	}
	if code, body := get("/api/sprint?all=1&facet=owner"); code != http.StatusOK || !strings.Contains(body, showPrivateSecret) {
		t.Errorf("facet=owner is not the whole board (%d)", code)
	}
	// The vendor and account strip, the needs, every other record: 404.
	for _, path := range []string{"/api/sprint/panel/quota", "/api/sprint/panel/sessions", "/api/sprint/panel/steward", "/api/sprint/panel/resources",
		"/api/accounts", "/api/sprint/needs", "/api/team/role?role=steward", "/api/anything-added-later"} {
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		code, body := get(path + sep + "facet=visitor")
		if code != http.StatusNotFound {
			t.Errorf("%s for a visitor: %d, want 404: %.200s", path, code, body)
		}
	}
	if w := do(h, "POST", "/api/team/action?facet=visitor", showPrivatePeer, nil); w.Code != http.StatusNotFound {
		t.Errorf("a write with the visitor facet: %d, want 404", w.Code)
	}
}

// sameBut compares two answers apart from when they were made and the facet
// word they repeat.
func sameBut(a, b string) (string, string) {
	norm := func(s string) string {
		var v any
		if json.Unmarshal([]byte(s), &v) != nil {
			return s
		}
		var walk func(any) any
		walk = func(x any) any {
			switch m := x.(type) {
			case map[string]any:
				for _, k := range []string{"generated_at", "age_seconds", "facet", "collected_at", "age"} {
					delete(m, k)
				}
				for k, val := range m {
					m[k] = walk(val)
				}
			case []any:
				for i := range m {
					m[i] = walk(m[i])
				}
			}
			return x
		}
		out, _ := json.Marshal(walk(v))
		return string(out)
	}
	return norm(a), norm(b)
}

// The filtered answer equals the answer of a store that holds only the
// public things: same sprints, stories, counts, panels and rows.
func TestShowPrivateEqualsPublicOnlyStore(t *testing.T) {
	s := newShowPrivateStore(t)
	h := s.serve(t)
	paths := []string{"/api/sprint?all=1", "/api/sprint/panel/sprints?limit=2000", "/api/sprint/panel/todo?limit=2000", "/api/sprint/story/" + s.public}
	filtered := map[string]string{}
	for _, p := range paths {
		filtered[p] = do(h, "GET", p+"&facet=visitor", showPrivatePeer, nil).Body.String()
		if strings.HasSuffix(p, s.public) {
			filtered[p] = do(h, "GET", p+"?facet=visitor", showPrivatePeer, nil).Body.String()
		}
	}
	// Take the private things out of the store itself: the cards of sprints
	// 2 and 3 and every story that is not public.
	for _, id := range s.private {
		root := s.repoA
		if id == s.private[1] {
			root = s.repoB
		}
		s.todo(t, root, "rm", id)
	}
	queue := filepath.Join(os.Getenv("BASHY_SPRINT_DIR"), "queue.json")
	raw, err := os.ReadFile(queue)
	if err != nil {
		t.Fatal(err)
	}
	var q map[string]any
	if err := json.Unmarshal(raw, &q); err != nil {
		t.Fatal(err)
	}
	q["stories"] = q["stories"].([]any)[:1]
	if raw, err = json.Marshal(q); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(queue, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	h = s.serve(t)
	for _, p := range paths {
		sep := "&"
		if strings.HasSuffix(p, s.public) {
			sep = "?"
		}
		got := do(h, "GET", p+sep+"facet=visitor", showPrivatePeer, nil).Body.String()
		if strings.Contains(got, showPrivateSecret) {
			t.Fatalf("%s: the store of public things still holds the secret word; the comparison would prove nothing", p)
		}
		if a, b := sameBut(filtered[p], got); a != b {
			t.Errorf("%s: the filtered answer differs from the answer of a store with only the public things:\nfiltered: %s\npublic store: %s", p, a, b)
		}
	}
}

// board runs `sprint board` over the store, as the command line does.
func (s *showPrivateStore) board(t *testing.T, args ...string) string {
	t.Helper()
	cmd := board.NewCommand([]board.Source{board.NewSprintSource(), board.NewTodoSource()})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("board %v: %v: %s", args, err, out.String())
	}
	return out.String()
}

// The owner's word list is one list: a word given to `sprint visibility
// --redact` leaves the command's text and JSON exactly as it leaves the
// page, also where it stands in the title of a public sprint. The owner's
// own output keeps it.
func TestShowPrivateRedactWordCommandAndPage(t *testing.T) {
	s := newShowPrivateStore(t)
	const word = "Quaggamill"
	s.sprint(t, "add", word+" launch", "--primary-goal", "Show a made-up name")
	s.sprint(t, "visibility", "4", "public")
	s.sprint(t, "visibility", "--redact", word)
	h := s.serve(t)

	page := do(h, "GET", "/api/sprint?all=1&facet=visitor", showPrivatePeer, nil).Body.String()
	for what, out := range map[string]string{
		"page":                       page,
		"board --public-only":        s.board(t, "--public-only", "--expand", "all"),
		"board --public-only --json": s.board(t, "--public-only", "--json"),
	} {
		if strings.Contains(strings.ToLower(out), strings.ToLower(word)) {
			t.Errorf("%s: the word the owner listed is in the public answer", what)
		}
		if !strings.Contains(out, "[hidden] launch") {
			t.Errorf("%s: the public sprint's title is not shown with the word left out: %.300s", what, out)
		}
	}
	for what, out := range map[string]string{
		"page":         do(h, "GET", "/api/sprint?all=1", showPrivatePeer, nil).Body.String(),
		"board":        s.board(t, "--expand", "all"),
		"board --json": s.board(t, "--json"),
	} {
		if !strings.Contains(out, word+" launch") {
			t.Errorf("owner's %s: the title lost the word: %.300s", what, out)
		}
	}
}

// A public sprint that is done and awaits the owner's test: the owner's
// "Sprints awaiting your test" panel quotes its acceptance text and the
// commits of its delivery. The visitor's view has no such panel, by its
// address and in the command's expanded output as well.
func TestShowPrivateOffHasNoReadyPanel(t *testing.T) {
	s := newShowPrivateStore(t)
	t.Setenv("BASHY_SRC_COMMIT", "unknown")
	const commit = "5ec4e7c0"
	queue := filepath.Join(os.Getenv("BASHY_SPRINT_DIR"), "queue.json")
	raw, err := os.ReadFile(queue)
	if err != nil {
		t.Fatal(err)
	}
	var store map[string]any
	if err := json.Unmarshal(raw, &store); err != nil {
		t.Fatal(err)
	}
	card := store["stories"].([]any)[0].(map[string]any)
	card["column"] = "done"
	thread, _ := card["thread"].([]any)
	card["thread"] = append(thread, map[string]any{"kind": "decision", "author": "reviewer",
		"body": "reviewer accepted story abc12345: commit " + commit})
	if raw, err = json.Marshal(store); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(queue, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	h := s.serve(t)
	get := func(path string) (int, string) {
		w := do(h, "GET", path, showPrivatePeer, nil)
		return w.Code, w.Body.String()
	}
	acceptance := showPrivateSecret + " acceptance"

	// The owner has the panel with the text: the absence below means something.
	if code, body := get("/api/sprint/panel/ready?limit=2000"); code != http.StatusOK || !strings.Contains(body, acceptance) || !strings.Contains(body, commit) {
		t.Fatalf("owner: the done public sprint is not awaiting a test with its acceptance text (%d): %.400s", code, body)
	}
	if out := s.board(t, "--expand", "ready"); !strings.Contains(out, acceptance) {
		t.Fatalf("owner's board --expand ready has no acceptance text: %.400s", out)
	}

	absent := func(what, body string) {
		t.Helper()
		for _, w := range []string{showPrivateSecret, commit, "awaiting your test"} {
			if strings.Contains(body, w) {
				t.Errorf("%s: %q is in the visitor's view", what, w)
			}
		}
	}
	code, body := get("/api/sprint?all=1&facet=visitor")
	if code != http.StatusOK || !strings.Contains(body, "Open demo sprint") {
		t.Fatalf("visitor: the done public sprint is not shown (%d): %.300s", code, body)
	}
	absent("overview", body)
	var v struct {
		Panels []struct{ ID string } `json:"panels"`
	}
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatal(err)
	}
	for _, p := range v.Panels {
		if p.ID == "ready" {
			t.Error("the visitor's view has the ready panel")
		}
	}
	missCode, miss := get("/api/sprint/panel/no-such-panel?facet=visitor&limit=2000")
	code, body = get("/api/sprint/panel/ready?facet=visitor&limit=2000")
	if code != missCode || body != strings.ReplaceAll(miss, "no-such-panel", "ready") {
		t.Errorf("the ready panel by its address answers %d %q, a panel that does not exist %d %q", code, body, missCode, miss)
	}
	absent("panel by its address", body)
	for _, args := range [][]string{{"--public-only", "--expand", "ready"}, {"--public-only", "--expand", "all"}, {"--public-only", "--json", "--expand", "ready"}} {
		out := s.board(t, args...)
		// A collapsed panel prints its count, an open one the title.
		if !strings.Contains(out, "Open demo sprint") && !strings.Contains(out, "Sprints — 1 total") {
			t.Errorf("board %v: the public sprint is missing: %.300s", args, out)
		}
		absent("board "+strings.Join(args, " "), out)
	}
}
