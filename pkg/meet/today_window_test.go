package meet

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
)

// Each fake window has an actual local process, but never an agent or a socket.
func TestWindowProcess(t *testing.T) {
	if os.Getenv("WINDOW_FIXTURE") == "hold" {
		time.Sleep(90 * time.Second)
	}
}

func windowFixture(t *testing.T) *[]room.Card {
	t.Helper()
	cards := todayFixture(t)
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	*cards = nil
	joined := time.Now().Add(-time.Hour)
	for i, tool := range []string{"codex", "muse", "claude", "claude", "claude", "codex", "agy", "muse"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestWindowProcess$")
		cmd.Env = append(os.Environ(), "WINDOW_FIXTURE=hold")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		start, ok := room.PIDStart(cmd.Process.Pid)
		if !ok {
			t.Fatal("missing process identity")
		}
		id := fmt.Sprintf("%s-%08x", tool, i)
		c := room.Card{ID: id, Tool: tool, Nick: id, Mode: "interactive", PID: cmd.Process.Pid, HolderStart: start, Joined: joined.Format(time.RFC3339), Cwd: "/private/garden", Principal: fmt.Sprintf("dhnt:agent/window%d", i), CtlSock: "fixture"}
		switch i {
		case 2:
			c.Nick = "Ada"
			c.Band = 5
			c.Model = "fictional-model"
		case 4, 5:
			c.Turn = &room.TurnStop{State: "limit", Reset: time.Now().Add(time.Hour), Reason: "raw-secret"}
		case 7:
			c.Mode = "weave"
		case 6:
			c.Turn = &room.TurnStop{State: "terminal", Reason: "raw-secret"}
		}
		claim := c
		claim.ID = fmt.Sprintf("instance:window%d", i)
		claim.Turn = nil
		claim.CtlSock = ""
		claim.Task = "private prompt"
		*cards = append(*cards, c, claim)
	}
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{
			{Number: 19, Open: true, Holder: (*cards)[0].ID, HolderInstance: "window0", Reviewer: (*cards)[2].ID, ReviewerSession: (*cards)[2].ID, ReviewerStart: (*cards)[2].HolderStart, Title: "Garden"},
			{Number: 21, LastWrite: map[string]time.Time{(*cards)[6].ID: joined.Add(time.Minute), (*cards)[4].ID: joined.Add(-time.Hour)}},
			{Number: 20, LastWrite: map[string]time.Time{(*cards)[7].ID: joined.Add(2 * time.Minute)}},
		}, nil
	}
	return cards
}

