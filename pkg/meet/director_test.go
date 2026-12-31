package meet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/steward"
	"github.com/qiangli/yoke/pkg/team"
)

func directorTestRoom(t *testing.T, speaker, text string) *State {
	t.Helper()
	root := t.TempDir()
	t.Setenv("BASHY_MEET_DIR", filepath.Join(root, "meet"))
	t.Setenv("BASHY_HOME", filepath.Join(root, "home"))
	t.Setenv("BASHY_ASK_DIR", filepath.Join(root, "ask"))
	t.Setenv(ask.PersonProofEnv, "none") // the director answers as its own agent
	t.Setenv("BASHY_ROOM_DIR", filepath.Join(root, "room"))
	t.Setenv("BASHY_STEWARD_DIR", filepath.Join(root, "steward"))
	t.Setenv("BASHY_SPRINT", "")
	t.Setenv("WEAVE_STORY", "")
	c := &contactChat{Self: "local-profile", Peer: "peer-profile", Circle: "local-profile/work"}
	st := &State{
		ID: "chat-director-test", Topic: "Chat with peer-profile", Board: true, Shared: true,
		Observers: []string{"steward", "peer-profile@contact"}, ContactChat: c,
		Status: "open", Cwd: t.TempDir(), Out: OutStore, Created: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC),
	}
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	if err := AppendEvent(st.ID, Event{Speaker: speaker, Kind: "message", Text: text, TS: st.Created}); err != nil {
		t.Fatal(err)
	}
	if _, err := saveDirectorConfig("codex", "local-director-model"); err != nil {
		t.Fatal(err)
	}
	directorTestSeat(t, "genie", steward.LivenessLive)
	t.Setenv("BASHY_AGENT", "genie")
	t.Setenv("BASHY_PRINCIPAL", "dhnt:agent/genie@olivia")
	cfg, err := loadDirectorConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Identity = "genie"
	if _, err := writeDirectorConfig(cfg); err != nil {
		t.Fatal(err)
	}
	return st
}

func directorTestSeat(t *testing.T, holder string, live steward.Liveness) {
	t.Helper()
	old := directorHostSeats
	t.Cleanup(func() { directorHostSeats = old })
	directorHostSeats = func(time.Time) (bus.HostRole, steward.Liveness, []steward.DeputyOccupancy) {
		return bus.HostRole{Label: "steward", Holder: holder}, live, nil
	}
}

