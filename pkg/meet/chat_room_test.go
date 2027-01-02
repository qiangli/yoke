package meet

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/fleet/fleettest"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/spf13/cobra"
)

// The local chat room of today-chat's first cut (INTERFACE.md, contract
// A-235 through A-243): a To/Cc roster fixed at creation from this team's
// actual roster, in which only the distinct names of the To line answer a
// person's message; a Cc name only reads and its answers are not taken; an
// agent's reply addresses and wakes nobody; every new composition opens a
// brand new room with an empty transcript; and turns are built from that
// room's transcript alone, never from a 1:1 chat.

const (
	fixtureHuman    = "person"
	fixtureToA      = "codex-gpt5.4-mini"
	fixtureToB      = "claude-sonnet5"
	fixtureCc       = "claude-fable5"
	fixtureOutsider = "opencode-kimi-k2.6" // registered in fleet ring, NOT on this team
)

// chatRoomEnv isolates the room store and team roster with synthetic fixture
// identities: human "person", the fleet test ring, and a fixture team bench
// containing fixtureToA, fixtureToB, and fixtureCc (while excluding
// fixtureOutsider even though it is registered in the fleet catalog).
func chatRoomEnv(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "BASHY_HOME"} {
		t.Setenv(key, home)
	}
	t.Setenv("BASHY_MEET_DIR", filepath.Join(home, "meet"))
	t.Setenv("BASHY_CAPABILITY_DIR", filepath.Join(home, "capability"))
	t.Setenv("BASHY_ROOM_DIR", filepath.Join(home, "room"))
	t.Setenv("BASHY_BUS_DIR", filepath.Join(home, "bus"))
	t.Setenv("BASHY_MB_DIR", filepath.Join(home, "mb"))
	t.Setenv("BASHY_ASK_DIR", filepath.Join(home, "ask"))
	runtimeDir := filepath.Join(home, "runtime")
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	fleettest.Ring(t)
	poolDir := filepath.Join(home, "fleet", "pool")
	if err := os.MkdirAll(poolDir, 0o700); err != nil {
		t.Fatal(err)
	}
	settings := `{"bindings":["` + fixtureToA + `","` + fixtureToB + `","` + fixtureCc + `"]}`
	if err := os.WriteFile(filepath.Join(poolDir, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("USER", fixtureHuman)
	for _, key := range []string{"BASHY_PRINCIPAL", "BASHY_AGENT", "BASHY_AGENT_ID", "BASHY_INSTANCE", "WEAVE_AGENT", "WEAVE_STORY"} {
		t.Setenv(key, "")
	}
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

func transcriptContains(events []Event, needle string) bool {
	for _, e := range events {
		if strings.Contains(e.Text, needle) {
			return true
		}
	}
	return false
}

// A-238: every new composition opens a brand NEW room with a fresh unique ID
// and an empty transcript — even immediately under a fixed clock, with the
// same topic, and with identical or different rosters. Nothing from any 1:1
// chat or prior room is copied into it, and prior rooms are never overwritten.
// Only actual team members are accepted (rejected before single-To redirect).
func TestRoomCreatedWithEmptyTranscript(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)
	withFakeAgent(t, "first room reply")

	// A 1:1 chat with a private line exists before the room is opened.
	dm, err := dmRoomFor(fixtureToA, fixtureHuman)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := record(dm, "human", fixtureHuman, "human", "the private codeword is sapphire"); err != nil {
		t.Fatal(err)
	}
	srv := serveTest(t)

	st := createChatRoomForTest(t, srv, "Check this", []string{fixtureToA, fixtureToB}, []string{fixtureCc})
	if st.Human != fixtureHuman {
		t.Errorf("human = %q, want caller %q", st.Human, fixtureHuman)
	}
	if got := strings.Join(st.Participants, ","); got != fixtureToA+","+fixtureToB+","+fixtureCc {
		t.Errorf("participants = %q, want exactly the To and Cc team members", got)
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

	// Post a distinctive line into the first room.
	const distinctive = "distinctive-first-room-line-9182"
	resp, raw := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": distinctive})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post distinctive line: %d (%s)", resp.StatusCode, raw)
	}
	awaitAnswers(t, &st)
	firstEvents := mustTranscript(t, st.ID)
	if !transcriptContains(firstEvents, distinctive) {
		t.Fatalf("first room transcript missing posted line %q: %+v", distinctive, firstEvents)
	}

	// New composition immediately with the EXACT SAME topic and IDENTICAL
	// To/Cc roster under fixedNow must create a NEW room with a distinct ID
	// and an empty transcript carrying no prior line.
	again := createChatRoomForTest(t, srv, "Check this", []string{fixtureToA, fixtureToB}, []string{fixtureCc})
	if again.ID == st.ID {
		t.Fatalf("a new composition with identical To/Cc must open a new room, not reuse %q", st.ID)
	}
	againEvents, err := readTranscript(again.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(againEvents) != 0 || transcriptContains(againEvents, distinctive) {
		t.Fatalf("second room must start empty without prior line, got %+v", againEvents)
	}
	// First room's transcript must remain intact and unchanged.
	afterSame := mustTranscript(t, st.ID)
	if len(afterSame) != len(firstEvents) || !transcriptContains(afterSame, distinctive) {
		t.Fatalf("first room transcript changed after opening identical-roster room: got %d vs %d", len(afterSame), len(firstEvents))
	}

	// New composition immediately with the EXACT SAME topic and a DIFFERENT
	// roster under fixedNow must also get a distinct ID and never overwrite
	// the first room's state or transcript.
	diffRoster := createChatRoomForTest(t, srv, "Check this", []string{fixtureToA, fixtureToB}, nil)
	if diffRoster.ID == st.ID || diffRoster.ID == again.ID {
		t.Fatalf("same topic with different roster collided: %q vs %q / %q", diffRoster.ID, st.ID, again.ID)
	}
	if diffEvents, err := readTranscript(diffRoster.ID); err != nil || len(diffEvents) != 0 {
		t.Fatalf("different-roster room must start empty, got err=%v events=%+v", err, diffEvents)
	}
	reloadedFirst, err := loadState(st.ID)
	if err != nil {
		t.Fatalf("reload first room after same-topic opens: %v", err)
	}
	if got := strings.Join(reloadedFirst.ChatCc, ","); got != fixtureCc {
		t.Errorf("first room state was overwritten: chat_cc = %q, want %q", got, fixtureCc)
	}
	afterDiff := mustTranscript(t, st.ID)
	if len(afterDiff) != len(firstEvents) || !transcriptContains(afterDiff, distinctive) {
		t.Fatalf("first room transcript changed after opening different-roster room: got %d vs %d", len(afterDiff), len(firstEvents))
	}

	// One To plus Cc is a fresh room (not a 1:1 direct chat).
	oneToOneCc := createChatRoomForTest(t, srv, "One To One Cc", []string{fixtureToA}, []string{fixtureCc})
	if oneToOneCc.ID == "" || strings.Join(oneToOneCc.ChatTo, ",") != fixtureToA || strings.Join(oneToOneCc.ChatCc, ",") != fixtureCc {
		t.Fatalf("one To + Cc state = %+v", oneToOneCc)
	}

	// The roster is fixed: invite is refused on a chat room.
	resp, raw = doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/invite", map[string]string{"agent": fixtureOutsider})
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("invite into a chat room = %d (%s), want 409 — the roster is fixed", resp.StatusCode, raw)
	}
	if err := Kick(st.ID, fixtureHuman, fixtureToA); err == nil {
		t.Error("kick on a chat room must be refused — the roster is fixed")
	}

	// One To (actual team member) and no Cc is a direct chat, not a room.
	if msg := refuseChatRoomForTest(t, srv, map[string]any{"chat_to": []string{fixtureToA}}); !strings.Contains(msg, "direct chat") {
		t.Errorf("single-To refusal = %q, want it to name the direct chat", msg)
	}
	// A name in both lines is an overlap, not a reader.
	if msg := refuseChatRoomForTest(t, srv, map[string]any{"chat_to": []string{fixtureToA, fixtureToB}, "chat_cc": []string{fixtureToA}}); !strings.Contains(msg, "both To and Cc") {
		t.Errorf("overlap refusal = %q, want it to name the overlap", msg)
	}
	// Registered fleet agent outside this team is rejected BEFORE single-To
	// redirect, and also rejected in multi-member To or Cc lines.
	if msg := refuseChatRoomForTest(t, srv, map[string]any{"chat_to": []string{fixtureOutsider}}); !strings.Contains(msg, "not a member of this team") {
		t.Errorf("registered nonteam single-To refusal = %q, want team-membership refusal (not direct-chat redirect)", msg)
	}
	if msg := refuseChatRoomForTest(t, srv, map[string]any{"chat_to": []string{fixtureToA, fixtureOutsider}}); !strings.Contains(msg, "not a member of this team") {
		t.Errorf("registered nonteam To refusal = %q", msg)
	}
	if msg := refuseChatRoomForTest(t, srv, map[string]any{"chat_to": []string{fixtureToA}, "chat_cc": []string{fixtureOutsider}}); !strings.Contains(msg, "not a member of this team") {
		t.Errorf("registered nonteam Cc refusal = %q", msg)
	}
	// An unknown nonmember is rejected BEFORE single-To redirect.
	if msg := refuseChatRoomForTest(t, srv, map[string]any{"chat_to": []string{"definitely-not-an-agent-xyz"}}); !strings.Contains(msg, "not a member of this team") {
		t.Errorf("unknown nonmember single-To refusal = %q, want team-membership refusal", msg)
	}
	// Cc alone names no addressee.
	if msg := refuseChatRoomForTest(t, srv, map[string]any{"chat_cc": []string{fixtureCc}}); !strings.Contains(msg, "at least one To") {
		t.Errorf("To-less refusal = %q", msg)
	}
	// Explicit empty chat_to names no addressee.
	if msg := refuseChatRoomForTest(t, srv, map[string]any{"chat_to": []string{}}); !strings.Contains(msg, "at least one To") {
		t.Errorf("empty chat_to refusal = %q", msg)
	}
}

