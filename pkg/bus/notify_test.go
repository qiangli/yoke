package bus

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/coreutils/pkg/schedule"
	"github.com/qiangli/yoke/pkg/room"
)

func runNotifyCommand(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	cmd := NewNotifyCmd()
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), errOut.String(), err
}

func withNotifyTargets(t *testing.T, agents ...string) {
	t.Helper()
	oldNames, oldResolve, oldRoles := FleetNames, FleetResolveName, HostRoles
	FleetNames = func() []string { return agents }
	FleetResolveName = func(s string) string { return s }
	HostRoles = func() []HostRole {
		return []HostRole{{Label: "steward", Topic: "steward.host-1"}}
	}
	t.Cleanup(func() {
		FleetNames, FleetResolveName, HostRoles = oldNames, oldResolve, oldRoles
	})
}

func TestNotifyPublishesOneSubjectOnlyBusNotification(t *testing.T) {
	isolate(t)
	withNotifyTargets(t, "alice")
	_, errOut, err := runNotifyCommand(t, "--as", "scheduler", "alice", "meet 3 — your turn")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errOut, StateUnverified) {
		t.Fatalf("receipt = %q", errOut)
	}
	events, err := room.Timeline(0)
	if err != nil || len(events) != 1 {
		t.Fatalf("timeline = %+v, %v", events, err)
	}
	e := events[0]
	if e.Type != room.EventNotify || e.Principal != "scheduler" || e.To != "alice" || e.Body != "meet 3 — your turn" {
		t.Fatalf("notification = %+v", e)
	}
	if e.Topic != "" || e.Room != "" {
		t.Fatalf("notify invented parallel addressing fields: %+v", e)
	}
}

func TestNotifyAcceptsCanonicalToFlag(t *testing.T) {
	isolate(t)
	withNotifyTargets(t, "alice")
	if _, _, err := runNotifyCommand(t, "--as", "scheduler", "--to", "alice", "gate finished"); err != nil {
		t.Fatal(err)
	}
	events, _ := room.Timeline(0)
	if len(events) != 1 || events[0].To != "alice" || events[0].Body != "gate finished" {
		t.Fatalf("--to notification = %+v", events)
	}
}

func TestNotifyRefusesOverlongSubjectWithoutTruncatingOrWriting(t *testing.T) {
	isolate(t)
	withNotifyTargets(t, "alice")
	subject := strings.Repeat("x", MaxNotifySubjectBytes+1)
	_, _, err := runNotifyCommand(t, "--as", "scheduler", "alice", subject)
	if err == nil || !strings.Contains(err.Error(), "refused, not truncated") {
		t.Fatalf("overlong subject returned %v", err)
	}
	events, _ := room.Timeline(0)
	if len(events) != 0 {
		t.Fatalf("refused subject was written: %+v", events)
	}
}

func TestNotifyRefusesBodiesAndExtraOperands(t *testing.T) {
	isolate(t)
	withNotifyTargets(t, "alice")
	for _, args := range [][]string{
		{"--as", "scheduler", "alice", "subject\nbody"},
		{"--as", "scheduler", "alice", "unquoted", "body"},
		{"--as", "scheduler", "--to", "alice", "alice", "subject"},
	} {
		if _, _, err := runNotifyCommand(t, args...); err == nil {
			t.Fatalf("notify %q accepted a body or duplicate address", args)
		}
	}
	events, _ := room.Timeline(0)
	if len(events) != 0 {
		t.Fatalf("invalid notification was written: %+v", events)
	}
}

func TestNotifyUnresolvableTargetReportsFailedAndWritesNothing(t *testing.T) {
	isolate(t)
	withNotifyTargets(t, "alice")
	_, _, err := runNotifyCommand(t, "--as", "scheduler", "no-such-recipient-s973", "gate finished")
	if err == nil || !strings.Contains(err.Error(), StateFailed) {
		t.Fatalf("unresolvable target returned %v", err)
	}
	events, _ := room.Timeline(0)
	if len(events) != 0 {
		t.Fatalf("failed target was written: %+v", events)
	}
}