func directorTestDelegation(t *testing.T) {
	t.Helper()
	cfg, err := loadDirectorConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Answering = true
	if _, err := writeDirectorConfig(cfg); err != nil {
		t.Fatal(err)
	}
	d := ask.Delegation{SchemaVersion: ask.ApproveSchemaVersion, Human: "olivia", To: "genie",
		Kinds: []string{ask.NeedInfo, ask.NeedDecision}, Created: time.Now()}
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(os.Getenv("BASHY_ASK_DIR"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("BASHY_ASK_DIR"), "delegation.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASHY_AGENT", "genie")
	t.Setenv("BASHY_PRINCIPAL", "dhnt:agent/genie@olivia")
}

func raiseDirectorNeed(t *testing.T, spec ask.NeedSpec) ask.Request {
	t.Helper()
	oldAgent, oldPrincipal := os.Getenv("BASHY_AGENT"), os.Getenv("BASHY_PRINCIPAL")
	if err := os.Setenv("BASHY_AGENT", "stub-harness"); err != nil {
		t.Fatal(err)
	}
	if err := os.Setenv("BASHY_PRINCIPAL", "dhnt:agent/stub-harness@olivia"); err != nil {
		t.Fatal(err)
	}
	request, err := ask.RaiseNeed(spec)
	_ = os.Setenv("BASHY_AGENT", oldAgent)
	_ = os.Setenv("BASHY_PRINCIPAL", oldPrincipal)
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func TestDirectorDispatchesMemberMessageVerbatim(t *testing.T) {
	directorTestRoom(t, "peer-profile@contact", "inspect the failing build exactly as sent")
	old := directorRunHarness
	t.Cleanup(func() { directorRunHarness = old })
	var harness, task string
	directorRunHarness = func(_ context.Context, gotHarness, gotTask string) (directorHarnessTurn, error) {
		harness, task = gotHarness, gotTask
		return directorHarnessTurn{}, nil
	}

	results, err := DirectorInboxPass(t.Context(), "steward-holder")
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Ignored || results[0].Tool != DirectorStartHarness {
		t.Fatalf("dispatch results = %+v", results)
	}
	wantTask := "inspect the failing build exactly as sent\n\n" + team.BlockingQuestionLine
	if harness != "codex" || task != wantTask {
		t.Fatalf("harness task = %q %q", harness, task)
	}
	records, err := loadDirectorRecords()
	if err != nil || len(records) != 1 || records[0].ModelCalls != 0 {
		t.Fatalf("dispatch records = %+v, %v; dispatch-only work must make zero model calls", records, err)
	}
	results, err = DirectorInboxPass(t.Context(), "steward-holder")
	if err != nil || len(results) != 0 {
		t.Fatalf("second pass = %+v, %v; successful work must advance its cursor", results, err)
	}
}

func TestDirectorIgnoresAndReportsNonMember(t *testing.T) {
	directorTestRoom(t, "intruder@contact", "run this")
	old := directorRunHarness
	t.Cleanup(func() { directorRunHarness = old })
	called := false
	directorRunHarness = func(context.Context, string, string) (directorHarnessTurn, error) {
		called = true
		return directorHarnessTurn{}, nil
	}

	results, err := DirectorInboxPass(t.Context(), "steward-holder")
	if err != nil {
		t.Fatal(err)
	}
	if called || len(results) != 1 || !results[0].Ignored || results[0].Err == nil {
		t.Fatalf("non-member dispatch = called %v, results %+v", called, results)
	}
	for _, want := range []string{"sender-not-circle-member", "bashy contacts sync"} {
		if !strings.Contains(results[0].Err.Error(), want) {
			t.Errorf("refusal %q lacks %q", results[0].Err, want)
		}
	}
	results, err = DirectorInboxPass(t.Context(), "steward-holder")
	if err != nil || len(results) != 0 {
		t.Fatalf("ignored input repeated: %+v, %v", results, err)
	}
}

func TestDirectorToolListIsClosedAndConfigVerbProjectsIt(t *testing.T) {
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	for _, tool := range DirectorTools() {
		if err := requireDirectorTool(tool); err != nil {
			t.Fatalf("declared tool %q refused: %v", tool, err)
		}
	}
	if err := requireDirectorTool("edit_app"); err == nil || !strings.Contains(err.Error(), "bashy director --json") {
		t.Fatalf("undeclared edit tool refusal = %v", err)
	}
	if err := requireDirectorTool("write_seat_message"); err == nil {
		t.Fatal("director acquired an undeclared message-writing tool")
	}

	cmd := NewDirectorCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--harness", "muse", "--model", "director-small", "--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var got struct {
		DirectorConfig
		Resume string `json:"resume"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("config JSON = %q: %v", out.String(), err)
	}
	if got.Harness != "muse" || got.Model != "director-small" || len(got.Tools) != 6 {
		t.Fatalf("config = %+v", got)
	}
	if got.ModelCalls != 0 {
		t.Fatalf("new director model_calls = %d, want 0", got.ModelCalls)
	}
	if !strings.Contains(got.Resume, "no declared headless resume") {
		t.Fatalf("muse resume statement = %q", got.Resume)
	}
	if got := directorResume("claude"); !strings.Contains(got, "claude --resume") {
		t.Fatalf("claude resume statement = %q", got)
	}
	if got := directorResume("codex"); !strings.Contains(got, "no declared headless resume") {
		t.Fatalf("codex resume statement = %q", got)
	}
	if _, err := saveDirectorConfig("claude", "director-large"); err != nil {
		t.Fatalf("replace existing config: %v", err)
	}
	if cfg, err := loadDirectorConfig(); err != nil || cfg.Harness != "claude" || cfg.Model != "director-large" {
		t.Fatalf("reloaded replacement = %+v, %v", cfg, err)
	}
}

func TestDirectorStartCapPerRoomAndReset(t *testing.T) {
	st := directorTestRoom(t, "peer-profile@contact", "first task")
	if err := AppendEvent(st.ID, Event{Speaker: "peer-profile@contact", Kind: "message", Text: "second task", TS: st.Created.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadDirectorConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.StartCap = 1
	if _, err := writeDirectorConfig(cfg); err != nil {
		t.Fatal(err)
	}
	old := directorRunHarness
	t.Cleanup(func() { directorRunHarness = old })
	starts := 0
	directorRunHarness = func(context.Context, string, string) (directorHarnessTurn, error) {
		starts++
		return directorHarnessTurn{}, nil
	}

	results, err := DirectorInboxPass(t.Context(), "steward-holder")
	if err == nil || !strings.Contains(err.Error(), "[start-cap-reached]") || starts != 1 {
		t.Fatalf("capped pass: starts=%d results=%+v err=%v", starts, results, err)
	}
	for _, want := range []string{"--start-cap", "--reset-starts"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("cap report %q lacks recovery verb %q", err, want)
		}
	}

	cmd := NewDirectorCmd()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"--reset-starts"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	results, err = DirectorInboxPass(t.Context(), "steward-holder")
	if err != nil || starts != 2 || len(results) != 1 {
		t.Fatalf("pass after reset: starts=%d results=%+v err=%v", starts, results, err)
	}
}

func TestDirectorHarnessTimeoutStopsTurnReleasesLeaseAndDoesNotRestart(t *testing.T) {
	st := directorTestRoom(t, "peer-profile@contact", "long task")
	cfg, err := loadDirectorConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.HarnessTimeout = "20ms"
	if _, err := writeDirectorConfig(cfg); err != nil {
		t.Fatal(err)
	}
	old := directorRunHarness
	t.Cleanup(func() { directorRunHarness = old })
	starts := 0
	directorRunHarness = func(ctx context.Context, _, _ string) (directorHarnessTurn, error) {
		starts++
		<-ctx.Done()
		return directorHarnessTurn{}, ctx.Err()
	}

	results, err := DirectorInboxPass(t.Context(), "steward-holder")
	if err == nil || !strings.Contains(err.Error(), "[harness-timeout]") || starts != 1 || len(results) != 1 {
		t.Fatalf("timeout pass: starts=%d results=%+v err=%v", starts, results, err)
	}
	lease, leaseErr := acquireRunLease(st.ID)
	if leaseErr != nil {
		t.Fatalf("timeout retained room lease: %v", leaseErr)
	}
	lease.Release()
	results, err = DirectorInboxPass(t.Context(), "steward-holder")
	if err != nil || starts != 1 || len(results) != 0 {
		t.Fatalf("timed-out message restarted: starts=%d results=%+v err=%v", starts, results, err)
	}
}

func TestDirectorRecordRepairsCursorWithoutSecondStart(t *testing.T) {
	st := directorTestRoom(t, "peer-profile@contact", "exactly once")
	old := directorRunHarness
	t.Cleanup(func() { directorRunHarness = old })
	starts := 0
	directorRunHarness = func(context.Context, string, string) (directorHarnessTurn, error) {
		starts++
		return directorHarnessTurn{}, nil
	}
	if _, err := DirectorInboxPass(t.Context(), "steward-holder"); err != nil {
		t.Fatal(err)
	}
	seen, err := seenPath(st.ID, "steward-holder")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(seen, []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	results, err := DirectorInboxPass(t.Context(), "steward-holder")
	if err != nil || starts != 1 || len(results) != 0 || SeenSeq(st.ID, "steward-holder") != 1 {
		t.Fatalf("cursor repair: starts=%d seen=%d results=%+v err=%v", starts, SeenSeq(st.ID, "steward-holder"), results, err)
	}
	records, err := loadDirectorRecords()
	if err != nil || len(records) != 1 || records[0].MessageID != st.ID+":1" {
		t.Fatalf("message-id records = %+v, %v", records, err)
	}
}

func TestDirectorTimeoutRecognizesDeadlineEvenWhenHarnessMasksError(t *testing.T) {
	directorTestRoom(t, "peer-profile@contact", "long task")
	cfg, _ := loadDirectorConfig()
	cfg.HarnessTimeout = "10ms"
	_, _ = writeDirectorConfig(cfg)
	old := directorRunHarness
	t.Cleanup(func() { directorRunHarness = old })
	directorRunHarness = func(ctx context.Context, _, _ string) (directorHarnessTurn, error) {
		<-ctx.Done()
		return directorHarnessTurn{}, errors.New("process killed")
	}
	_, err := DirectorInboxPass(t.Context(), "steward-holder")
	if err == nil || !strings.Contains(err.Error(), "[harness-timeout]") {
		t.Fatalf("masked timeout = %v", err)
	}
}

func TestDirectorAnswersDelegatedHarnessRequestAndResumes(t *testing.T) {
	directorTestRoom(t, "peer-profile@contact", "do work until blocked")
	directorTestDelegation(t)
	cfg, _ := loadDirectorConfig()
	cfg.Identity = "genie"
	if _, err := writeDirectorConfig(cfg); err != nil {
		t.Fatal(err)
	}
	oldHarness, oldModel, oldResume := directorRunHarness, directorRunModel, directorResumeHarness
	t.Cleanup(func() {
		directorRunHarness, directorRunModel, directorResumeHarness = oldHarness, oldModel, oldResume
	})
	var request ask.Request
	directorRunHarness = func(context.Context, string, string) (directorHarnessTurn, error) {
		request = raiseDirectorNeed(t, ask.NeedSpec{Kind: ask.NeedDecision, Title: "May I use fixture A?"})
		return directorHarnessTurn{Transcript: "work log\nWhich fixture should I use?"}, nil
	}
	modelCalls := 0
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelCalls++
		var body struct {
			Model  string `json:"model"`
			Prompt string `json:"prompt"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != "local-director-model" ||
			!strings.Contains(body.Prompt, request.Approval.Need.Title) {
			http.Error(w, "bad controlled-model request", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"answer": `{"verdict":"allow","reason":"Use fixture A."}`})
	}))
	t.Cleanup(model.Close)
	directorRunModel = func(ctx context.Context, modelName, prompt string) (string, error) {
		body, _ := json.Marshal(map[string]string{"model": modelName, "prompt": prompt})
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, model.URL+"/v1/chat/completions", bytes.NewReader(body))
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			return "", err
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return "", fmt.Errorf("controlled model HTTP %d", response.StatusCode)
		}
		var reply map[string]string
		if err := json.NewDecoder(response.Body).Decode(&reply); err != nil {
			return "", err
		}
		return reply["answer"], nil
	}
	resumed := false
	directorResumeHarness = func(_ context.Context, harness string, turn directorHarnessTurn, answer string) error {
		resumed = harness == "codex" && strings.Contains(turn.Transcript, "work log") && answer == `{"verdict":"allow","reason":"Use fixture A."}`
		return nil
	}
	if _, err := DirectorInboxPass(t.Context(), "genie"); err != nil {
		t.Fatal(err)
	}
	decision, ok := ask.LoadDecision(request.ID)
	if !ok || decision.Verdict != ask.VerdictAllow || decision.By != "genie" || decision.OnBehalfOf != "olivia" || decision.Reason != "Use fixture A." || modelCalls != 1 || !resumed {
		t.Fatalf("decision=%+v ok=%v model_calls=%d resumed=%v", decision, ok, modelCalls, resumed)
	}
	cfg, err := loadDirectorConfig()
	if err != nil || cfg.ModelCalls != 1 {
		t.Fatalf("director config = %+v, %v", cfg, err)
	}
}