// A-238: the room routes keep hiding and 404-ing direct chats — the private
// assistant chat is absent from the list and answers 404 on the room routes —
// GET /api/rooms carries chat_to and chat_cc summaries, WS /observe emits
// info/event/history-end frames with RFC3339 ts and fields matching
// INTERFACE.md and today_chat.js, and a chat room never carries a 1:1 line.
func TestRoomRoutesHideDirectChats(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)
	withFakeAgent(t, "ws parity reply")

	roleDM, err := EnsurePermanentRoom(roleDMRoomName(fixtureHuman, "assistant"), CreateOptions{
		Topic: "DM with assistant", Human: fixtureHuman, Initiator: fixtureHuman,
		NoSecretary: true, dmRole: "assistant",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := record(roleDM, "human", fixtureHuman, "human", "assistant dm private line"); err != nil {
		t.Fatal(err)
	}
	dm, err := dmRoomFor(fixtureToA, fixtureHuman)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := record(dm, "human", fixtureHuman, "human", "plain dm private line"); err != nil {
		t.Fatal(err)
	}
	srv := serveTest(t)

	st := createChatRoomForTest(t, srv, "Ada and Biba", []string{fixtureToA, fixtureToB}, []string{fixtureCc})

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
			if got := strings.Join(r.ChatTo, ","); got != fixtureToA+","+fixtureToB {
				t.Errorf("listed chat_to = %q, want the room's To line", got)
			}
			if got := strings.Join(r.ChatCc, ","); got != fixtureCc {
				t.Errorf("listed chat_cc = %q, want the room's Cc line", got)
			}
			if r.Status != "open" || r.Topic != "Ada and Biba" {
				t.Errorf("listed summary = %+v, want open topic Ada and Biba", r)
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

	// WS /observe field parity with INTERFACE.md and today_chat.js.
	conn := dialObserve(t, srv, st.ID)
	defer conn.Close()

	infoFrame := readFrame(t, conn)
	if infoFrame.Kind != "info" {
		t.Fatalf("first ws frame kind = %q, want info", infoFrame.Kind)
	}
	var infoState State
	if err := json.Unmarshal(infoFrame.Data, &infoState); err != nil {
		t.Fatalf("decode info frame: %v (%s)", err, infoFrame.Data)
	}
	if infoState.ID != st.ID || infoState.Human != fixtureHuman || infoState.Status != "open" {
		t.Errorf("ws info state = %+v", infoState)
	}
	if got := strings.Join(infoState.ChatTo, ","); got != fixtureToA+","+fixtureToB {
		t.Errorf("ws info chat_to = %q", got)
	}
	if got := strings.Join(infoState.ChatCc, ","); got != fixtureCc {
		t.Errorf("ws info chat_cc = %q", got)
	}
	if endFrame := readFrame(t, conn); endFrame.Kind != "history-end" {
		t.Fatalf("second ws frame kind = %q, want history-end", endFrame.Kind)
	}

	resp, raw = doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": "Please check this."})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post: %d (%s)", resp.StatusCode, raw)
	}

	var gotHuman, gotToA, gotToB bool
	for i := 0; i < 100 && !(gotHuman && gotToA && gotToB); i++ {
		f := readFrame(t, conn)
		if f.Kind != "event" {
			continue
		}
		var wire map[string]any
		if err := json.Unmarshal(f.Data, &wire); err != nil {
			t.Fatalf("decode ws event wire map: %v (%s)", err, f.Data)
		}
		tsRaw, _ := wire["ts"].(string)
		parsedTS, err := time.Parse(time.RFC3339Nano, tsRaw)
		if err != nil || parsedTS.IsZero() {
			t.Errorf("ws event ts = %q (err=%v), want valid RFC3339 timestamp", tsRaw, err)
		}
		var ev Event
		if err := json.Unmarshal(f.Data, &ev); err != nil {
			t.Fatalf("decode ws event: %v (%s)", err, f.Data)
		}
		switch {
		case ev.Kind == "human":
			gotHuman = true
			if ev.Speaker != fixtureHuman || ev.Text != "Please check this." ||
				ev.To != fixtureToA || strings.Join(ev.AlsoTo, ",") != fixtureToB {
				t.Errorf("ws human event = %+v", ev)
			}
		case ev.Kind == "turn" && ev.Speaker == fixtureToA:
			gotToA = true
			if ev.Status != statusOK || ev.Text != "ws parity reply [codex]" || ev.To != "" || len(ev.AlsoTo) != 0 {
				t.Errorf("ws turnA event = %+v", ev)
			}
		case ev.Kind == "turn" && ev.Speaker == fixtureToB:
			gotToB = true
			if ev.Status != statusOK || ev.Text != "ws parity reply [claude]" || ev.To != "" || len(ev.AlsoTo) != 0 {
				t.Errorf("ws turnB event = %+v", ev)
			}
		case ev.Kind == "turn" && ev.Speaker == fixtureCc:
			t.Errorf("ws emitted a turn for Cc reader %s: %+v", fixtureCc, ev)
		}
	}
	awaitAnswers(t, &st)
	if !gotHuman || !gotToA || !gotToB {
		t.Fatalf("missing ws events: human=%v toA=%v toB=%v", gotHuman, gotToA, gotToB)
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
// roster, not via a typed target, not via `all`, not via @ in the text — its
// answers are not taken, and every human message may start turns, one answer
// per addressee each.
func TestRoomDistinctToAnswerOncePerHumanMessage(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)
	withFakeAgent(t, "chat answer")
	srv := serveTest(t)

	// A repeated To name is one addressee, not one per copy.
	st := createChatRoomForTest(t, srv, "", []string{fixtureToA, fixtureToB, fixtureToB}, []string{fixtureCc})
	if got := strings.Join(st.ChatTo, ","); got != fixtureToA+","+fixtureToB {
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
	if ev.Speaker != fixtureHuman || ev.Kind != "human" || ev.Text != "first message" || ev.TS.IsZero() {
		t.Fatalf("posted event = %+v, want the person's message with ts", ev)
	}
	// The To line of a message in a room names its addressees.
	if ev.To != fixtureToA || strings.Join(ev.AlsoTo, ",") != fixtureToB {
		t.Fatalf("addressee line = to %q also %v, want the room's To names", ev.To, ev.AlsoTo)
	}
	awaitAnswers(t, &st)
	if n := len(turnsBy(t, st.ID, fixtureToA)); n != 1 {
		t.Errorf("%s answered %d times for one message, want 1", fixtureToA, n)
	}
	if n := len(turnsBy(t, st.ID, fixtureToB)); n != 1 {
		t.Errorf("%s answered %d times for one message, want 1", fixtureToB, n)
	}
	if n := len(turnsBy(t, st.ID, fixtureCc)); n != 0 {
		t.Errorf("the Cc name was asked: %d turns", n)
	}

	post("second message")
	awaitAnswers(t, &st)
	if n := len(turnsBy(t, st.ID, fixtureToA)); n != 2 {
		t.Errorf("%s answered %d times for two messages, want 2", fixtureToA, n)
	}
	if n := len(turnsBy(t, st.ID, fixtureToB)); n != 2 {
		t.Errorf("%s answered %d times for two messages, want 2", fixtureToB, n)
	}
	if n := len(turnsBy(t, st.ID, fixtureCc)); n != 0 {
		t.Errorf("the Cc name was asked: %d turns", n)
	}

	// Neither a typed target (`to`), `all`, nor an @ in the text can turn a
	// Cc name into an addressee: the To line is the room's, fixed.
	for _, body := range []map[string]string{
		{"text": "@" + fixtureCc + " what about you", "to": fixtureCc},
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
		if ccEv.To != fixtureToA || strings.Join(ccEv.AlsoTo, ",") != fixtureToB {
			t.Errorf("post %+v redirected the addressee line: to %q also %v", body, ccEv.To, ccEv.AlsoTo)
		}
		if body["to"] == fixtureCc && !strings.Contains(ccEv.Text, "@"+fixtureCc) {
			t.Errorf("the @ must stay text, not become an addressee: %q", ccEv.Text)
		}
	}
	awaitAnswers(t, &st)
	if n := len(turnsBy(t, st.ID, fixtureCc)); n != 0 {
		t.Errorf("the Cc name was asked through a typed target: %d turns", n)
	}

	// A Cc agent's answer is not taken even if it attempts to post directly.
	resp, raw := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post",
		map[string]string{"author": fixtureCc, "text": "unsolicited cc answer"})
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("cc agent post = %d (%s), want 409 refusal", resp.StatusCode, raw)
	}
	if transcriptContains(mustTranscript(t, st.ID), "unsolicited cc answer") {
		t.Errorf("cc agent's refused answer entered the room transcript")
	}
}