func TestTodayWindowSeats(t *testing.T) {
	cards := windowFixture(t)
	t.Setenv("BASHY_FLEET_DIR", t.TempDir())
	cat := fleet.New()
	if err := cat.SaveModel(fleet.Model{Name: "fictional-model", Display: "March"}); err != nil {
		t.Fatal(err)
	}
	// An unrelated registered agent may have the same name as the tool.
	if err := cat.SaveAgent(fleet.Agent{Name: "claude", Nick: "Unrelated", Tool: "claude", Model: "fictional-model"}); err != nil {
		t.Fatal(err)
	}
	// Simulate a privileged console able to see a different uid's process.
	owner := todayLocalOwner
	todayLocalOwner = func(c room.Card) bool { return c.ID != "foreign" && owner(c) }
	t.Cleanup(func() { todayLocalOwner = owner })
	extra := (*cards)[0]
	extra.ID = "foreign"
	*cards = append(*cards, extra)
	extra.Mode = "shell"
	extra.ID = "shell"
	*cards = append(*cards, extra)
	extra.Mode = "interactive"
	extra.ID = "shell:test"
	*cards = append(*cards, extra)
	extra.ID = "expired"
	extra.HolderStart = "old"
	*cards = append(*cards, extra)
	extra.ID = "remote"
	extra.PID = 0
	extra.HolderStart = ""
	*cards = append(*cards, extra)
	v, err := TodayView("owner")
	if err != nil {
		t.Fatal(err)
	}
	seats := v["seats"].([]TodaySeat)
	if len(seats) != 9 {
		t.Fatalf("expected assistant plus eight sessions, got %d", len(seats))
	}
	keys := map[string]bool{}
	running := 0
	for _, s := range seats[1:] {
		if keys[s.AgentKey] || s.AgentKey == "" {
			t.Fatal("duplicate conversation", s.ID)
		}
		keys[s.AgentKey] = true
		if s.CanReceiveNow() {
			running++
		}
		b, _ := json.Marshal(s)
		var data struct{ Context, Stopped string }
		if err := json.Unmarshal(b, &data); err != nil {
			t.Fatal(err)
		}
		if s.Name == s.card.ID || s.Nick == "" || s.Nick == s.card.ID || strings.Contains(string(b), "private") || strings.Contains(string(b), "raw-secret") {
			t.Fatal(string(b))
		}
		joined, _ := time.Parse(time.RFC3339, s.card.Joined)
		prefix := "started "
		if joined.Local().YearDay() != time.Now().YearDay() {
			prefix += "yesterday "
		}
		if !strings.HasSuffix(data.Context, prefix+joined.Local().Format("15:04")) {
			t.Fatal(string(b))
		}
		switch s.ID {
		case "manager:19", "supervisor:19":
			if !strings.Contains(data.Context, "Sprint 19") {
				t.Fatal(string(b))
			}
		case "session:claude-00000002":
			if !strings.Contains(s.Label, "Ada") || !strings.Contains(strings.ToLower(s.Label), "claude") || !strings.Contains(s.Label, "March") || !strings.Contains(s.Label, "L5") || !strings.Contains(data.Context, "garden") {
				t.Fatal(string(b))
			}
		case "session:claude-00000004", "session:codex-00000005":
			if s.Live || data.Stopped != "stopped: plan limit until "+s.card.Turn.Reset.Local().Format("15:04") {
				t.Fatal(string(b))
			}
		case "session:agy-00000006":
			if s.Live || data.Stopped != "stopped" {
				t.Fatal(string(b))
			}
		case "session:claude-00000003":
			if !strings.Contains(data.Context, "Sprint 20") || strings.Contains(s.Label, "March") || strings.Contains(s.Label, "Unrelated") {
				t.Fatal(string(b))
			}
		case "session:muse-00000007":
		default:
			t.Fatal("unexpected seat", s.ID)
		}
	}
	if running != 5 {
		t.Fatal(running)
	}
}