func TestNotifyRequiresAnAttributedSender(t *testing.T) {
	isolate(t)
	withNotifyTargets(t, "alice")
	t.Setenv("BASHY_PRINCIPAL", "")
	// An injected instance identity would attribute the sender where no
	// principal does; this scenario is the empty-handed one.
	t.Setenv("BASHY_INSTANCE", "")
	t.Setenv("USER", "")
	t.Setenv("LOGNAME", "")
	_, _, err := runNotifyCommand(t, "alice", "gate finished")
	if err == nil || !strings.Contains(err.Error(), "sender identity is required") {
		t.Fatalf("unattributed notify returned %v", err)
	}
	events, _ := room.Timeline(0)
	if len(events) != 0 {
		t.Fatalf("unattributed notification was written: %+v", events)
	}
}

func TestNotifyRoleUsesStableAddressAndAcceptedReceipt(t *testing.T) {
	isolate(t)
	withNotifyTargets(t, "alice")
	_, errOut, err := runNotifyCommand(t, "--as", "scheduler", "steward", "nightly backup failed")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errOut, StateAccepted) || !strings.Contains(errOut, "steward") {
		t.Fatalf("role receipt = %q", errOut)
	}
	events, _ := room.Timeline(0)
	if len(events) != 1 || events[0].To != "steward.host-1" {
		t.Fatalf("role notification = %+v", events)
	}
}

func TestNotifyReceiptUsesCanonicalQueuedAndJSONState(t *testing.T) {
	isolate(t)
	withNotifyTargets(t, "alice")
	if err := writeCursor("alice", 0); err != nil {
		t.Fatal(err)
	}
	out, _, err := runNotifyCommand(t, "--as", "scheduler", "--json", "alice", "gate finished")
	if err != nil {
		t.Fatal(err)
	}
	var got NotifyReceipt
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("notify --json: %v\n%s", err, out)
	}
	if got.State != StateQueued || got.To != "alice" || got.Subject != "gate finished" || got.Principal != "scheduler" {
		t.Fatalf("receipt = %+v", got)
	}
}

func TestScheduleNotifyCapturesPrincipalInFireCommand(t *testing.T) {
	isolate(t)
	state := t.TempDir() + "/schedule.json"
	t.Setenv("BASHY_SCHEDULE_STATE", state)
	id, err := ScheduleNotify("scheduler", "alice", "wake up", time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := schedule.NewStore(state).LoadJobs()
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs = %+v, err=%v", jobs, err)
	}
	job := jobs[0]
	if job.ID != id || len(job.Command) < 4 || job.Command[1] != "notify" || job.Command[2] != "--as" || job.Command[3] != "scheduler" {
		t.Fatalf("scheduled command = %#v", job.Command)
	}
	if !job.EnvSet {
		t.Fatal("scheduled notification did not capture its environment")
	}
}

func TestNotifyResolvesARecipientKnownOnlyToTheBusCursor(t *testing.T) {
	isolate(t)
	withNotifyTargets(t)
	if err := writeCursor("bus-only", 0); err != nil {
		t.Fatal(err)
	}
	_, errOut, err := runNotifyCommand(t, "--as", "scheduler", "bus-only", "check the gate")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errOut, StateQueued) {
		t.Fatalf("bus-only receipt = %q", errOut)
	}
	events, _ := room.Timeline(0)
	if len(events) != 1 || events[0].To != "bus-only" {
		t.Fatalf("bus-only notification = %+v", events)
	}
}

func TestNotifyJSONFailureIsNonzeroAndMachineReadable(t *testing.T) {
	isolate(t)
	withNotifyTargets(t, "alice")
	_, errOut, err := runNotifyCommand(t, "--as", "scheduler", "--json", "no-such-recipient-s973", "gate finished")
	if err == nil || !Reported(err) {
		t.Fatalf("JSON failure returned %v", err)
	}
	var got NotifyReceipt
	if uerr := json.Unmarshal([]byte(errOut), &got); uerr != nil {
		t.Fatalf("failure receipt is not JSON: %v\n%s", uerr, errOut)
	}
	if got.State != StateFailed || got.Error == "" {
		t.Fatalf("failure receipt = %+v", got)
	}
}