// A-237: only a person's message may start an agent turn. An agent's reply
// addresses no other agent and wakes none — neither by posting with an
// explicit target, nor by mentioning @fixtureToB — and its own turn's mentions
// stay text, never directed mail.
func TestRoomAgentReplyStartsNoOtherAgent(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)
	// The reply text carries a mention, so a turn annotation would address
	// another agent if the room allowed one.
	withFakeAgent(t, "noted; @"+fixtureToB+", your call")
	srv := serveTest(t)

	st := createChatRoomForTest(t, srv, "", []string{fixtureToA, fixtureToB}, nil)
	resp, raw := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": "wake up"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post: %d (%s)", resp.StatusCode, raw)
	}
	awaitAnswers(t, &st)
	if len(turnsBy(t, st.ID, fixtureToA)) != 1 || len(turnsBy(t, st.ID, fixtureToB)) != 1 {
		t.Fatalf("want one turn per To name; got %s=%d, %s=%d",
			fixtureToA, len(turnsBy(t, st.ID, fixtureToA)),
			fixtureToB, len(turnsBy(t, st.ID, fixtureToB)))
	}
	// A turn's own @mention stays text: the recorded turn addresses nobody.
	for _, seat := range []string{fixtureToA, fixtureToB} {
		for _, ev := range turnsBy(t, st.ID, seat) {
			if ev.To != "" || len(ev.AlsoTo) > 0 {
				t.Errorf("%s's turn addresses %q %+v — an agent's reply must address nobody", seat, ev.To, ev.AlsoTo)
			}
		}
	}

	// An agent posts a reply into the room with an explicit target and a
	// mention: no other agent may start a turn from it.
	resp, raw = doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post",
		map[string]string{"author": fixtureToA, "text": "@" + fixtureToB + ", please take this", "to": fixtureToB})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("agent post: %d (%s)", resp.StatusCode, raw)
	}
	var reply Event
	if err := json.Unmarshal(raw, &reply); err != nil {
		t.Fatal(err)
	}
	if reply.Speaker != fixtureToA || reply.Kind != "message" {
		t.Fatalf("agent reply = %+v, want a participant message from %s", reply, fixtureToA)
	}
	if reply.To != "" || len(reply.AlsoTo) > 0 {
		t.Errorf("the agent's reply addresses %q %+v — no agent may address or wake another", reply.To, reply.AlsoTo)
	}
	awaitAnswers(t, &st)
	if n := len(turnsBy(t, st.ID, fixtureToB)); n != 1 {
		t.Fatalf("%s took %d turns after %s's reply, want the original 1 — no cascade", fixtureToB, n, fixtureToA)
	}
	// And no directed mail from fixtureToA for fixtureToB: nothing a later
	// dispatch could wake fixtureToB with.
	for _, ev := range mustTranscript(t, st.ID) {
		if ev.Speaker == fixtureToA && (ev.To == fixtureToB || contains(ev.AlsoTo, fixtureToB)) {
			t.Errorf("%s left directed mail for %s: %+v", fixtureToA, fixtureToB, ev)
		}
	}
}

