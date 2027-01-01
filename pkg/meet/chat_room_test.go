package meet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/fleet/fleettest"
	"github.com/spf13/cobra"
)

// The local chat room of today-chat's first cut (INTERFACE.md, contract
// A-235 through A-243): a To/Cc roster fixed at creation, in which only the
// distinct names of the To line answer a person's message; a Cc name only
// reads; an agent's reply addresses and wakes nobody; the transcript starts
// empty and turns are built from it alone, never from a 1:1 chat.

// chatRoomEnv isolates the room store the way newRoom does, for the chat-room
// surface: fixture human "qiangli", the test ring as the team, and a live-room
// registry the tests can claim seats in.
func chatRoomEnv(t *testing.T) {
	t.Helper()
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_CAPABILITY_DIR", t.TempDir())
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	fleettest.Ring(t)
	t.Setenv("USER", "qiangli")
	t.Setenv("BASHY_PRINCIPAL", "")
	old := nowFn
	nowFn = fixedNow
	t.Cleanup(func() { nowFn = old })
}

// createChatRoomForTest opens a chat room through the page's route and decodes
// the State it answers with.
func createChatRoomForTest(t *testing.T, srv *httptest.Server, topic string, to, cc []string) State {
	t.Helper()
	body := map[string]any{"chat_to": to}
	if topic != "" {
		body["topic"] = topic
	}
	if len(cc) > 0 {
		body["chat_cc"] = cc
	}
	resp, raw := doJSON(t, srv, "POST", "/api/rooms", body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create chat room: status %d (%s)", resp.StatusCode, raw)
	}
	var st State
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatalf("a created chat room must answer with its State: %v (%s)", err, raw)
	}
	return st
}

// refuseChatRoomForTest posts a chat-room create the server must refuse and
// returns the error it answered with.
func refuseChatRoomForTest(t *testing.T, srv *httptest.Server, body map[string]any) string {
	t.Helper()
	resp, raw := doJSON(t, srv, "POST", "/api/rooms", body)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("refused create: status %d (%s), want 400", resp.StatusCode, raw)
	}
	return apiErrorOf(t, raw)
}

// A-238: a new room starts with an empty transcript — no line of any 1:1 chat
// and no line of any other room is copied into it. The roster is exactly To
// plus Cc and the human; the same composition reuses the open room, a new
// composition never does, and a roster verb cannot change a fixed roster.
func TestRoomCreatedWithEmptyTranscript(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)

	// A 1:1 chat with a private line exists before the room is opened.
	dm, err := dmRoomFor("codex", "qiangli")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := record(dm, "human", "qiangli", "human", "the private codeword is sapphire"); err != nil {
		t.Fatal(err)
	}
	srv := serveTest(t)

	st := createChatRoomForTest(t, srv, "Check this", []string{"codex", "claude"}, []string{"claude-fable5"})
	if st.Human != "qiangli" {
		t.Errorf("human = %q, want the caller qiangli", st.Human)
	}
	if got := strings.Join(st.Participants, ","); got != "codex,claude,claude-fable5" {
		t.Errorf("participants = %q, want exactly the To and Cc names plus nobody else", got)
	}
	if st.Status != "open" {
		t.Errorf("status = %q, want open", st.Status)
	}
	events, err := readTranscript(st.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 0 {
		t.Fatalf("a new chat room must start with an empty transcript, got %+v", events)
	}

	// The same composition reuses the open room, so a follow-up continues it.
	again := createChatRoomForTest(t, srv, "Check this", []string{"codex", "claude"}, []string{"claude-fable5"})
	if again.ID != st.ID {
		t.Errorf("the same To/Cc composition must reuse the open room: %q vs %q", again.ID, st.ID)
	}
	// A new composition never reuses the old room (its own topic, so the two
	// sessions get distinct ids under the deterministic test clock).
	fresh := createChatRoomForTest(t, srv, "Another roster", []string{"codex", "claude"}, nil)
	if fresh.ID == st.ID {
		t.Errorf("a new composition must open a new room, not reuse %q", st.ID)
	}

	// The roster is fixed: invite is refused on a chat room.
	resp, raw := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/invite", map[string]string{"agent": "opencode"})
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("invite into a chat room = %d (%s), want 409 — the roster is fixed", resp.StatusCode, raw)
	}
	if err := Kick(st.ID, "qiangli", "codex"); err == nil {
		t.Error("kick on a chat room must be refused — the roster is fixed")
	}

	// One To and no Cc is a direct chat, not a room.
	if msg := refuseChatRoomForTest(t, srv, map[string]any{"chat_to": []string{"codex"}}); !strings.Contains(msg, "direct chat") {
		t.Errorf("single-To refusal = %q, want it to name the direct chat", msg)
	}
	// A name in both lines is an overlap, not a reader.
	if msg := refuseChatRoomForTest(t, srv, map[string]any{"chat_to": []string{"codex", "claude"}, "chat_cc": []string{"codex"}}); !strings.Contains(msg, "both To and Cc") {
		t.Errorf("overlap refusal = %q, want it to name the overlap", msg)
	}
	// A nonmember is refused by the team records.
	if msg := refuseChatRoomForTest(t, srv, map[string]any{"chat_to": []string{"definitely-not-an-agent-xyz"}}); !strings.Contains(msg, "not a registered agent") {
		t.Errorf("nonmember refusal = %q", msg)
	}
	// Cc alone names no addressee.
	if msg := refuseChatRoomForTest(t, srv, map[string]any{"chat_cc": []string{"claude-fable5"}}); !strings.Contains(msg, "at least one To") {
		t.Errorf("To-less refusal = %q", msg)
	}
}