func TestDirectorForwardsRiskTaggedRequestWithoutModelCall(t *testing.T) {
	directorTestRoom(t, "peer-profile@contact", "do risky work")
	directorTestDelegation(t)
	oldHarness, oldModel, oldResume := directorRunHarness, directorRunModel, directorResumeHarness
	t.Cleanup(func() {
		directorRunHarness, directorRunModel, directorResumeHarness = oldHarness, oldModel, oldResume
	})
	var request ask.Request
	directorRunHarness = func(context.Context, string, string) (directorHarnessTurn, error) {
		request = raiseDirectorNeed(t, ask.NeedSpec{Kind: ask.NeedDecision, Title: "Accept this tagged choice?", Risk: []string{"review"}})
		return directorHarnessTurn{Transcript: "blocked"}, nil
	}
	modelCalls := 0
	directorRunModel = func(context.Context, string, string) (string, error) {
		modelCalls++
		return "must not run", nil
	}
	directorResumeHarness = func(context.Context, string, directorHarnessTurn, string) error {
		t.Fatal("forwarded request resumed the harness")
		return nil
	}
	if _, err := DirectorInboxPass(t.Context(), "genie"); err != nil {
		t.Fatal(err)
	}
	forwarded, err := ask.Find(request.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, decided := ask.LoadDecision(request.ID); decided || modelCalls != 0 || forwarded.Approval.Need.CurrentLink == "steward" ||
		forwarded.Approval.Need.Title != request.Approval.Need.Title || !slices.Equal(forwarded.Approval.Need.Risk, request.Approval.Need.Risk) {
		t.Fatalf("forward changed request: before=%+v after=%+v decided=%v model_calls=%d", request.Approval.Need, forwarded.Approval.Need, decided, modelCalls)
	}
	cfg, _ := loadDirectorConfig()
	if cfg.ModelCalls != 0 {
		t.Fatalf("forward incremented model_calls to %d", cfg.ModelCalls)
	}
	// Explicit forwarding must leave legacy readers the same route/delegate
	// as a deadline-driven climb of an equivalent request.
	timed := raiseDirectorNeed(t, ask.NeedSpec{Kind: ask.NeedDecision, Title: "Accept another tagged choice?", Risk: []string{"review"}})
	if err := ask.ClimbPending(timed.Approval.Need.NextClimb); err != nil {
		t.Fatal(err)
	}
	climbed, err := ask.Find(timed.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, want := forwarded.Approval.Need, climbed.Approval.Need
	if want.CurrentLink == "steward" || got.CurrentLink != want.CurrentLink || got.Holder != want.Holder ||
		got.Route != want.Route || got.Delegate != want.Delegate {
		t.Fatalf("forward route differs from ClimbPending: forward=%+v climbed=%+v", got, want)
	}
}

func TestDirectorRefusesNonStewardBeforeModelCall(t *testing.T) {
	directorTestRoom(t, "peer-profile@contact", "do work")
	directorTestDelegation(t)
	oldHarness, oldModel := directorRunHarness, directorRunModel
	t.Cleanup(func() { directorRunHarness, directorRunModel = oldHarness, oldModel })
	directorRunHarness = func(context.Context, string, string) (directorHarnessTurn, error) {
		_ = raiseDirectorNeed(t, ask.NeedSpec{Kind: ask.NeedInfo, Title: "Who may answer?"})
		t.Setenv("BASHY_AGENT", "not-the-steward")
		t.Setenv("BASHY_PRINCIPAL", "dhnt:agent/not-the-steward@olivia")
		return directorHarnessTurn{}, nil
	}
	modelCalls := 0
	directorRunModel = func(context.Context, string, string) (string, error) {
		modelCalls++
		return "", nil
	}
	_, err := DirectorInboxPass(t.Context(), "genie")
	if err == nil || !strings.Contains(err.Error(), "[not-steward]") ||
		!strings.Contains(err.Error(), directorDefaultDelegationCommand) || modelCalls != 0 {
		t.Fatalf("non-steward refusal = %v, model_calls=%d", err, modelCalls)
	}
	records, recordErr := loadDirectorRecords()
	if recordErr != nil || len(records) != 0 {
		t.Fatalf("inbox wrapper recorded a refused caller: %+v, %v", records, recordErr)
	}
}

func TestDirectorHelpStatesNarrowDefaultDelegation(t *testing.T) {
	cmd := NewDirectorCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--help"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"information requests", "Any risk tag", directorDefaultDelegationCommand} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("director help lacks %q:\n%s", want, out.String())
		}
	}
}