// A-239: a started copy in a group is one separate local turn built only from
// that room's transcript, never carrying the private 1:1 chat's memory; for
// the owner, a running session that can take messages receives the group
// message through 1:1 mail delivery without starting a copy or leaking 1:1
// memory into the group or copy prompts.
func TestRoomTurnBuiltFromRoomTranscriptOnly(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)

	// The private 1:1 with one of the To members.
	dm, err := dmRoomFor(fixtureToA, fixtureHuman)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := record(dm, "human", fixtureHuman, "human", "the private codeword is sapphire"); err != nil {
		t.Fatal(err)
	}

	// Record the prompt each copy turn was built from.
	var mu sync.Mutex
	var prompts []string
	old := apiRunner
	apiRunner = func() chat.Runner { return promptRunner{mu: &mu, prompts: &prompts} }
	t.Cleanup(func() { apiRunner = old })

	// 1. When neither member is running, both copies are built from the room's
	// transcript alone without 1:1 memory.
	setupGroupRealCards(t, nil)
	srv := serveTest(t)
	st := createChatRoomForTest(t, srv, "", []string{fixtureToA, fixtureToB}, nil)
	resp, raw := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": "what do you two see?"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post: %d (%s)", resp.StatusCode, raw)
	}
	awaitAnswers(t, &st)

	mu.Lock()
	if len(prompts) != 2 {
		mu.Unlock()
		t.Fatalf("want one separate local turn per To name when offline, got %d prompts", len(prompts))
	}
	for _, p := range prompts {
		if strings.Contains(p, "sapphire") {
			mu.Unlock()
			t.Fatalf("the private chat's memory reached the room turn:\n%s", p)
		}
		if !strings.Contains(p, "what do you two see?") {
			mu.Unlock()
			t.Fatalf("the turn was not built from the room's transcript:\n%s", p)
		}
	}
	prompts = nil
	mu.Unlock()

	// 2. When fixtureToA holds a running session, the owner's message reaches
	// that session via 1:1 delivery (without sapphire), and only fixtureToB runs a copy.
	cardA := liveCardFor(t, fixtureToA, "chat-room-test.sock")
	setupGroupRealCards(t, []room.Card{cardA})
	steers, steerMu := captureGroupSteers(t, nil)
	pushed := captureSteer(t)

	resp, raw = doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": "second room question"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post 2: %d (%s)", resp.StatusCode, raw)
	}
	awaitAnswers(t, &st)

	if len(*pushed) != 0 {
		t.Errorf("legacy room SteerFrame was called: %v", *pushed)
	}
	steerMu.Lock()
	gotSteers := append([]steerCall(nil), *steers...)
	steerMu.Unlock()
	if len(gotSteers) != 1 || strings.Contains(gotSteers[0].Line, "sapphire") {
		t.Fatalf("running session steers = %+v, want 1 delivery without 1:1 memory", gotSteers)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(prompts) != 1 || strings.Contains(prompts[0], "sapphire") || !strings.Contains(prompts[0], "second room question") {
		t.Fatalf("copy prompts = %+v, want 1 clean prompt for %s", prompts, fixtureToB)
	}
}