// A-238: the room routes keep hiding and 404-ing direct chats — the private
// assistant chat is absent from the list and answers 404 on the room routes —
// and a chat room's transcript never carries a 1:1 line.
func TestRoomRoutesHideDirectChats(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)

	roleDM, err := EnsurePermanentRoom(roleDMRoomName("qiangli", "assistant"), CreateOptions{
		Topic: "DM with assistant", Human: "qiangli", Initiator: "qiangli",
		NoSecretary: true, dmRole: "assistant",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := record(roleDM, "human", "qiangli", "human", "assistant dm private line"); err != nil {
		t.Fatal(err)
	}
	dm, err := dmRoomFor("codex", "qiangli")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := record(dm, "human", "qiangli", "human", "plain dm private line"); err != nil {
		t.Fatal(err)
	}
	srv := serveTest(t)

	st := createChatRoomForTest(t, srv, "", []string{"codex", "claude"}, []string{"claude-fable5"})

	resp, raw := doJSON(t, srv, "GET", "/api/rooms", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("room list: %d (%s)", resp.StatusCode, raw)
	}
	var rooms []RoomSummary
	if err := json.Unmarshal(raw, &rooms); err != nil {
		t.Fatal(err)
	}
	var listed bool
	for _, r := range rooms {
		if r.ID == roleDM.ID {
			t.Errorf("the private assistant chat must stay hidden from the room list")
		}
		if r.ID == st.ID {
			listed = true
			if got := strings.Join(r.ChatTo, ","); got != "codex,claude" {
				t.Errorf("listed chat_to = %q, want the room's To line", got)
			}
		}
	}
	if !listed {
		t.Errorf("the chat room %s must be listed", st.ID)
	}

	// Every room route 404s the direct chat.
	for _, probe := range []struct{ method, path string }{
		{http.MethodGet, "/api/rooms/" + roleDM.ID},
		{http.MethodPost, "/api/rooms/" + roleDM.ID + "/post"},
		{http.MethodGet, "/observe?room=" + roleDM.ID},
	} {
		resp, raw = doJSON(t, srv, probe.method, probe.path, map[string]string{"text": "anyone there?"})
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s %s on the direct chat = %d (%s), want 404", probe.method, probe.path, resp.StatusCode, raw)
		}
	}

	// And the chat room itself never carries the 1:1 lines.
	for _, e := range mustTranscript(t, st.ID) {
		if strings.Contains(e.Text, "private line") {
			t.Errorf("a 1:1 line reached the chat room: %+v", e)
		}
	}
}

