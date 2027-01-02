// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package meet

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
)

// conversationFixture writes two groups of the same people, a closed group,
// another person's group and direct history, and the owner's own direct
// history with two agents, one of them gone.
func conversationFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("BASHY_MEET_DIR", dir)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BASHY_HOME", t.TempDir())
	oldSeats, oldProve := conversationSeats, proveConversationCaller
	t.Cleanup(func() { conversationSeats, proveConversationCaller = oldSeats, oldProve })
	conversationSeats = func() ([]TodaySeat, error) {
		return []TodaySeat{{ID: "assistant", AgentKey: "key-ada"}, {ID: "manager:11", AgentKey: "key-biba"}}, nil
	}
	base := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return base.Add(time.Duration(m) * time.Minute) }
	save := func(st *State, events ...Event) {
		t.Helper()
		if err := st.save(); err != nil {
			t.Fatal(err)
		}
		for _, e := range events {
			if err := appendEvent(st.ID, e); err != nil {
				t.Fatal(err)
			}
		}
	}
	group := func(id, human, status string, created time.Time) *State {
		return &State{ID: id, Topic: "Ada and Biba", Participants: []string{"ada", "biba", "cai"},
			ChatTo: []string{"ada", "biba"}, ChatCc: []string{"cai"}, Human: human, Initiator: human,
			Status: status, Created: created}
	}
	save(group("g-release", "owner", "open", at(0)),
		Event{Speaker: "owner", Kind: "human", To: "ada", Text: "Which   release goes out first, the phone one or the desktop one with the new sign-in?", TS: at(1)},
		Event{Speaker: "ada", Kind: "turn", Text: "Desktop first.", TS: at(30)})
	save(group("g-budget", "owner", "open", at(2)),
		Event{Speaker: "owner", Kind: "human", To: "ada", Text: "Who reviews the budget?", TS: at(3)},
		Event{Speaker: "biba", Kind: "turn", Text: "Biba does.", TS: at(10)})
	save(group("g-old", "owner", "closed", at(-60)),
		Event{Speaker: "owner", Kind: "human", Text: "Old plan", TS: at(-59)})
	save(group("g-names", "owner", "open", at(-90)))
	save(group("g-other", "mallory", "open", at(40)),
		Event{Speaker: "mallory", Kind: "human", Text: "OTHER_PERSON_GROUP", TS: at(41)})
	dm := func(human string) *State {
		return &State{ID: "dm-" + human + "-assistant", Name: "dm-" + human + "-assistant", Permanent: true,
			DMRole: "assistant", Human: human, Initiator: human, Status: "open", Created: at(-120)}
	}
	save(dm("owner"),
		Event{Speaker: "owner", Kind: "human", Text: "PRIVATE ask Ada about the plan", TS: at(5), Today: &TodayRef{ID: "1", Seat: "assistant", AgentKey: "key-ada"}},
		Event{Speaker: "Ada", Kind: "turn", Text: "PRIVATE Ada answer", TS: at(20), Today: &TodayRef{ID: "1", Seat: "assistant", AgentKey: "key-ada"}},
		Event{Speaker: "owner", Kind: "human", Text: "PRIVATE note to Dora", TS: at(-30), Today: &TodayRef{ID: "2", Seat: "member:dora", AgentKey: "key-dora"}},
		Event{Speaker: "Dora", Kind: "turn", Text: "PRIVATE Dora answer", TS: at(-29), Today: &TodayRef{ID: "2", Seat: "member:dora", AgentKey: "key-dora"}})
	save(dm("mallory"),
		Event{Speaker: "mallory", Kind: "human", Text: "OTHER_PERSON_DIRECT", TS: at(50), Today: &TodayRef{ID: "1", Seat: "assistant", AgentKey: "key-ada"}})
	return dir
}

