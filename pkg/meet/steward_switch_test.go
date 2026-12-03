package meet

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

type fakeSwitchHook struct {
	calls int
	role  string
	agent string
	room  string
	err   error
}

func installFakeSwitch(t *testing.T, hook *fakeSwitchHook) {
	t.Helper()
	old := SwitchPermanentRole
	SwitchPermanentRole = func(ctx context.Context, role, agent string) error {
		hook.calls++
		hook.room = SwitchReplyRoom(ctx)
		hook.role, hook.agent = role, agent
		return hook.err
	}
	t.Cleanup(func() { SwitchPermanentRole = old })
}

func stewardRoomForSwitch(t *testing.T) *State {
	t.Helper()
	permanentTestStore(t)
	st, err := EnsurePermanentRoom("steward", CreateOptions{Topic: "Steward", Out: OutStore})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestStewardSwitchOwnerCallsHookOnce(t *testing.T) {
	st := stewardRoomForSwitch(t)
	hook := &fakeSwitchHook{}
	installFakeSwitch(t, hook)

	reply, err := PostAs(st.ID, "tester", "steward", "switch to new-agent")
	if err != nil {
		t.Fatal(err)
	}
	if hook.calls != 1 || hook.role != "steward" || hook.agent != "new-agent" {
		t.Fatalf("hook calls=%d role=%q agent=%q, want once with (steward, new-agent)", hook.calls, hook.role, hook.agent)
	}
	if !strings.Contains(reply.Text, "new-agent") {
		t.Fatalf("reply = %q, want it to name the new agent", reply.Text)
	}
	// REGRESSION (sprint 776 real-agent test): the reply said "switched" before
	// the switch ran, and its failure was posted elsewhere. The reply must say
	// the switch is in progress, and the hook must learn where to report.
	if strings.Contains(reply.Text, "switched to") || !strings.Contains(reply.Text, "will be posted here") {
		t.Fatalf("reply = %q, want an in-progress reply that promises the outcome here", reply.Text)
	}
	if hook.room != st.ID {
		t.Fatalf("hook reply room = %q, want the requesting room %q", hook.room, st.ID)
	}
	events, err := readRoomTranscript(st.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range events {
		if e.Speaker == "steward" && strings.Contains(e.Text, "new-agent") {
			found = true
		}
	}
	if !found {
		t.Fatalf("transcript has no steward reply naming the new agent: %+v", events)
	}
}

func TestStewardSwitchAtMentionForm(t *testing.T) {
	st := stewardRoomForSwitch(t)
	hook := &fakeSwitchHook{}
	installFakeSwitch(t, hook)

	if _, err := PostAs(st.ID, "tester", "", "@steward switch other-agent"); err != nil {
		t.Fatal(err)
	}
	if hook.calls != 1 || hook.agent != "other-agent" {
		t.Fatalf("hook calls=%d agent=%q, want once with other-agent", hook.calls, hook.agent)
	}
}

func TestStewardSwitchViaAddress(t *testing.T) {
	st := stewardRoomForSwitch(t)
	hook := &fakeSwitchHook{}
	installFakeSwitch(t, hook)

	reply, err := Address(context.Background(), st.ID, "@steward", "switch to addressed-agent")
	if err != nil {
		t.Fatal(err)
	}
	if hook.calls != 1 || hook.role != "steward" || hook.agent != "addressed-agent" {
		t.Fatalf("hook calls=%d role=%q agent=%q", hook.calls, hook.role, hook.agent)
	}
	if !strings.Contains(reply.Text, "addressed-agent") {
		t.Fatalf("reply = %q", reply.Text)
	}
}

func TestStewardSwitchNonOwnerRefused(t *testing.T) {
	st := stewardRoomForSwitch(t)
	hook := &fakeSwitchHook{}
	installFakeSwitch(t, hook)

	reply, err := PostAs(st.ID, "mallory", "steward", "switch to evil-agent")
	if err != nil {
		t.Fatal(err)
	}
	if hook.calls != 0 {
		t.Fatalf("non-owner switch ran the hook %d times", hook.calls)
	}
	if !strings.Contains(reply.Text, "only the room owner") {
		t.Fatalf("refusal reply = %q, want a clear owner refusal", reply.Text)
	}
	events, err := readRoomTranscript(st.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if strings.Contains(e.Text, "switched to evil-agent") {
			t.Fatalf("non-owner switch was carried out: %+v", events)
		}
	}
}

func TestStewardSwitchNilHookRefused(t *testing.T) {
	st := stewardRoomForSwitch(t)
	old := SwitchPermanentRole
	SwitchPermanentRole = nil
	t.Cleanup(func() { SwitchPermanentRole = old })

	reply, err := PostAs(st.ID, "tester", "steward", "switch to any-agent")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reply.Text, "not supported by this host") {
		t.Fatalf("nil-hook reply = %q, want 'not supported by this host'", reply.Text)
	}
}

func TestStewardSwitchHookErrorReported(t *testing.T) {
	st := stewardRoomForSwitch(t)
	hook := &fakeSwitchHook{err: context.DeadlineExceeded}
	installFakeSwitch(t, hook)

	reply, err := PostAs(st.ID, "tester", "steward", "switch to slow-agent")
	if err != nil {
		t.Fatal(err)
	}
	if hook.calls != 1 {
		t.Fatalf("hook calls=%d, want 1", hook.calls)
	}
	if !strings.Contains(reply.Text, "failed") || !strings.Contains(reply.Text, "slow-agent") {
		t.Fatalf("error reply = %q, want the failed switch named", reply.Text)
	}
}

func TestStewardSwitchInRoleDM(t *testing.T) {
	dmEnv(t)
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	hook := &fakeSwitchHook{}
	installFakeSwitch(t, hook)

	dm, err := ensureRelayDM("steward", "tester")
	if err != nil {
		t.Fatal(err)
	}
	if dm.room.DMRole != "steward" {
		t.Fatalf("dm room role = %q, want steward", dm.room.DMRole)
	}
	reply, err := PostAs(dm.room.ID, "tester", "steward", "switch dm-agent")
	if err != nil {
		t.Fatal(err)
	}
	if hook.calls != 1 || hook.role != "steward" || hook.agent != "dm-agent" {
		t.Fatalf("hook calls=%d role=%q agent=%q, want once with (steward, dm-agent)", hook.calls, hook.role, hook.agent)
	}
	if !strings.Contains(reply.Text, "dm-agent") {
		t.Fatalf("reply = %q", reply.Text)
	}

	// A non-owner posting the same command into this private chat is refused.
	hook.calls = 0
	refusal, err := PostAs(dm.room.ID, "mallory", "steward", "switch to evil-agent")
	if err != nil {
		t.Fatal(err)
	}
	if hook.calls != 0 {
		t.Fatalf("non-owner DM switch ran the hook %d times", hook.calls)
	}
	if !strings.Contains(refusal.Text, "only the room owner") {
		t.Fatalf("DM refusal = %q, want a clear owner refusal", refusal.Text)
	}
}

func TestStewardSwitchInRoleDMOverHTTP(t *testing.T) {
	dmEnv(t)
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	hook := &fakeSwitchHook{}
	installFakeSwitch(t, hook)
	refuseOneShotDM(t)

	h := newServeHandler(context.Background(), MountOptions{})
	payload, _ := json.Marshal(map[string]string{"text": "switch to http-agent"})
	w := meetAPIRequest(t, h, http.MethodPost, "/api/dms/steward/messages", string(payload))
	if w.Code != http.StatusAccepted {
		t.Fatalf("dm switch status=%d body=%s", w.Code, w.Body.String())
	}
	if hook.calls != 1 || hook.role != "steward" || hook.agent != "http-agent" {
		t.Fatalf("hook calls=%d role=%q agent=%q, want once with (steward, http-agent)", hook.calls, hook.role, hook.agent)
	}
	if !strings.Contains(w.Body.String(), "http-agent") {
		t.Fatalf("dm switch response = %s, want the outcome reply", w.Body.String())
	}
	st, err := roomOf("dm-tester-steward")
	if err != nil {
		t.Fatal(err)
	}
	events, err := readRoomTranscript(st.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range events {
		if e.Speaker == "steward" && strings.Contains(e.Text, "http-agent") {
			found = true
		}
	}
	if !found {
		t.Fatalf("dm transcript has no steward switch reply: %+v", events)
	}
}

func TestStewardSwitchOrdinaryTextIsNotACommand(t *testing.T) {
	st := stewardRoomForSwitch(t)
	hook := &fakeSwitchHook{}
	installFakeSwitch(t, hook)

	if _, err := PostAs(st.ID, "tester", "steward", "please switch to the agenda"); err != nil {
		t.Fatal(err)
	}
	if hook.calls != 0 {
		t.Fatalf("ordinary text ran the hook %d times", hook.calls)
	}
}