// A-237: only the distinct names in the To line answer a person's message,
// each at most once per message; a Cc name is never asked — not via the
// roster, not via a typed target, not via `all`, not via @ in the text — and
// every human message may start turns, one answer per addressee each.
func TestRoomDistinctToAnswerOncePerHumanMessage(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)
	withFakeAgent(t, "chat answer")
	srv := serveTest(t)

	// A repeated To name is one addressee, not one per copy.
	st := createChatRoomForTest(t, srv, "", []string{"codex", "claude", "claude"}, []string{"claude-fable5"})
	if got := strings.Join(st.ChatTo, ","); got != "codex,claude" {
		t.Fatalf("chat_to = %q, want the repeated name deduplicated", got)
	}

	post := func(text string) Event {
		t.Helper()
		resp, raw := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": text})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("post %q: status %d (%s)", text, resp.StatusCode, raw)
		}
		var ev Event
		if err := json.Unmarshal(raw, &ev); err != nil {
			t.Fatalf("a post must answer with its Event: %v (%s)", err, raw)
		}
		return ev
	}

	ev := post("first message")
	if ev.Speaker != "qiangli" || ev.Kind != "human" || ev.Text != "first message" {
		t.Fatalf("posted event = %+v, want the person's message", ev)
	}
	// The To line of a message in a room names its addressees.
	if ev.To != "codex" || strings.Join(ev.AlsoTo, ",") != "claude" {
		t.Fatalf("addressee line = to %q also %v, want the room's To names", ev.To, ev.AlsoTo)
	}
	awaitAnswers(t, &st)
	if n := len(turnsBy(t, st.ID, "codex")); n != 1 {
		t.Errorf("codex answered %d times for one message, want 1", n)
	}
	if n := len(turnsBy(t, st.ID, "claude")); n != 1 {
		t.Errorf("claude answered %d times for one message, want 1", n)
	}
	if n := len(turnsBy(t, st.ID, "claude-fable5")); n != 0 {
		t.Errorf("the Cc name was asked: %d turns", n)
	}

	post("second message")
	awaitAnswers(t, &st)
	if n := len(turnsBy(t, st.ID, "codex")); n != 2 {
		t.Errorf("codex answered %d times for two messages, want 2", n)
	}
	if n := len(turnsBy(t, st.ID, "claude")); n != 2 {
		t.Errorf("claude answered %d times for two messages, want 2", n)
	}
	if n := len(turnsBy(t, st.ID, "claude-fable5")); n != 0 {
		t.Errorf("the Cc name was asked: %d turns", n)
	}

	// Neither a typed target (`to`), `all`, nor an @ in the text can turn a
	// Cc name into an addressee: the To line is the room's, fixed.
	for _, body := range []map[string]string{
		{"text": "@claude-fable5 what about you", "to": "claude-fable5"},
		{"text": "everyone?", "to": "all"},
	} {
		resp, raw := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("post %+v: status %d (%s)", body, resp.StatusCode, raw)
		}
		var ccEv Event
		if err := json.Unmarshal(raw, &ccEv); err != nil {
			t.Fatal(err)
		}
		if ccEv.To != "codex" || strings.Join(ccEv.AlsoTo, ",") != "claude" {
			t.Errorf("post %+v redirected the addressee line: to %q also %v", body, ccEv.To, ccEv.AlsoTo)
		}
		if body["to"] == "claude-fable5" && !strings.Contains(ccEv.Text, "@claude-fable5") {
			t.Errorf("the @ must stay text, not become an addressee: %q", ccEv.Text)
		}
	}
	awaitAnswers(t, &st)
	if n := len(turnsBy(t, st.ID, "claude-fable5")); n != 0 {
		t.Errorf("the Cc name was asked through a typed target: %d turns", n)
	}
}