// A-263: one record per conversation, newest first, stable distinct IDs,
// short first question as title, names as fallback, closed state.
func TestConversationList(t *testing.T) {
	conversationFixture(t)
	list, err := Conversations("owner")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, c := range list {
		ids = append(ids, c.ID)
	}
	want := "group:g-release,direct:key-ada,group:g-budget,direct:key-dora,group:g-old,group:g-names"
	if strings.Join(ids, ",") != want {
		t.Fatalf("order/ids = %v, want %s", ids, want)
	}
	byID := map[string]Conversation{}
	for _, c := range list {
		byID[c.ID] = c
	}
	rel := byID["group:g-release"]
	if rel.Title != "Which release goes out first, the phone one or the desktop…" || rel.Kind != "group" || rel.Room != "g-release" ||
		strings.Join(rel.Recipients, ",") != "ada,biba" || strings.Join(rel.Cc, ",") != "cai" || rel.Closed ||
		!rel.LastActivity.Equal(time.Date(2027, 1, 1, 9, 30, 0, 0, time.UTC)) {
		t.Fatalf("release group = %+v", rel)
	}
	if b := byID["group:g-budget"]; b.Title != "Who reviews the budget?" || b.Title == rel.Title {
		t.Fatalf("two groups of the same people are not told apart: %+v", b)
	}
	if n := byID["group:g-names"]; n.Title != "ada, biba · Cc cai" {
		t.Fatalf("names fallback = %q", n.Title)
	}
	if !byID["group:g-old"].Closed {
		t.Fatal("closed group is not marked closed")
	}
	ada, dora := byID["direct:key-ada"], byID["direct:key-dora"]
	if ada.Kind != "direct" || ada.AgentKey != "key-ada" || ada.Seat != "assistant" || ada.Title != "PRIVATE ask Ada about the plan" ||
		strings.Join(ada.Recipients, ",") != "Ada" || ada.Closed || ada.Room != "" {
		t.Fatalf("direct ada = %+v", ada)
	}
	if !dora.Closed || dora.Seat != "member:dora" {
		t.Fatalf("an agent that is gone ends its direct chat: %+v", dora)
	}
	raw, _ := json.Marshal(list)
	for _, leak := range []string{"OTHER_PERSON", "PRIVATE Ada answer", "PRIVATE Dora answer"} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("record carries %s: %s", leak, raw)
		}
	}
	// The same record a second time: IDs are stable.
	again, _ := Conversations("owner")
	if len(again) != len(list) || again[0].ID != list[0].ID {
		t.Fatal("list is not stable")
	}
	// Another person sees only their own.
	other, _ := Conversations("mallory")
	if len(other) != 2 || other[0].ID != "direct:key-ada" || other[1].ID != "group:g-other" {
		t.Fatalf("mallory = %+v", other)
	}
}

// A-264 (command side) and A-265 (rename): only the owner at their own
// terminal lists or renames; a title is local, survives, and changes no
// message, order or ID; an ID that is not the owner's grants nothing.
func TestConversationOwnerOnlyAndRename(t *testing.T) {
	dir := conversationFixture(t)
	t.Setenv("USER", "owner")
	run := func(args ...string) (string, error) {
		cmd := newConversationsCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return out.String(), err
	}
	proveConversationCaller = func() (bus.ProvenCaller, error) {
		return bus.ProvenCaller{Session: "ada-launch", Names: []string{"ada"}}, nil
	}
	for _, args := range [][]string{{"--json"}, {"rename", "group:g-budget", "Stolen"}} {
		if out, err := run(args...); !errors.Is(err, ErrConversationOwner) || strings.Contains(out, "g-budget") {
			t.Fatalf("agent caller %v got %q, %v", args, out, err)
		}
	}
	proveConversationCaller = func() (bus.ProvenCaller, error) { return bus.ProvenCaller{}, errors.New("unproven") }
	if _, err := run("--json"); !errors.Is(err, ErrConversationOwner) {
		t.Fatal("unproven caller listed")
	}
	proveConversationCaller = func() (bus.ProvenCaller, error) { return bus.ProvenCaller{Person: true}, nil }
	before, err := os.ReadFile(filepath.Join(dir, "g-budget", "transcript.jsonl"))
	if err != nil {
		matches, _ := filepath.Glob(filepath.Join(dir, "g-budget", "*"))
		t.Fatal(err, matches)
	}
	out, err := run("--json")
	if err != nil {
		t.Fatal(err)
	}
	var listed struct{ Conversations []Conversation }
	if err := json.Unmarshal([]byte(out), &listed); err != nil || len(listed.Conversations) != 6 {
		t.Fatalf("%v %s", err, out)
	}
	if _, err := run("rename", "group:g-budget", "Budget", "<b>review</b>"); err != nil {
		t.Fatal(err)
	}
	if _, err := RenameConversation("owner", "group:g-other", "mine now"); !errors.Is(err, ErrNoConversation) {
		t.Fatalf("renamed another person's conversation: %v", err)
	}
	if _, err := RenameConversation("owner", "direct:nobody", "x"); !errors.Is(err, ErrNoConversation) {
		t.Fatalf("renamed an unknown ID: %v", err)
	}
	after, _ := Conversations("owner")
	var ids []string
	for _, c := range after {
		ids = append(ids, c.ID)
		if c.ID == "group:g-budget" && (c.Title != "Budget <b>review</b>" || !c.Renamed || c.AutoTitle != "Who reviews the budget?") {
			t.Fatalf("renamed = %+v", c)
		}
	}
	for i, c := range listed.Conversations {
		if ids[i] != c.ID {
			t.Fatalf("rename changed the order: %v", ids)
		}
	}
	now, _ := os.ReadFile(filepath.Join(dir, "g-budget", "transcript.jsonl"))
	if !bytes.Equal(before, now) {
		t.Fatal("rename rewrote messages")
	}
	if other, _ := Conversations("mallory"); other[1].Title != "OTHER_PERSON_GROUP" {
		t.Fatalf("a title leaked to another person: %+v", other[1])
	}
	info, err := os.Stat(filepath.Join(dir, "conversation-titles.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("titles file: %v %v", info, err)
	}
	// An empty title restores the automatic one.
	if c, err := RenameConversation("owner", "group:g-budget", " "); err != nil || c.Title != "Who reviews the budget?" || c.Renamed {
		t.Fatalf("reset = %+v %v", c, err)
	}
	if _, err := RenameConversation("owner", "group:g-budget", strings.Repeat("x", 81)); err == nil {
		t.Fatal("overlong title accepted")
	}
}

func TestDirectConversationMessages(t *testing.T) {
	conversationFixture(t)
	c, msgs, err := DirectConversationMessages("owner", "direct:key-dora")
	if err != nil || !c.Closed || len(msgs) != 2 || msgs[0].Role != "owner" || msgs[0].Text != "PRIVATE note to Dora" || msgs[1].Speaker != "Dora" {
		t.Fatalf("%+v %+v %v", c, msgs, err)
	}
	if _, _, err := DirectConversationMessages("mallory", "direct:key-dora"); !errors.Is(err, ErrNoConversation) {
		t.Fatalf("another person read a direct chat: %v", err)
	}
	if _, msgs, err := DirectConversationMessages("owner", "group:g-budget"); err != nil || msgs != nil {
		t.Fatalf("group read through direct history: %v %v", msgs, err)
	}
}

// A null or unreadable title record is never a panic and never overwritten;
// the error names the file and how to repair it.
func TestConversationTitlesBrokenRecord(t *testing.T) {
	conversationFixture(t)
	path, err := conversationTitlesPath()
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"null", `{"owner": null}`, "{not json"} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("%s: panic %v", body, r)
				}
			}()
			_, err = RenameConversation("owner", "group:g-budget", "Budget")
		}()
		if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "remove") {
			t.Fatalf("%s: error %v, want the path and how to repair it", body, err)
		}
		if got, _ := os.ReadFile(path); string(got) != body {
			t.Fatalf("%s: record overwritten with %q", body, got)
		}
	}
}