func TestNotifyRefusalNeverFallsBackToLabelCursor(t *testing.T) {
	for _, kind := range []string{"retired", "ambiguous"} {
		t.Run(kind, func(t *testing.T) {
			isolate(t)
			s := instStore(t)
			a := openEsme(t, s, "Ada")
			target, reason := "Ada", ReasonRetired
			if kind == "retired" {
				retire(t, s, a.UUID)
			} else {
				openEsme(t, s, "Bea")
				target, reason = "esme", ReasonAmbiguous
			}
			if err := writeCursor(target, 0); err != nil {
				t.Fatal(err)
			}
			asked := relaySpy(t)
			before := timelineHigh()
			for _, send := range []func() error{
				func() error { return NotifyEvent("tester", target, "hello") },
				func() error { _, _, err := runNotifyCommand(t, "--as", "tester", target, "hello"); return err },
			} {
				err := send()
				var re *RecipientError
				if !errors.As(err, &re) || re.Reason != reason || !Refusal(err) {
					t.Errorf("refusal = %v, want %s", err, reason)
				}
				hint := "its archived mail:"
				if kind == "ambiguous" {
					hint = "address one by label or UUID:"
				}
				if err == nil || !strings.Contains(err.Error(), hint) {
					t.Errorf("missing actionable lookup: %v", err)
				}
			}
			if timelineHigh() != before || len(*asked) != 0 {
				t.Fatalf("refused target posted or relayed: %v", *asked)
			}
		})
	}
}

func timelineLen(t *testing.T) int {
	t.Helper()
	events, err := room.Timeline(0)
	if err != nil {
		t.Fatal(err)
	}
	return len(events)
}

func TestNotifyMailboxSinkRelaysQueuedWithExactSubjectAndPrincipal(t *testing.T) {
	isolate(t)
	withNotifyTargets(t, "alice")
	sent, _ := wireRemote(t, nil)
	out, errOut, err := runNotifyCommand(t, "--as", "scheduler", "--json", "mb:plinth@noviwin1", "gate finished")
	if err != nil {
		t.Fatalf("%v %s", err, errOut)
	}
	var r NotifyReceipt
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	if r.State != StateQueued || r.State == StateRead || r.To != "plinth@noviwin1" || r.Principal != "scheduler" || r.Subject != "gate finished" {
		t.Fatalf("receipt = %+v", r)
	}
	if len(*sent) != 1 {
		t.Fatalf("relay got %d envelopes", len(*sent))
	}
	m := (*sent)[0]
	if m.To != "plinth@noviwin1" || m.Body != "gate finished" || m.Topic != "notify" || m.From != "tester@dragon" || m.FromURN == "" {
		t.Fatalf("envelope = %+v", m)
	}
}

func TestNotifyEventMailboxSinkQueuesAndKeepsLocalTargetsUnchanged(t *testing.T) {
	isolate(t)
	withNotifyTargets(t, "alice")
	sent, _ := wireRemote(t, nil)
	if err := NotifyEvent("scheduler", "mb:rafter@dragon", "backup done"); err != nil {
		t.Fatal(err)
	}
	if len(*sent) != 1 || (*sent)[0].Body != "backup done" || (*sent)[0].To != "rafter@dragon" {
		t.Fatalf("relay = %+v", *sent)
	}
	if err := NotifyEvent("scheduler", "alice", "local still local"); err != nil {
		t.Fatal(err)
	}
	if len(*sent) != 1 {
		t.Fatalf("local target leaked to relay: %+v", *sent)
	}
	events, _ := room.Timeline(0)
	last := events[len(events)-1]
	if last.Type != room.EventNotify || last.To != "alice" || last.Body != "local still local" {
		t.Fatalf("local notification = %+v", last)
	}
}