// A-237: only a person's message may start an agent turn. An agent's reply
// addresses no other agent and wakes none — neither by posting with an
// explicit target, nor by mentioning @claude — and its own turn's mentions
// stay text, never directed mail.
func TestRoomAgentReplyStartsNoOtherAgent(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)
	// The reply text carries a mention, so a turn annotation would address
	// another agent if the room allowed one.
	withFakeAgent(t, "noted; @claude, your call")
	srv := serveTest(t)

	st := createChatRoomForTest(t, srv, "", []string{"codex", "claude"}, nil)
	resp, raw := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": "wake up"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post: %d (%s)", resp.StatusCode, raw)
	}
	awaitAnswers(t, &st)
	if len(turnsBy(t, st.ID, "codex")) != 1 || len(turnsBy(t, st.ID, "claude")) != 1 {
		t.Fatalf("want one turn per To name; got codex %d, claude %d",
			len(turnsBy(t, st.ID, "codex")), len(turnsBy(t, st.ID, "claude")))
	}
	// A turn's own @mention stays text: the recorded turn addresses nobody.
	for _, seat := range []string{"codex", "claude"} {
		for _, ev := range turnsBy(t, st.ID, seat) {
			if ev.To != "" || len(ev.AlsoTo) > 0 {
				t.Errorf("%s's turn addresses %q %+v — an agent's reply must address nobody", seat, ev.To, ev.AlsoTo)
			}
		}
	}

	// An agent posts a reply into the room with an explicit target and a
	// mention: no other agent may start a turn from it.
	resp, raw = doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post",
		map[string]string{"author": "codex", "text": "@claude, please take this", "to": "claude"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("agent post: %d (%s)", resp.StatusCode, raw)
	}
	var reply Event
	if err := json.Unmarshal(raw, &reply); err != nil {
		t.Fatal(err)
	}
	if reply.Speaker != "codex" || reply.Kind != "message" {
		t.Fatalf("agent reply = %+v, want a participant message from codex", reply)
	}
	if reply.To != "" || len(reply.AlsoTo) > 0 {
		t.Errorf("the agent's reply addresses %q %+v — no agent may address or wake another", reply.To, reply.AlsoTo)
	}
	awaitAnswers(t, &st)
	if n := len(turnsBy(t, st.ID, "claude")); n != 1 {
		t.Fatalf("claude took %d turns after codex's reply, want the original 1 — no cascade", n)
	}
	// And no directed mail from codex for claude: nothing a later dispatch
	// could wake claude with.
	for _, ev := range mustTranscript(t, st.ID) {
		if ev.Speaker == "codex" && (ev.To == "claude" || contains(ev.AlsoTo, "claude")) {
			t.Errorf("codex left directed mail for claude: %+v", ev)
		}
	}
}

// A-239: a room agent's turn is one separate local turn built only from the
// room's transcript: never steered into a live 1:1 session, never carrying
// the private chat's memory.
func TestRoomTurnBuiltFromRoomTranscriptOnly(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)

	// The private 1:1 with one of the To members.
	dm, err := dmRoomFor("codex", "qiangli")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := record(dm, "human", "qiangli", "human", "the private codeword is sapphire"); err != nil {
		t.Fatal(err)
	}
	// That member also holds a live session: the room must not steer into it.
	claimSeat(t, "codex", "interactive", "chat-room-test.sock")
	pushed := captureSteer(t)

	// Record the prompt each turn was built from.
	var mu sync.Mutex
	var prompts []string
	old := apiRunner
	apiRunner = func() chat.Runner { return promptRunner{mu: &mu, prompts: &prompts} }
	t.Cleanup(func() { apiRunner = old })

	srv := serveTest(t)
	st := createChatRoomForTest(t, srv, "", []string{"codex", "claude"}, nil)
	resp, raw := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": "what do you two see?"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post: %d (%s)", resp.StatusCode, raw)
	}
	awaitAnswers(t, &st)

	if len(*pushed) != 0 {
		t.Errorf("the room turn was steered into a live 1:1 session: %v", *pushed)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(prompts) != 2 {
		t.Fatalf("want one separate local turn per To name, got %d prompts", len(prompts))
	}
	for _, p := range prompts {
		if strings.Contains(p, "sapphire") {
			t.Errorf("the private chat's memory reached the room turn:\n%s", p)
		}
		if !strings.Contains(p, "what do you two see?") {
			t.Errorf("the turn was not built from the room's transcript:\n%s", p)
		}
	}
}