// 8c3ab167de1b part 1: something new from another speaker since the owner
// last opened a conversation makes it unread; opening it (on any device:
// the mark is kept here) ends that; the owner's own last line is not new; a
// mark never moves back and another person's ID marks nothing.
func TestConversationUnread(t *testing.T) {
	conversationFixture(t)
	unread := func() string {
		t.Helper()
		list, err := Conversations("owner")
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, c := range list {
			if c.Unread {
				out = append(out, c.ID)
			}
		}
		return strings.Join(out, ",")
	}
	// g-old and g-names end with the owner's own line or have none.
	if got := unread(); got != "group:g-release,direct:key-ada,group:g-budget,direct:key-dora" {
		t.Fatalf("unread = %q", got)
	}
	for _, id := range []string{"group:g-release", "direct:key-ada"} {
		if c, err := MarkConversationRead("owner", id); err != nil || c.Unread {
			t.Fatalf("mark %s: %+v %v", id, c, err)
		}
	}
	if got := unread(); got != "group:g-budget,direct:key-dora" {
		t.Fatalf("after opening = %q", got)
	}
	// A new answer makes it bold again; the owner's own line does not.
	if err := appendEvent("g-release", Event{Speaker: "biba", Kind: "turn", Text: "Agreed.", TS: time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	if err := appendEvent("g-budget", Event{Speaker: "owner", Kind: "human", Text: "Thanks", TS: time.Date(2027, 1, 1, 10, 1, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	if got := unread(); got != "group:g-release,direct:key-dora" {
		t.Fatalf("after new lines = %q", got)
	}
	// Another person's conversation or an unknown ID marks nothing.
	if _, err := MarkConversationRead("owner", "group:g-other"); !errors.Is(err, ErrNoConversation) {
		t.Fatalf("foreign mark = %v", err)
	}
	if _, err := MarkConversationRead("mallory", "group:g-release"); !errors.Is(err, ErrNoConversation) {
		t.Fatalf("mallory marks the owner's group: %v", err)
	}
	if got := unread(); got != "group:g-release,direct:key-dora" {
		t.Fatalf("a foreign mark changed the owner's: %q", got)
	}
	path, _ := conversationMarksPath()
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("marks file: %v %v", fi, err)
	}
}