// A-243 (commands side): when one agent in To stops during its turn, the
// others still answer, and the room emits exactly ONE note naming the member
// that did not answer — with no private details of the failure anywhere in
// the room transcript.
func TestRoomStoppedToStillGetsOtherReplies(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)

	old := apiRunner
	apiRunner = func() chat.Runner { return stoppedSeatRunner{stop: "codex"} }
	t.Cleanup(func() { apiRunner = old })

	srv := serveTest(t)
	st := createChatRoomForTest(t, srv, "", []string{fixtureToA, fixtureToB}, nil)
	resp, raw := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": "both answer please"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post: %d (%s)", resp.StatusCode, raw)
	}
	awaitAnswers(t, &st)

	// The other addressee still answered.
	if n := len(turnsBy(t, st.ID, fixtureToB)); n != 1 {
		t.Fatalf("%s answered %d times while %s stopped, want 1", fixtureToB, n, fixtureToA)
	}
	// The stopped turn is recorded as a failed turn without private detail.
	failed := turnsBy(t, st.ID, fixtureToA)
	if len(failed) != 1 || failed[0].Status != statusError {
		t.Fatalf("%s's stopped turn = %+v, want one turn with an error status", fixtureToA, failed)
	}
	// And the room carries exactly one note naming who did not answer,
	// without the failure's private details anywhere in the transcript.
	allEvents := mustTranscript(t, st.ID)
	var notes []Event
	for _, e := range allEvents {
		if strings.Contains(e.Text, "meet_test") {
			t.Errorf("transcript event carries private failure detail: %+v", e)
		}
		if e.Kind == "note" {
			notes = append(notes, e)
		}
	}
	if len(notes) != 1 {
		t.Fatalf("want exactly one failed-member note, got %d: %+v", len(notes), notes)
	}
	if !strings.Contains(notes[0].Text, fixtureToA) || !strings.Contains(notes[0].Text, "did not answer") {
		t.Errorf("the note must name the member that did not answer: %q", notes[0].Text)
	}
}