// A-243 (commands side): when one agent in To stops during its turn, the
// others still answer, and the room emits exactly ONE note naming the member
// that did not answer — with no private details of the failure.
func TestRoomStoppedToStillGetsOtherReplies(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)

	old := apiRunner
	apiRunner = func() chat.Runner { return stoppedSeatRunner{stop: "codex"} }
	t.Cleanup(func() { apiRunner = old })

	srv := serveTest(t)
	st := createChatRoomForTest(t, srv, "", []string{"codex", "claude"}, nil)
	resp, raw := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": "both answer please"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post: %d (%s)", resp.StatusCode, raw)
	}
	awaitAnswers(t, &st)

	// The other addressee still answered.
	if n := len(turnsBy(t, st.ID, "claude")); n != 1 {
		t.Fatalf("claude answered %d times while codex stopped, want 1", n)
	}
	// The stopped turn is recorded as a failed turn.
	failed := turnsBy(t, st.ID, "codex")
	if len(failed) != 1 || failed[0].Status != statusError {
		t.Fatalf("codex's stopped turn = %+v, want one turn with an error status", failed)
	}
	// And the room carries exactly one note naming who did not answer,
	// without the failure's private details.
	var notes []Event
	for _, e := range mustTranscript(t, st.ID) {
		if e.Kind == "note" && strings.Contains(e.Text, "did not answer") {
			notes = append(notes, e)
		}
	}
	if len(notes) != 1 {
		t.Fatalf("want exactly one failed-member note, got %d: %+v", len(notes), notes)
	}
	if !strings.Contains(notes[0].Text, "codex") {
		t.Errorf("the note must name the member that did not answer: %q", notes[0].Text)
	}
	if strings.Contains(notes[0].Text, "meet_test") {
		t.Errorf("the note carries the failure's private detail: %q", notes[0].Text)
	}
}