func TestTodayWindowMail(t *testing.T) {
	t.Setenv("BASHY_TODAY_REPLY_CLI", "/invalid; command")
	if !strings.Contains(todayMailCommands("test", true), "with bashy meet dm assistant inbox") {
		t.Fatal("accepted a shell command in place of a CLI path")
	}
	t.Setenv("BASHY_TODAY_REPLY_CLI", "")
	cards := windowFixture(t)
	role.SprintSeats = nil
	calls := 0
	todaySteer = func(c room.Card, from, line string) (chat.SteerReceipt, error) {
		calls++
		cli := "bashy"
		if calls == 2 {
			cli = "/trial/bin/bashy"
		}
		if !strings.Contains(line, "Answer with "+cli+" meet dm assistant reply ") ||
			!strings.Contains(line, "For updates use "+cli+" meet dm assistant say ") {
			t.Fatalf("missing reply or update instruction for %s", cli)
		}
		if from != "owner" || !strings.HasPrefix(line, "Owner mail for session:"+c.ID+". This is not approval.") || !strings.Contains(line, "reply "+c.ID+" --json") {
			t.Fatal(c.ID, from, line)
		}
		return chat.SteerReceipt{TurnStarted: true}, nil
	}
	send := TodaySend
	var key string
	for _, i := range []int{4, 6} {
		c := (*cards)[i]
		r, err := send(t.Context(), "owner", "session:"+c.ID, c.ID, "Hi")
		if err != nil || r.Status != "delivered" || r.AgentKey == "" || key == r.AgentKey {
			t.Fatal(r, err)
		}
		key = r.AgentKey
		t.Setenv("BASHY_TODAY_REPLY_CLI", "/trial/bin/bashy")
		send = TodayPhoneSend
	}
	first, other := (*cards)[4], (*cards)[6]
	for _, p := range []bus.ProvenCaller{{Session: other.ID, Start: other.HolderStart}, {Session: first.ID, Start: "expired"}} {
		if _, err := todayMail("owner", p, first.ID, "wrong"); err == nil {
			t.Fatal("misdirected reply")
		}
	}
	p := bus.ProvenCaller{Session: first.ID, Start: first.HolderStart}
	if inbox, err := todayMail("owner", p, "", ""); err != nil || len(inbox) != 1 || inbox[0].Today.ID != first.ID {
		t.Fatal(inbox, err)
	}
	// A session may take a sprint before replying and proof may come
	// from the instance claim rather than its terminal.
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{{Number: 20, Open: true, Holder: first.ID, HolderInstance: "window2"}}, nil
	}
	p.Session = (*cards)[5].ID
	if _, err := todayMail("owner", p, first.ID, "right"); err != nil {
		t.Fatal(err)
	}
	_, msgs, _, err := AssistantChatMessages("owner")
	if err != nil || len(msgs) != 3 || msgs[2].Text != "right" || msgs[2].Today.AgentKey != msgs[0].Today.AgentKey {
		t.Fatal(msgs, err)
	}
	for _, idx := range []int{8, 10, 12} {
		for _, send := range []func(context.Context, string, string, string, string) (TodayReceipt, error){TodaySend, TodayPhoneSend} {
			if _, err := send(t.Context(), "owner", "session:"+(*cards)[idx].ID, "stopped", "wait"); err == nil {
				t.Fatal("accepted stopped mail")
			}
		}
	}
	if calls != 2 {
		t.Fatal(calls)
	}
	t.Setenv("USER", "owner")
	dm, err := ensureRelayDM("assistant", "owner")
	if err != nil {
		t.Fatal(err)
	}
	ref := &TodayRef{ID: "pending", Seat: "session:" + other.ID, AgentKey: key}
	if err := AppendEvent(dm.room.ID, Event{Kind: "human", Speaker: dm.Human, To: ref.Seat, Text: "old launch", TS: nowFn(), Status: "inbox", Today: ref}); err != nil {
		t.Fatal(err)
	}
	if got := resumeTodayMail(other.ID); !strings.Contains(got, "old launch") {
		t.Fatal("missing resume", got)
	}
	replacement := (*cards)[14]
	replacement.ID = other.ID
	replacement.Mode = "interactive"
	*cards = []room.Card{replacement}
	if got := resumeTodayMail(other.ID); got != "" {
		t.Fatal("replacement got old mail", got)
	}
	if _, err := todayMail("owner", bus.ProvenCaller{Session: replacement.ID, Start: replacement.HolderStart}, other.ID, "late"); err == nil {
		t.Fatal("replacement answered")
	}
}

// One reviewer name can be pinned on two sprints to different terminals.
// They must remain distinct even though two roles on the same terminal merge.
func TestTodayWindowRoleKeys(t *testing.T) {
	cards := windowFixture(t)
	var pins []role.SprintSeat
	for i, index := range []int{4, 6, 4} {
		c := (*cards)[index]
		pins = append(pins, role.SprintSeat{Number: int64(i + 1), Open: true, Reviewer: "judge", ReviewerSession: c.ID, ReviewerStart: c.HolderStart})
	}
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) { return pins, nil }
	keys := func() map[string]string {
		t.Helper()
		rows, err := TodaySeats()
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]string{}
		for _, s := range rows {
			if strings.HasPrefix(s.ID, "supervisor:") {
				seen[s.ID] = s.AgentKey
			}
		}
		return seen
	}
	all := *cards
	*cards = nil
	for _, n := range []string{"1", "2"} {
		seat := "supervisor:" + n
		rec, err := TodaySend(t.Context(), "owner", seat, "pending"+n, "queued")
		if err != nil || rec.Status != "inbox" {
			t.Fatal(rec, err)
		}
	}
	*cards = all
	first := keys()
	view, err := TodayView("owner")
	if err != nil {
		t.Fatal(err)
	}
	msgs := view["messages"].([]map[string]any)
	if len(msgs) != 2 {
		t.Fatal(msgs)
	}
	for _, m := range msgs {
		if m["agent_key"] != first[m["seat"].(string)] {
			t.Errorf("queued role mail lost: %v", m)
		}
	}
	if len(first) != 3 || first["supervisor:1"] == first["supervisor:2"] || first["supervisor:1"] != first["supervisor:3"] {
		t.Fatal(first)
	}
	pins[0], pins[1] = pins[1], pins[0]
	if swapped := keys(); !maps.Equal(first, swapped) {
		t.Errorf("order changed conversations: %v -> %v", first, swapped)
	}
	*cards = (*cards)[6:]
	if remaining := keys(); remaining["supervisor:2"] != first["supervisor:2"] || remaining["supervisor:1"] == remaining["supervisor:2"] {
		t.Errorf("survivor took over another conversation: %v -> %v", first, remaining)
	}
}