// A-242: creating a group, sending to it and reading it work with JSON from
// the command line; only the selected actual team members and the sender
// belong; a Cc name is not asked and its answers are not taken; one To and no
// Cc keeps the direct chat; every `meet open --chat-to` creates a NEW room.
func TestLocalChatCommandsJSON(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)
	t.Setenv(meetDepthEnv, "")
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

	// Nonmember (registered outsider or unknown) is rejected BEFORE single-To redirect.
	if _, err := run(newOpenCmd(), "--chat-to", fixtureOutsider, "--json"); err == nil || !strings.Contains(err.Error(), "not a member of this team") {
		t.Fatalf("nonteam single To through CLI = %v, want team-membership refusal", err)
	}
	if _, err := run(newOpenCmd(), "--chat-to", "definitely-not-an-agent-xyz", "--json"); err == nil || !strings.Contains(err.Error(), "not a member of this team") {
		t.Fatalf("unknown single To through CLI = %v, want team-membership refusal", err)
	}

	// One actual team member in To and no Cc is a direct chat: refused and says so.
	if _, err := run(newOpenCmd(), "--chat-to", fixtureToA, "--json"); err == nil || !strings.Contains(err.Error(), "direct chat") {
		t.Fatalf("single To through the CLI = %v, want the direct-chat refusal", err)
	}

	// Create: --chat-to/--chat-cc with --json returns the State, no REPL.
	out, err := run(newOpenCmd(), "--topic", "Check this", "--chat-to", fixtureToA, "--chat-to", fixtureToB, "--chat-cc", fixtureCc, "--json")
	if err != nil {
		t.Fatalf("meet open --chat-to --json: %v (%s)", err, out)
	}
	var st State
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatalf("open --json must emit the State: %v (%s)", err, out)
	}
	if st.ID == "" || st.Status != "open" || st.Human != fixtureHuman {
		t.Fatalf("created state = %+v", st)
	}
	if got := strings.Join(st.Participants, ","); got != fixtureToA+","+fixtureToB+","+fixtureCc {
		t.Errorf("participants = %q, want exactly the selected team members", got)
	}
	if got := strings.Join(st.ChatTo, ","); got != fixtureToA+","+fixtureToB {
		t.Errorf("chat_to = %q", got)
	}
	if got := strings.Join(st.ChatCc, ","); got != fixtureCc {
		t.Errorf("chat_cc = %q", got)
	}

	// Send: tell --json returns the Event with ts and delivers before the CLI exits.
	const cliLine = "Please check this."
	out, err = run(newTellCmd(), st.ID, "--json", "--", cliLine)
	if err != nil {
		t.Fatalf("meet tell --json: %v (%s)", err, out)
	}
	var ev Event
	if err := json.Unmarshal([]byte(out), &ev); err != nil {
		t.Fatalf("tell --json must emit the Event: %v (%s)", err, out)
	}
	if ev.Speaker != fixtureHuman || ev.Kind != "human" || ev.Text != cliLine || ev.TS.IsZero() {
		t.Fatalf("told event = %+v", ev)
	}
	if ev.To != fixtureToA || strings.Join(ev.AlsoTo, ",") != fixtureToB {
		t.Fatalf("addressee line = to %q also %v, want the room's To names", ev.To, ev.AlsoTo)
	}
	// The To members answered before the CLI exited; the Cc member never did.
	if n := len(turnsBy(t, st.ID, fixtureToA)); n != 1 {
		t.Errorf("%s answered %d times, want the delivery before exit", fixtureToA, n)
	}
	if n := len(turnsBy(t, st.ID, fixtureToB)); n != 1 {
		t.Errorf("%s answered %d times, want the delivery before exit", fixtureToB, n)
	}
	if n := len(turnsBy(t, st.ID, fixtureCc)); n != 0 {
		t.Errorf("the Cc name was asked: %d turns", n)
	}

	// A second `meet open` with the EXACT SAME topic and IDENTICAL roster
	// immediately under fixedNow MUST create a NEW room with a distinct ID
	// and an empty transcript (never reusing or overwriting st.ID).
	out, err = run(newOpenCmd(), "--topic", "Check this", "--chat-to", fixtureToA, "--chat-to", fixtureToB, "--chat-cc", fixtureCc, "--json")
	if err != nil {
		t.Fatalf("second open same roster: %v (%s)", err, out)
	}
	var again State
	if err := json.Unmarshal([]byte(out), &again); err != nil {
		t.Fatalf("second open --json must emit the State: %v (%s)", err, out)
	}
	if again.ID == st.ID {
		t.Fatalf("new composition with identical To/Cc must not reuse %q", st.ID)
	}
	if evs, err := readTranscript(again.ID); err != nil || len(evs) != 0 || transcriptContains(evs, cliLine) {
		t.Fatalf("new room must start empty without prior line, got err=%v evs=%+v", err, evs)
	}
	if !transcriptContains(mustTranscript(t, st.ID), cliLine) {
		t.Fatalf("original room transcript lost its line after second open")
	}

	// Same topic with a DIFFERENT roster immediately under fixedNow also opens
	// a brand new room without colliding or overwriting.
	out, err = run(newOpenCmd(), "--topic", "Check this", "--chat-to", fixtureToA, "--chat-to", fixtureToB, "--json")
	if err != nil {
		t.Fatalf("new composition different roster: %v (%s)", err, out)
	}
	var fresh State
	if err := json.Unmarshal([]byte(out), &fresh); err != nil {
		t.Fatalf("new composition --json must emit the State: %v (%s)", err, out)
	}
	if fresh.ID == st.ID || fresh.ID == again.ID {
		t.Fatalf("a new composition must open a distinct room, got %q vs %q / %q", fresh.ID, st.ID, again.ID)
	}

	// Read: show --json returns the durable room with its To/Cc roster.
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
	if shown.State.ID != st.ID || shown.State.Human != fixtureHuman {
		t.Errorf("show --json state = %+v, want durable room %q", shown.State, st.ID)
	}
	if got := strings.Join(shown.State.ChatTo, ","); got != fixtureToA+","+fixtureToB {
		t.Errorf("shown chat_to = %q", got)
	}
	if got := strings.Join(shown.State.ChatCc, ","); got != fixtureCc {
		t.Errorf("shown chat_cc = %q", got)
	}

	// Read: meet read --json works for a chat room (including a Cc reader).
	out, err = run(newReadCmd(), st.ID, "--as", fixtureCc, "--peek", "--json")
	if err != nil {
		t.Fatalf("meet read --json: %v (%s)", err, out)
	}
	var readEvents []Event
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var re Event
		if err := json.Unmarshal([]byte(line), &re); err != nil {
			t.Fatalf("meet read --json line: %v (%q)", err, line)
		}
		readEvents = append(readEvents, re)
	}
	if !transcriptContains(readEvents, cliLine) {
		t.Errorf("meet read --json missing human message %q: %+v", cliLine, readEvents)
	}
	if !transcriptContains(readEvents, "cli answer") {
		t.Errorf("meet read --json missing agent answers: %+v", readEvents)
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

type timeoutTestRunner struct {
	modes map[string]string
}

func (r timeoutTestRunner) Run(ctx context.Context, agent string, _ []string, _ string) (string, int, error) {
	switch r.modes[runnerAgent(agent)] {
	case "timeout":
		<-ctx.Done()
		return "", 124, ctx.Err()
	case "fail":
		return "", 1, errors.New("meet_test: cli failure detail")
	default:
		return "other reply [" + runnerAgent(agent) + "]", 0, nil
	}
}

// A-260: Each group answer defaults to a 20m time limit. When it runs out, the
// room records "NAME did not answer (took too long)" without a duplicate generic
// stop note, keeps other replies visible, and stays distinct from ordinary stops.
func TestGroupTurnTimeoutNote(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)

	srv := serveTest(t)
	st := createChatRoomForTest(t, srv, "Timeout check", []string{fixtureToA, fixtureToB}, []string{fixtureCc})
	if st.TurnTimeout != "20m" || turnTimeout(&st) != 20*time.Minute {
		t.Fatalf("default turn timeout = %q (%v), want 20m", st.TurnTimeout, turnTimeout(&st))
	}
	st.TurnTimeout = "400ms"
	if err := st.save(); err != nil {
		t.Fatal(err)
	}

	old := apiRunner
	t.Cleanup(func() { apiRunner = old })

	// 1. Timeout on fixtureToA while fixtureToB answers cleanly (Cc stays silent).
	apiRunner = func() chat.Runner {
		return timeoutTestRunner{modes: map[string]string{"codex": "timeout", "claude": "ok"}}
	}
	resp, raw := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": "First question"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post timeout round: %d (%s)", resp.StatusCode, raw)
	}
	awaitAnswers(t, &st)

	if turns := turnsBy(t, st.ID, fixtureToB); len(turns) != 1 || turns[0].Status != statusOK || !strings.Contains(turns[0].Text, "other reply [claude]") {
		t.Fatalf("%s turns = %+v, want one ok reply", fixtureToB, turns)
	}
	if turns := turnsBy(t, st.ID, fixtureToA); len(turns) != 1 || turns[0].Status != statusTimeout || turns[0].Text != "" {
		t.Fatalf("%s turns = %+v, want one empty statusTimeout turn", fixtureToA, turns)
	}
	if n := len(turnsBy(t, st.ID, fixtureCc)); n != 0 {
		t.Fatalf("Cc %s took %d turns, want 0", fixtureCc, n)
	}
	var notes []Event
	for _, e := range mustTranscript(t, st.ID) {
		if e.Kind == "note" {
			notes = append(notes, e)
		}
	}
	wantTimeout := fixtureToA + " did not answer (took too long)"
	if len(notes) != 1 || notes[0].Text != wantTimeout {
		t.Fatalf("timeout notes = %+v, want single note %q", notes, wantTimeout)
	}

	// 2. Under the same short TurnTimeout, an ordinary CLI failure stays a generic
	// stop note (not timeout) while the other addressee still answers.
	apiRunner = func() chat.Runner {
		return timeoutTestRunner{modes: map[string]string{"codex": "fail", "claude": "ok"}}
	}
	resp, raw = doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": "Second question"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post stop round: %d (%s)", resp.StatusCode, raw)
	}
	awaitAnswers(t, &st)

	if turns := turnsBy(t, st.ID, fixtureToA); len(turns) != 2 || turns[1].Status != statusError {
		t.Fatalf("%s second turn = %+v, want statusError (distinct from timeout)", fixtureToA, turns)
	}
	if turns := turnsBy(t, st.ID, fixtureToB); len(turns) != 2 || turns[1].Status != statusOK {
		t.Fatalf("%s second turn = %+v, want statusOK", fixtureToB, turns)
	}
	var allNotes []string
	for _, e := range mustTranscript(t, st.ID) {
		if strings.Contains(e.Text, "cli failure detail") {
			t.Errorf("private CLI failure leaked into transcript: %+v", e)
		}
		if e.Kind == "note" {
			allNotes = append(allNotes, e.Text)
		}
	}
	wantStop := fixtureToA + " did not answer this message: its turn stopped."
	if len(allNotes) != 2 || allNotes[0] != wantTimeout || allNotes[1] != wantStop {
		t.Fatalf("notes = %q, want [%q, %q]", allNotes, wantTimeout, wantStop)
	}
}