// A-242: creating a group, sending to it and reading it work with JSON from
// the command line; only the selected team members and the sender belong; a
// Cc name is not asked; one To and no Cc keeps the direct chat.
func TestLocalChatCommandsJSON(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)
	t.Chdir(t.TempDir()) // the CLI stamps its cwd onto the room it opens
	withFakeAgent(t, "cli answer")

	run := func(cmd *cobra.Command, args ...string) (string, error) {
		t.Helper()
		var out, errOut bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&errOut)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return out.String(), err
	}

	// One To and no Cc is a direct chat: the room command refuses and says so.
	if _, err := run(newOpenCmd(), "--chat-to", "codex", "--json"); err == nil || !strings.Contains(err.Error(), "direct chat") {
		t.Fatalf("single To through the CLI = %v, want the direct-chat refusal", err)
	}

	// Create: --chat-to/--chat-cc with --json returns the State, no REPL.
	out, err := run(newOpenCmd(), "--chat-to", "codex", "--chat-to", "claude", "--chat-cc", "claude-fable5", "--json")
	if err != nil {
		t.Fatalf("meet open --chat-to --json: %v (%s)", err, out)
	}
	var st State
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatalf("open --json must emit the State: %v (%s)", err, out)
	}
	if st.ID == "" || st.Status != "open" || st.Human != "qiangli" {
		t.Fatalf("created state = %+v", st)
	}
	if got := strings.Join(st.Participants, ","); got != "codex,claude,claude-fable5" {
		t.Errorf("participants = %q, want exactly the selected team members", got)
	}
	if got := strings.Join(st.ChatTo, ","); got != "codex,claude" {
		t.Errorf("chat_to = %q", got)
	}
	if got := strings.Join(st.ChatCc, ","); got != "claude-fable5" {
		t.Errorf("chat_cc = %q", got)
	}

	// The same composition reuses the open room; a new composition does not.
	out, err = run(newOpenCmd(), "--chat-to", "codex", "--chat-to", "claude", "--chat-cc", "claude-fable5", "--json")
	if err != nil {
		t.Fatalf("reopen: %v (%s)", err, out)
	}
	var again State
	if err := json.Unmarshal([]byte(out), &again); err != nil {
		t.Fatalf("reopen --json must emit the State: %v (%s)", err, out)
	}
	if again.ID != st.ID {
		t.Errorf("the same composition must reuse the open room: %q vs %q", again.ID, st.ID)
	}
	out, err = run(newOpenCmd(), "--chat-to", "codex", "--chat-to", "claude", "--json")
	if err != nil {
		t.Fatalf("new composition: %v (%s)", err, out)
	}
	var fresh State
	if err := json.Unmarshal([]byte(out), &fresh); err != nil {
		t.Fatalf("new composition --json must emit the State: %v (%s)", err, out)
	}
	if fresh.ID == st.ID {
		t.Errorf("a new composition must open a new room, not reuse %q", st.ID)
	}

	// Send: tell --json returns the Event and delivers before the CLI exits.
	out, err = run(newTellCmd(), st.ID, "--json", "--", "Please check this.")
	if err != nil {
		t.Fatalf("meet tell --json: %v (%s)", err, out)
	}
	var ev Event
	if err := json.Unmarshal([]byte(out), &ev); err != nil {
		t.Fatalf("tell --json must emit the Event: %v (%s)", err, out)
	}
	if ev.Speaker != "qiangli" || ev.Kind != "human" || ev.Text != "Please check this." {
		t.Fatalf("told event = %+v", ev)
	}
	if ev.To != "codex" || strings.Join(ev.AlsoTo, ",") != "claude" {
		t.Fatalf("addressee line = to %q also %v, want the room's To names", ev.To, ev.AlsoTo)
	}
	// The To members answered before the CLI exited; the Cc member never did.
	if n := len(turnsBy(t, st.ID, "codex")); n != 1 {
		t.Errorf("codex answered %d times, want the delivery before exit", n)
	}
	if n := len(turnsBy(t, st.ID, "claude")); n != 1 {
		t.Errorf("claude answered %d times, want the delivery before exit", n)
	}
	if n := len(turnsBy(t, st.ID, "claude-fable5")); n != 0 {
		t.Errorf("the Cc name was asked: %d turns", n)
	}

	// Read: show --json returns the durable room with its roster.
	out, err = run(newShowCmd(), st.ID, "--json")
	if err != nil {
		t.Fatalf("meet show --json: %v (%s)", err, out)
	}
	var shown struct {
		State State `json:"state"`
	}
	if err := json.Unmarshal([]byte(out), &shown); err != nil {
		t.Fatalf("show --json must emit the session: %v (%s)", err, out)
	}
	if shown.State.ID != st.ID {
		t.Errorf("show --json state id = %q, want the durable room %q", shown.State.ID, st.ID)
	}
	if got := strings.Join(shown.State.ChatTo, ","); got != "codex,claude" {
		t.Errorf("shown chat_to = %q", got)
	}
}

// promptRunner records the prompt each turn was built from (the launch argv's
// trailing token) and answers with fixed text.
type promptRunner struct {
	mu      *sync.Mutex
	prompts *[]string
}

func (r promptRunner) Run(_ context.Context, _ string, args []string, _ string) (string, int, error) {
	if len(args) > 0 {
		r.mu.Lock()
		*r.prompts = append(*r.prompts, args[len(args)-1])
		r.mu.Unlock()
	}
	return "room reply", 0, nil
}

// stoppedSeatRunner is an agent that dies mid-turn for one tool and answers
// normally for the others.
type stoppedSeatRunner struct{ stop string }

func (r stoppedSeatRunner) Run(_ context.Context, agent string, _ []string, _ string) (string, int, error) {
	if runnerAgent(agent) == r.stop {
		return "", 127, errors.New("meet_test: stopped mid-turn")
	}
	return "still answering", 0, nil
}
