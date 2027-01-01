package meet

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/agentmem"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/role"
)

func TestRoleDMKeepsRoomAndBriefAcrossHandover(t *testing.T) {
	dmEnv(t)
	t.Setenv("USER", "zoe") // The human sorts after the role in an agent DM.
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	holder := "codex"
	oldRoles := bus.HostRoles
	bus.HostRoles = func() []bus.HostRole {
		return []bus.HostRole{{Label: "steward", Topic: "steward.host", Holder: holder}}
	}
	t.Cleanup(func() { bus.HostRoles = oldRoles })

	key, err := agentmem.ParseKey("dm:zoe:steward")
	if err != nil {
		t.Fatal(err)
	}
	memory, err := agentmem.Open("", key)
	if err != nil {
		t.Fatal(err)
	}
	if err := memory.AppendNote("private preference", "zoe"); err != nil {
		t.Fatal(err)
	}
	claimSeat(t, "codex", "steward", "/tmp/fake-steward-codex.sock")
	pushed := captureSteer(t)
	invoked := make(chan chat.Options, 2)
	oldInvoke := invokeRelayDM
	invokeRelayDM = func(_ context.Context, opt chat.Options, _ chat.Runner) (chat.Result, error) {
		invoked <- opt
		return chat.Result{Output: "second answer"}, nil
	}
	t.Cleanup(func() { invokeRelayDM = oldInvoke })

	h := newServeHandler(context.Background(), MountOptions{})
	send := func(text string) {
		t.Helper()
		payload, _ := json.Marshal(map[string]string{"text": text})
		w := meetAPIRequest(t, h, http.MethodPost, "/api/dms/steward/messages", string(payload))
		if w.Code != http.StatusAccepted {
			t.Fatalf("send status=%d body=%s", w.Code, w.Body.String())
		}
	}
	send("first question")
	if len(*pushed) != 1 || !strings.HasPrefix((*pushed)[0], "## Notes\n\n") ||
		!strings.Contains((*pushed)[0], role.DeliveryBrief) || !strings.Contains((*pushed)[0], "private preference") || !strings.HasSuffix((*pushed)[0], "first question") {
		t.Fatalf("live role prompt = %q", *pushed)
	}
	st, err := roomOf("dm-zoe-steward")
	if err != nil || st.DMRole != "steward" {
		t.Fatalf("role room = %+v, %v", st, err)
	}
	mail, _, _, _, err := UnreadRecords(st.ID, "codex", 0)
	if err != nil || len(mail) != 1 || !strings.HasPrefix(mail[0].Event.Text, "## Notes\n\n") ||
		!strings.Contains(mail[0].Event.Text, role.DeliveryBrief) || !strings.HasSuffix(mail[0].Event.Text, "first question") {
		t.Fatalf("role inbox = %+v, %v", mail, err)
	}
	if _, err := PostAs(st.ID, "codex", "", "first answer"); err != nil {
		t.Fatal(err)
	}
	holder = "opencode"
	send("second question")

	select {
	case opt := <-invoked:
		if opt.Agent != "opencode" || !strings.HasPrefix(opt.Instruction, "## Notes\n\n") ||
			!strings.Contains(opt.Instruction, role.DeliveryBrief) || !strings.Contains(opt.Instruction, "codex: first answer") ||
			strings.Count(opt.Instruction, "second question") != 1 ||
			!strings.HasSuffix(opt.Instruction, "second question") {
			t.Fatalf("one-shot role prompt for %q = %q", opt.Agent, opt.Instruction)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the new holder did not receive the turn")
	}
	// The one-shot holds this lock through the final append.
	lock := relayDMLock(st.ID)
	lock.Lock()
	lock.Unlock()
	index, err := memory.LoadIndex()
	if err != nil || !slices.Equal(index.Rooms, []string{st.ID}) {
		t.Fatalf("memory rooms = %v, %v", index.Rooms, err)
	}
	events, err := readRoomTranscript(st.ID)
	if err != nil || len(events) != 4 || events[0].To != "steward" ||
		events[0].Text != "first question" || events[2].To != "steward" ||
		events[2].Text != "second question" || events[3].Speaker != "opencode" {
		t.Fatalf("role transcript = %+v, %v", events, err)
	}
	rooms, err := listSessions()
	if err != nil || len(rooms) != 1 || rooms[0].ID != st.ID {
		t.Fatalf("rooms = %+v, %v", rooms, err)
	}
	select {
	case extra := <-invoked:
		t.Fatalf("unexpected additional one-shot for %q", extra.Agent)
	default:
	}
}

func TestRoleDMStartsStewardWhenNoHolder(t *testing.T) {
	dmEnv(t)
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	holder := ""
	oldRoles := bus.HostRoles
	bus.HostRoles = func() []bus.HostRole {
		return []bus.HostRole{{Label: "steward", Topic: "steward.host", Holder: holder}}
	}
	t.Cleanup(func() { bus.HostRoles = oldRoles })
	var got PermanentRoleStartRequest
	calls := 0
	oldStart := StartPermanentRole
	StartPermanentRole = func(_ context.Context, req PermanentRoleStartRequest) error {
		calls++
		got = req
		holder = "codex"
		if _, err := EnsurePermanentRoleRoom(req.Room, req.Role, "codex", CreateOptions{
			Participants: []string{"codex"}, Out: OutStore,
		}); err != nil {
			return err
		}
		claimSeat(t, "codex", "steward", "/tmp/fake-steward-codex.sock")
		return nil
	}
	t.Cleanup(func() { StartPermanentRole = oldStart })
	pushed := captureSteer(t)
	refuseOneShotDM(t)

	h := newServeHandler(context.Background(), MountOptions{})
	w := meetAPIRequest(t, h, http.MethodPost, "/api/dms/steward/messages", `{"text":"hello steward"}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if calls != 1 || got.Room != "steward" || got.Role != "steward" {
		t.Fatalf("start calls=%d req=%+v, want once for steward/steward", calls, got)
	}
	if len(*pushed) != 1 || !strings.Contains((*pushed)[0], "hello steward") {
		t.Fatalf("new holder was not queued the message: pushed=%v", *pushed)
	}
	st, err := roomOf("dm-tester-steward")
	if err != nil {
		t.Fatal(err)
	}
	mail, _, _, _, err := UnreadRecords(st.ID, "codex", 0)
	if err != nil || len(mail) != 1 || !strings.HasSuffix(mail[0].Event.Text, "hello steward") {
		t.Fatalf("queued mail for new holder = %+v, %v", mail, err)
	}
}

func TestRoleDMNoHolderWithoutHookRepliesWithRemedy(t *testing.T) {
	dmEnv(t)
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	oldRoles := bus.HostRoles
	bus.HostRoles = func() []bus.HostRole {
		return []bus.HostRole{{Label: "steward", Topic: "steward.host"}}
	}
	t.Cleanup(func() { bus.HostRoles = oldRoles })
	oldStart := StartPermanentRole
	StartPermanentRole = nil
	t.Cleanup(func() { StartPermanentRole = oldStart })
	refuseOneShotDM(t)

	h := newServeHandler(context.Background(), MountOptions{})
	w := meetAPIRequest(t, h, http.MethodPost, "/api/dms/steward/messages", `{"text":"hello steward"}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	for _, want := range []string{"bashy steward start", "enable the steward service unit"} {
		if !strings.Contains(w.Body.String(), want) {
			t.Fatalf("response %s does not contain remedy %q", w.Body.String(), want)
		}
	}
	own := meetAPIRequest(t, h, http.MethodGet, "/api/dms/steward", "")
	if own.Code != http.StatusOK || !strings.Contains(own.Body.String(), "hello steward") ||
		!strings.Contains(own.Body.String(), "bashy steward start") ||
		!strings.Contains(own.Body.String(), "enable the steward service unit") {
		t.Fatalf("chat does not show the remedy: status=%d body=%s", own.Code, own.Body.String())
	}
}

func TestRoleDMStartFailureRepliesWithRemedy(t *testing.T) {
	dmEnv(t)
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	oldRoles := bus.HostRoles
	bus.HostRoles = func() []bus.HostRole {
		return []bus.HostRole{{Label: "steward", Topic: "steward.host"}}
	}
	t.Cleanup(func() { bus.HostRoles = oldRoles })
	calls := 0
	oldStart := StartPermanentRole
	StartPermanentRole = func(context.Context, PermanentRoleStartRequest) error {
		calls++
		return errors.New("boom")
	}
	t.Cleanup(func() { StartPermanentRole = oldStart })
	refuseOneShotDM(t)

	h := newServeHandler(context.Background(), MountOptions{})
	w := meetAPIRequest(t, h, http.MethodPost, "/api/dms/steward/messages", `{"text":"hello steward"}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if calls != 1 {
		t.Fatalf("start calls=%d, want 1", calls)
	}
	own := meetAPIRequest(t, h, http.MethodGet, "/api/dms/steward", "")
	if own.Code != http.StatusOK || !strings.Contains(own.Body.String(), "bashy steward start") ||
		!strings.Contains(own.Body.String(), "enable the steward service unit") {
		t.Fatalf("chat does not show the remedy after start failure: status=%d body=%s", own.Code, own.Body.String())
	}
}

func TestRoleDMHTTPIsPrivateToTheHuman(t *testing.T) {
	dmEnv(t)
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	h := newServeHandler(context.Background(), MountOptions{})
	st, err := ensureRelayDM("steward", "tester")
	if err != nil {
		t.Fatal(err)
	}
	if err := appendRelayDMRoomEvent(st.room, "steward", relayDMEvent{
		Speaker: "tester", Role: "human", Text: "private question",
	}); err != nil {
		t.Fatal(err)
	}
	own := meetAPIRequest(t, h, http.MethodGet, "/api/dms/steward", "")
	if own.Code != http.StatusOK || !strings.Contains(own.Body.String(), "private question") {
		t.Fatalf("owner status=%d body=%s", own.Code, own.Body.String())
	}
	t.Setenv("USER", "other")
	other := meetAPIRequest(t, h, http.MethodGet, "/api/dms/steward", "")
	if other.Code != http.StatusOK || strings.Contains(other.Body.String(), "private question") {
		t.Fatalf("other user status=%d body=%s", other.Code, other.Body.String())
	}
	for _, path := range []string{"/api/rooms/" + st.room.ID, "/observe?room=" + st.room.ID} {
		w := meetAPIRequest(t, h, http.MethodGet, path, "")
		if w.Code != http.StatusNotFound {
			t.Fatalf("%s status=%d body=%s", path, w.Code, w.Body.String())
		}
	}
}

// REGRESSION (sprint 776 real-agent test): the seat on the board was held by
// the session that CLAIMED it, while `steward start` had put codex in the
// shared room as the role holder. The private chat routed to the claimer and
// failed with "agent CLI not found". The room's role holder wins.
func TestRoleDMRoutesToRoomHolderNotSeatClaimer(t *testing.T) {
	dmEnv(t)
	t.Setenv("USER", "zoe")
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	oldRoles := bus.HostRoles
	bus.HostRoles = func() []bus.HostRole {
		return []bus.HostRole{{Label: "steward", Topic: "steward.host", Holder: "claude-claimer"}}
	}
	t.Cleanup(func() { bus.HostRoles = oldRoles })
	if _, err := EnsurePermanentRoleRoom("steward", "steward", "codex", CreateOptions{Topic: "Steward", Out: OutStore}); err != nil {
		t.Fatal(err)
	}
	invoked := make(chan chat.Options, 1)
	oldInvoke := invokeRelayDM
	invokeRelayDM = func(_ context.Context, opt chat.Options, _ chat.Runner) (chat.Result, error) {
		invoked <- opt
		return chat.Result{Output: "ok"}, nil
	}
	t.Cleanup(func() { invokeRelayDM = oldInvoke })

	h := newServeHandler(context.Background(), MountOptions{})
	w := meetAPIRequest(t, h, http.MethodPost, "/api/dms/steward/messages", `{"text":"hello"}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("send status=%d body=%s", w.Code, w.Body.String())
	}
	select {
	case opt := <-invoked:
		if opt.Agent != "codex" {
			t.Fatalf("turn went to %q, want the room's holder codex", opt.Agent)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no turn was run")
	}
	st, err := roomOf("dm-zoe-steward")
	if err != nil {
		t.Fatal(err)
	}
	lock := relayDMLock(st.ID)
	lock.Lock()
	lock.Unlock()
}