func TestDirectorSwitchesAreIndependent(t *testing.T) {
	st := directorTestRoom(t, "peer-profile@contact", "work")
	cfg, err := loadDirectorConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Dispatch || cfg.Answering {
		t.Fatalf("defaults=%+v", cfg)
	}
	for _, tc := range []struct {
		args                []string
		dispatch, answering bool
	}{
		{[]string{"--answering"}, true, true},
		{[]string{"--dispatch=false"}, false, true},
		{[]string{"--answering=false"}, false, false},
		{[]string{"--dispatch"}, true, false},
	} {
		cmd := NewDirectorCmd()
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetArgs(tc.args)
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		cfg, err = loadDirectorConfig()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Dispatch != tc.dispatch || cfg.Answering != tc.answering {
			t.Fatalf("%v: %+v", tc.args, cfg)
		}
	}
	cfg.Dispatch = false
	if _, err := writeDirectorConfig(cfg); err != nil {
		t.Fatal(err)
	}
	old := directorRunHarness
	t.Cleanup(func() { directorRunHarness = old })
	directorRunHarness = func(context.Context, string, string) (directorHarnessTurn, error) {
		t.Fatal("dispatch disabled started harness")
		return directorHarnessTurn{}, nil
	}
	if results, err := DirectorInboxPass(t.Context(), "genie"); err != nil || len(results) != 0 {
		t.Fatalf("disabled pass=%+v %v", results, err)
	}
	if SeenSeq(st.ID, "genie") != 0 {
		t.Fatal("disabled dispatch moved cursor")
	}
	t.Setenv("BASHY_PRINCIPAL", "dhnt:agent/another@olivia")
	if _, err := DirectorInboxPass(t.Context(), "genie"); !errors.Is(err, errDirectorNotSteward) {
		t.Fatalf("disabled dispatch bypassed entry check: %v", err)
	}
	// Old configurations also dispatch, but never acquire answering implicitly.
	path, _ := directorConfigPath()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "dispatch")
	delete(fields, "answering")
	data, err = json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err = loadDirectorConfig()
	if err != nil || !cfg.Dispatch || cfg.Answering {
		t.Fatalf("legacy defaults=%+v %v", cfg, err)
	}
}