func TestNotifyMailboxSinkRefusalsPostNothing(t *testing.T) {
	isolate(t)
	withNotifyTargets(t, "alice", "twin")
	sent, _ := wireRemote(t, nil)
	for name, target := range map[string]string{
		"unknown":   "mb:ghost@dragon",
		"ambiguous": "mb:twin@",
		"no host":   "mb:plinth",
		"empty":     "mb:",
	} {
		if err := NotifyEvent("scheduler", target, "hi"); err == nil {
			t.Errorf("%s: want refusal", name)
		}
	}
	// A bare name the roster would match must not satisfy an explicit address
	// that names a different seat.
	RemoteResolve = func(string) (RemoteRoute, error) {
		return RemoteRoute{Participant: "other@dragon", Host: "dragon", Session: "s"}, nil
	}
	if err := NotifyEvent("scheduler", "mb:plinth@noviwin1", "hi"); err == nil {
		t.Error("mismatched route: want refusal")
	}
	// Ambiguity from the roster itself.
	RemoteResolve = func(string) (RemoteRoute, error) { return RemoteRoute{}, ErrRemoteAmbiguous }
	if err := NotifyEvent("scheduler", "mb:twin@dragon", "hi"); !errors.Is(err, ErrRemoteAmbiguous) {
		t.Errorf("ambiguous err = %v", err)
	}
	if len(*sent) != 0 || timelineLen(t) != 0 {
		t.Fatalf("refusals posted: relay %d, timeline %d", len(*sent), timelineLen(t))
	}
}

func TestNotifyMailboxSinkNoRelayRefusesWithoutPosting(t *testing.T) {
	isolate(t)
	withNotifyTargets(t, "alice")
	prevR, prevS := RemoteResolve, RemoteSend
	RemoteResolve, RemoteSend = nil, nil
	t.Cleanup(func() { RemoteResolve, RemoteSend = prevR, prevS })
	_, _, err := runNotifyCommand(t, "--as", "scheduler", "mb:plinth@noviwin1", "hi")
	if err == nil || !strings.Contains(err.Error(), "no relay") {
		t.Fatalf("err = %v", err)
	}
	if timelineLen(t) != 0 {
		t.Fatal("no-relay refusal posted locally")
	}
}

func TestNotifyMailboxSinkRelayRefusalAndLimitsPostNothing(t *testing.T) {
	isolate(t)
	withNotifyTargets(t, "alice")
	wireRemote(t, errors.New("503 relay down"))
	if err := NotifyEvent("scheduler", "mb:plinth@noviwin1", "hi"); err == nil || !strings.Contains(err.Error(), "nothing was posted") {
		t.Fatalf("relay refusal = %v", err)
	}
	sent, _ := wireRemote(t, nil)
	if err := NotifyEvent("scheduler", "mb:plinth@noviwin1", strings.Repeat("x", MaxNotifySubjectBytes+1)); err == nil || !strings.Contains(err.Error(), "refused, not truncated") {
		t.Fatalf("overlong = %v", err)
	}
	if err := NotifyEvent("anonymous", "mb:plinth@noviwin1", "hi"); err == nil {
		t.Fatal("anonymous principal accepted")
	}
	if _, _, err := runNotifyCommand(t, "--as", "scheduler", "--in", "5m", "mb:plinth@noviwin1", "hi"); err == nil {
		t.Fatal("--in accepted for a mailbox sink")
	}
	if len(*sent) != 0 || timelineLen(t) != 0 {
		t.Fatalf("refusals posted: relay %d, timeline %d", len(*sent), timelineLen(t))
	}
}

func clearNotifyHintEnv(t *testing.T) {
	t.Helper()
	t.Setenv("POSIXLY_CORRECT", "")
	t.Setenv("BASHY_HINTS", "")
	t.Setenv("BASHY_TELEMETRY_QUIET", "")
}