// TEMP-LIMIT A-257: team members using opencode remain available for 1:1
// direct chat (and keep the single-To direct-only redirect) while being excluded
// from new group To and Cc in both HTTP and CLI creation paths, matched by
// member tool metadata rather than name substrings.
func TestLocalChatExcludesOpencode(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)
	t.Setenv(meetDepthEnv, "")
	t.Chdir(t.TempDir())
	withFakeAgent(t, "synthetic answer")

	const (
		opencodeOpaque    = "quiet-fox"
		opencodeLookalike = "opencode-lookalike"
	)
	cat := fleet.New()
	if err := cat.SaveAgent(fleet.Agent{Name: opencodeOpaque, Nick: "Fox", Tool: "opencode", Model: "kimi-k2.6"}); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveAgent(fleet.Agent{Name: opencodeLookalike, Nick: "OpenCode Lookalike", Tool: "claude", Model: "sonnet5"}); err != nil {
		t.Fatal(err)
	}
	bindings := `{"bindings":["` + fixtureToA + `","` + fixtureToB + `","` + fixtureCc + `","` + fixtureOutsider + `","` + opencodeOpaque + `","` + opencodeLookalike + `"]}`
	if err := os.WriteFile(filepath.Join(os.Getenv("BASHY_HOME"), "fleet", "pool", "settings.json"), []byte(bindings), 0o600); err != nil {
		t.Fatal(err)
	}

	srv := serveTest(t)

	// Team members using opencode are refused in both To and Cc (by canonical name
	// or nickname), even when their name carries no "opencode" substring.
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"ring-opencode-in-to", map[string]any{"chat_to": []string{fixtureToA, fixtureOutsider}}},
		{"opaque-opencode-in-to", map[string]any{"chat_to": []string{fixtureToA, opencodeOpaque}}},
		{"nick-opencode-in-to", map[string]any{"chat_to": []string{"Fox", fixtureToA}}},
		{"ring-opencode-in-cc", map[string]any{"chat_to": []string{fixtureToA}, "chat_cc": []string{fixtureOutsider}}},
		{"opaque-opencode-in-cc", map[string]any{"chat_to": []string{fixtureToA}, "chat_cc": []string{opencodeOpaque}}},
		{"nick-opencode-in-cc", map[string]any{"chat_to": []string{fixtureToA}, "chat_cc": []string{"Fox"}}},
	} {
		msg := refuseChatRoomForTest(t, srv, tc.body)
		if !strings.Contains(msg, "opencode") {
			t.Errorf("%s: refusal = %q, want opencode exclusion reason", tc.name, msg)
		}
	}

	// Single-To with no Cc keeps the direct-only redirect even for an opencode team member.
	for _, single := range []string{fixtureOutsider, opencodeOpaque, "Fox"} {
		msg := refuseChatRoomForTest(t, srv, map[string]any{"chat_to": []string{single}})
		if !strings.Contains(msg, "direct chat") {
			t.Errorf("single-To %q refusal = %q, want direct-chat redirect", single, msg)
		}
	}

	// CLI creation enforces the same rule in parseChatRoster.
	runOpen := func(args ...string) error {
		t.Helper()
		cmd := newOpenCmd()
		var out, errOut bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&errOut)
		cmd.SetArgs(args)
		return cmd.Execute()
	}
	if err := runOpen("--chat-to", fixtureToA, "--chat-to", opencodeOpaque, "--json"); err == nil || !strings.Contains(err.Error(), "opencode") {
		t.Fatalf("CLI opencode in To = %v, want opencode exclusion", err)
	}
	if err := runOpen("--chat-to", fixtureToA, "--chat-cc", opencodeOpaque, "--json"); err == nil || !strings.Contains(err.Error(), "opencode") {
		t.Fatalf("CLI opencode in Cc = %v, want opencode exclusion", err)
	}
	if err := runOpen("--chat-to", opencodeOpaque, "--json"); err == nil || !strings.Contains(err.Error(), "direct chat") {
		t.Fatalf("CLI single opencode To = %v, want direct-chat redirect", err)
	}

	// A team member whose name/nick contains "opencode" but uses claude is NOT filtered.
	st := createChatRoomForTest(t, srv, "No substring false positive", []string{fixtureToA, opencodeLookalike}, []string{fixtureCc})
	if got := strings.Join(st.ChatTo, ","); got != fixtureToA+","+opencodeLookalike {
		t.Fatalf("chat_to = %q, want %s,%s", got, fixtureToA, opencodeLookalike)
	}

	// 1:1 direct chat for the opencode team member remains available.
	dm, err := dmRoomFor(opencodeOpaque, fixtureHuman)
	if err != nil {
		t.Fatalf("1:1 direct chat for opencode member failed: %v", err)
	}
	if dm == nil || dm.ID == "" {
		t.Fatalf("expected valid 1:1 dm room for %s", opencodeOpaque)
	}
}