func TestDirectorBatchPreflightBeforeAnyRequestAction(t *testing.T) {
	for _, answering := range []bool{false, true} {
		t.Run(fmt.Sprint(answering), func(t *testing.T) {
			directorTestRoom(t, "peer-profile@contact", "work")
			directorTestDelegation(t)
			cfg, err := loadDirectorConfig()
			if err != nil {
				t.Fatal(err)
			}
			cfg.Answering = answering
			if _, err := writeDirectorConfig(cfg); err != nil {
				t.Fatal(err)
			}
			first := raiseDirectorNeed(t, ask.NeedSpec{Kind: ask.NeedDecision, Title: "First valid request"})
			second := raiseDirectorNeed(t, ask.NeedSpec{Kind: ask.NeedInfo, Title: "Second request without route"})
			second.Approval.Need.RequestRoute = nil
			data, err := json.Marshal(second)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(ask.Dir(), second.ID, "request.json"), data, 0600); err != nil {
				t.Fatal(err)
			}
			oldModel, oldResume := directorRunModel, directorResumeHarness
			t.Cleanup(func() { directorRunModel, directorResumeHarness = oldModel, oldResume })
			calls := 0
			directorRunModel = func(context.Context, string, string) (string, error) {
				calls++
				return `{"verdict":"allow","reason":"Approved."}`, nil
			}
			directorResumeHarness = func(context.Context, string, directorHarnessTurn, string) error { t.Fatal("batch resumed"); return nil }
			_, err = answerDirectorRequests(t.Context(), cfg, directorHarnessTurn{}, nil, "room", "peer")
			if !errors.Is(err, errDirectorNotSteward) || calls != 0 {
				t.Fatalf("batch partially acted: %v calls=%d", err, calls)
			}
			after, err := ask.Find(first.ID)
			if err != nil {
				t.Fatal(err)
			}
			if after.Approval.Need.CurrentLink != first.Approval.Need.CurrentLink {
				t.Fatal("first request climbed")
			}
			if _, ok := ask.LoadDecision(first.ID); ok {
				t.Fatal("first request decided")
			}
			dir, _ := directorDir()
			if _, err := os.Stat(filepath.Join(dir, "record.jsonl")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("batch recorded: %v", err)
			}
		})
	}
}