func TestNotifyScheduledEmitsEngineOffHintAndStoresJob(t *testing.T) {
	isolate(t)
	withNotifyTargets(t, "alice")
	clearNotifyHintEnv(t)
	state := t.TempDir() + "/schedule.json"
	t.Setenv("BASHY_SCHEDULE_STATE", state)

	out, errOut, err := runNotifyCommand(t, "--as", "scheduler", "--in", "5m", "alice", "check the gate")
	if err != nil {
		t.Fatalf("notify --in failed: %v", err)
	}
	if out != "" {
		t.Fatalf("stdout = %q, want empty", out)
	}
	if !strings.Contains(errOut, "scheduled: alice at ") {
		t.Fatalf("stderr = %q, want scheduled receipt", errOut)
	}
	if !strings.Contains(errOut, schedule.EngineOffHint) {
		t.Fatalf("stderr = %q, want engine-off hint %q", errOut, schedule.EngineOffHint)
	}
	jobs, err := schedule.NewStore(state).LoadJobs()
	if err != nil || len(jobs) != 1 {
		t.Fatalf("stored jobs = %+v, err=%v, want 1 job", jobs, err)
	}
}

func TestNotifyScheduledHintSuppressedByBashyHintsOff(t *testing.T) {
	isolate(t)
	withNotifyTargets(t, "alice")
	clearNotifyHintEnv(t)
	t.Setenv("BASHY_HINTS", "off")
	state := t.TempDir() + "/schedule.json"
	t.Setenv("BASHY_SCHEDULE_STATE", state)

	out, errOut, err := runNotifyCommand(t, "--as", "scheduler", "--in", "5m", "alice", "check the gate")
	if err != nil {
		t.Fatalf("notify --in failed: %v", err)
	}
	if out != "" {
		t.Fatalf("stdout = %q, want empty", out)
	}
	if !strings.Contains(errOut, "scheduled: alice at ") {
		t.Fatalf("stderr = %q, want scheduled receipt", errOut)
	}
	if strings.Contains(errOut, schedule.EngineOffHint) || strings.Contains(errOut, "BASHY_HINTS=off") {
		t.Fatalf("stderr = %q, want no hint under BASHY_HINTS=off", errOut)
	}
	jobs, err := schedule.NewStore(state).LoadJobs()
	if err != nil || len(jobs) != 1 {
		t.Fatalf("stored jobs = %+v, err=%v, want 1 job", jobs, err)
	}
}

func TestNotifyScheduledJSONStdoutIsExactReceiptAndHintOnStderr(t *testing.T) {
	isolate(t)
	withNotifyTargets(t, "alice")
	clearNotifyHintEnv(t)
	state := t.TempDir() + "/schedule.json"
	t.Setenv("BASHY_SCHEDULE_STATE", state)

	out, errOut, err := runNotifyCommand(t, "--as", "scheduler", "--json", "--in", "5m", "alice", "check the gate")
	if err != nil {
		t.Fatalf("notify --json --in failed: %v", err)
	}
	var got NotifyReceipt
	dec := json.NewDecoder(strings.NewReader(out))
	if err := dec.Decode(&got); err != nil {
		t.Fatalf("stdout not valid receipt JSON: %v\n%s", err, out)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		t.Fatalf("stdout contained trailing data after receipt JSON: %v (%q)", err, out)
	}
	if got.SchemaVersion != SchemaVersion || got.State != "scheduled" || got.Principal != "scheduler" || got.To != "alice" || got.Subject != "check the gate" || got.JobID == "" || got.When == "" {
		t.Fatalf("receipt = %+v", got)
	}
	if !strings.Contains(errOut, schedule.EngineOffHint) {
		t.Fatalf("stderr = %q, want engine-off hint %q", errOut, schedule.EngineOffHint)
	}
	jobs, err := schedule.NewStore(state).LoadJobs()
	if err != nil || len(jobs) != 1 || jobs[0].ID != got.JobID {
		t.Fatalf("stored jobs = %+v, err=%v, want 1 job with id %q", jobs, err, got.JobID)
	}
}