// A link to a member finds its window, also while the window holds a role.
func TestTodayWindowMemberKey(t *testing.T) {
	cards := windowFixture(t)
	(*cards)[0].Member, (*cards)[6].Member = "tm-moss", "tm-reed" // the manager of 19, and a free window
	rows, err := TodaySeats()
	if err != nil {
		t.Fatal(err)
	}
	for member, id := range map[string]string{"tm-moss": (*cards)[0].ID, "tm-reed": (*cards)[6].ID} {
		key, found := team.ConversationKey(member), 0
		for _, s := range rows {
			if s.AgentKey != key && s.MemberKey != key {
				continue
			}
			found++
			if s.card.ID != id {
				t.Errorf("%s leads to %q", member, s.card.ID)
			}
		}
		if found == 0 {
			t.Errorf("no window of %s", member)
		}
	}
}

// A person must not have to ask for plain answers, or for an agent to look
// something up before it answers.
func TestTodayAgentsAreToldAPersonReads(t *testing.T) {
	// An override is the person's own act: the brief offers neither the flag
	// with a command nor a reason to give it.
	for _, never := range []string{"--override --reason", "--reason '", "owner asked in chat"} {
		if strings.Contains(assistantBrief, never) {
			t.Errorf("assistant brief contains %q", never)
		}
	}
	for name, c := range map[string]struct {
		text string
		want []string
	}{
		"mail":      {todayMailCommands("test", false), []string{"A person reads it", "plain words"}},
		"assistant": {assistantBrief, []string{"Never claim owner authority", "bashy sprint start N --owner", "bashy sprint stop N.", "bashy sprint instruct N --instruction", "Never add --override", "plain words", "Do not guess", "bashy kb search", "bashy mb send", "bashy form add", "bashy ui --surface=web", "bashy ask, never in this chat"}},
	} {
		for _, want := range c.want {
			if !strings.Contains(c.text, want) {
				t.Errorf("%s lacks %q", name, want)
			}
		}
	}
}

// The chat tells an agent at work from one that stopped without an answer.
func TestTodaySeatActive(t *testing.T) {
	cards := windowFixture(t)
	log := filepath.Join(t.TempDir(), "capture")
	if err := os.WriteFile(log, []byte("working"), 0o600); err != nil {
		t.Fatal(err)
	}
	id := (*cards)[2].ID
	(*cards)[2].LogPath = log
	for _, tc := range []struct {
		age  time.Duration
		want bool
	}{{0, true}, {time.Minute, false}} {
		at := time.Now().Add(-tc.age)
		if err := os.Chtimes(log, at, at); err != nil {
			t.Fatal(err)
		}
		view, err := TodayView("fixture")
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, s := range view["seats"].([]TodaySeat) {
			if s.card.ID == id {
				found = true
				if s.Active != tc.want {
					t.Errorf("last output %s ago: active = %t", tc.age, s.Active)
				}
			} else if s.Active {
				t.Errorf("%s is active without a capture", s.ID)
			}
		}
		if !found {
			t.Fatal("the window is missing")
		}
	}
}