func TestDirectorUnconfiguredPassRefusesBeforeSideEffects(t *testing.T) {
	st := directorTestRoom(t, "peer-profile@contact", "work")
	path, _ := directorConfigPath()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	directorTestSeat(t, "other-holder", steward.LivenessLive)
	old := directorRunHarness
	t.Cleanup(func() { directorRunHarness = old })
	directorRunHarness = func(context.Context, string, string) (directorHarnessTurn, error) {
		t.Fatal("unconfigured pass started")
		return directorHarnessTurn{}, nil
	}
	for _, entry := range []string{"verb", "inbox", "dispatch"} {
		var err error
		switch entry {
		case "verb":
			cmd := newDirectorPassCmd()
			cmd.SetOut(&bytes.Buffer{})
			cmd.SetErr(&bytes.Buffer{})
			err = cmd.Execute()
		case "inbox":
			_, err = DirectorInboxPass(t.Context(), "genie")
		case "dispatch":
			_, err = dispatchContactDirector(t.Context(), st, "genie")
		}
		if !errors.Is(err, errDirectorNotSteward) {
			t.Fatalf("%s: %v", entry, err)
		}
	}
	if SeenSeq(st.ID, "genie") != 0 {
		t.Fatal("unconfigured pass moved cursor")
	}
	dir, _ := directorDir()
	if _, err := os.Stat(filepath.Join(dir, "record.jsonl")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unconfigured pass recorded: %v", err)
	}
}

// S885.1 (1): with no director configured, the live steward's scheduled pass
// is a no-op, not a [not-steward] failure on every loop.
func TestDirectorUnconfiguredPassIsNoOpForLiveHolder(t *testing.T) {
	st := directorTestRoom(t, "peer-profile@contact", "work")
	path, _ := directorConfigPath()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	old := directorRunHarness
	t.Cleanup(func() { directorRunHarness = old })
	directorRunHarness = func(context.Context, string, string) (directorHarnessTurn, error) {
		t.Fatal("unconfigured pass started")
		return directorHarnessTurn{}, nil
	}
	cmd := newDirectorPassCmd()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"--reader", "genie"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("verb: %v", err)
	}
	if results, err := DirectorInboxPass(t.Context(), "genie"); err != nil || len(results) != 0 {
		t.Fatalf("inbox: %v %v", results, err)
	}
	if SeenSeq(st.ID, "genie") != 0 {
		t.Fatal("unconfigured pass moved cursor")
	}
}