// ChatRoom names the owner's conversations for a host's access decision: a
// group chat room and a private chat are conversations, an ordinary meeting
// is not, and a room that cannot be read counts as one (fail closed).
func TestChatRoomNamesConversations(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASHY_MEET_DIR", dir)
	write := func(id, state string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(dir, id), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, id, "state.json"), []byte(state), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("g-one", `{"schema":"bashy-meet-v1","id":"g-one","topic":"t","chat_to":["a","b"],"human":"p","status":"open"}`)
	write("dm-one", `{"schema":"bashy-meet-v1","id":"dm-one","name":"dm-p-assistant","dm_role":"assistant","human":"p","status":"open"}`)
	write("m-one", `{"schema":"bashy-meet-v1","id":"m-one","topic":"t","human":"p","status":"open"}`)
	write("broken", `{not json`)
	for ref, want := range map[string]bool{"g-one": true, "dm-one": true, "m-one": false, "broken": true, "missing": true, "": true} {
		if got := ChatRoom(ref); got != want {
			t.Errorf("ChatRoom(%q) = %v, want %v", ref, got, want)
		}
	}
}

// A-274 (8c3ab167de1b part 2): in a group, @name in a person's message calls
// exactly the named To members for this message, by agent id or by the name
// people see, in any case; the others read and stay silent, and the next
// message without @name goes to the To line as before. An unknown or Cc
// @name (the owner dropped Cc) and an e-mail address are plain text: the To
// line answers. An agent's own @name starts nobody
// (TestRoomAgentReplyStartsNoOtherAgent).
func TestRoomMentionCallsOne(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)
	withFakeAgent(t, "mention answer")
	old := mentionNick
	t.Cleanup(func() { mentionNick = old })
	mentionNick = func() func(string) string {
		return func(seat string) string { return map[string]string{fixtureToA: "Sasha", fixtureToB: "Reed"}[seat] }
	}
	srv := serveTest(t)
	st := createChatRoomForTest(t, srv, "", []string{fixtureToA, fixtureToB}, []string{fixtureCc})
	post := func(text string) Event {
		t.Helper()
		resp, raw := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": text})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("post %q: %d (%s)", text, resp.StatusCode, raw)
		}
		var ev Event
		if err := json.Unmarshal(raw, &ev); err != nil {
			t.Fatal(err)
		}
		awaitAnswers(t, &st)
		return ev
	}
	turns := func() string {
		n := func(seat string) string { return strconv.Itoa(len(turnsBy(t, st.ID, seat))) }
		return n(fixtureToA) + "," + n(fixtureToB) + "," + n(fixtureCc)
	}
	line := func(ev Event) string { return strings.Join(append([]string{ev.To}, ev.AlsoTo...), ",") }
	everyone := fixtureToA + "," + fixtureToB

	for i, c := range []struct{ text, line, turns string }{
		{"@" + strings.ToUpper(fixtureToB) + " only you, please.", fixtureToB, "0,1,0"},
		{"And you, @sasha?", fixtureToA, "1,1,0"},
		{"Back to everyone.", everyone, "2,2,0"},
		{"@nobody-here and mail " + fixtureToA + "@example.com", everyone, "3,3,0"},
		{"@" + fixtureCc + " what about you", everyone, "4,4,0"},
		{"@Reed and @SASHA and @reed", fixtureToB + "," + fixtureToA, "5,5,0"},
	} {
		if ev := post(c.text); line(ev) != c.line || turns() != c.turns {
			t.Fatalf("%d %q: line %q turns %s, want %q and %s", i, c.text, line(ev), turns(), c.line, c.turns)
		}
	}
	seats, unknown := chatMentions(&st, "hi @"+fixtureToA+", @ghost. x@"+fixtureToB+" (@Reed) @"+fixtureCc)
	if strings.Join(seats, ",") != fixtureToA+","+fixtureToB || strings.Join(unknown, ",") != "ghost,"+fixtureCc {
		t.Fatalf("chatMentions = %v %v", seats, unknown)
	}
}
