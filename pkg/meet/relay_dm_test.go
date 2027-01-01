package meet

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/userprefs"
)

func TestRelayDMTurnPublishesLiveOutputBeforeTheFinalTranscript(t *testing.T) {
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("USER", "tester")
	pinFleet(t)
	old := invokeRelayDM
	invokeRelayDM = func(_ context.Context, opt chat.Options, _ chat.Runner) (chat.Result, error) {
		if opt.Stream == nil || opt.EventStream == nil {
			t.Fatal("DM invoke has no live output sinks")
		}
		_, _ = fmt.Fprintln(opt.Stream, "checking workspace")
		_, _ = fmt.Fprintln(opt.Stream, "running tests")
		return chat.Result{Output: "final answer"}, nil
	}
	t.Cleanup(func() { invokeRelayDM = old })

	st, err := ensureRelayDM("codex", "tester")
	if err != nil {
		t.Fatal(err)
	}
	runRelayDMTurn(context.Background(), st, "inspect it")
	roomState, err := dmRoomFor("codex", "tester")
	if err != nil {
		t.Fatal(err)
	}
	path, err := livePath(roomState.ID)
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"kind":"speaking"`, `"text":"checking workspace"`, `"text":"running tests"`, `"kind":"spoke"`} {
		if !strings.Contains(string(body), want) {
			t.Errorf("live channel misses %s:\n%s", want, body)
		}
	}
}

func TestDMProgressSamplerIsBoundedAndReportsTotals(t *testing.T) {
	start := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	s := dmProgressSampler{}
	begin := s.reset(LiveEvent{Speaker: "codex", TS: start})
	if begin.Lines != 0 || begin.Bytes != 0 || begin.Status != "working" {
		t.Fatalf("begin = %+v", begin)
	}
	lines := []string{"one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten"}
	frames := s.add(LiveEvent{Speaker: "codex", Text: strings.Join(lines, "\n"), TS: start.Add(time.Second)})
	var sampled []string
	for _, frame := range frames {
		sampled = append(sampled, frame.Text)
	}
	if got, want := strings.Join(sampled, ","), "one,two,three,five,eight"; got != want {
		t.Fatalf("samples = %q, want Fibonacci lines %q", got, want)
	}
	if got, want := frames[len(frames)-1].Lines, 8; got != want {
		t.Errorf("last sampled line count = %d, want %d", got, want)
	}
	heartbeat, ok := s.heartbeat(start.Add(6 * time.Second))
	if !ok {
		t.Fatal("no five-second heartbeat")
	}
	if heartbeat.Text != "" || heartbeat.Lines != 10 || heartbeat.Bytes != int64(len(strings.Join(lines, ""))) {
		t.Errorf("heartbeat = %+v", heartbeat)
	}
	if heartbeat.ElapsedMS != 6000 {
		t.Errorf("elapsed = %dms, want 6000ms", heartbeat.ElapsedMS)
	}
	long := strings.Repeat("界", dmProgressSampleMax)
	if got := progressSnippet(long); !utf8.ValidString(got) || len(got) > dmProgressSampleMax+len("…") {
		t.Errorf("snippet is not a bounded valid UTF-8 string: bytes=%d valid=%v", len(got), utf8.ValidString(got))
	}
}

func TestDMActivitySummaryNamesWorkWithoutLeakingTransport(t *testing.T) {
	tests := []struct {
		name string
		line string
		want string
	}{
		{"codex starts command", `{"type":"item.started","item":{"id":"1","type":"command_execution","command":"go test ./pkg/meet"}}`, "Running: go test ./pkg/meet"},
		{"codex finishes command", `{"type":"item.completed","item":{"id":"1","type":"command_execution","command":"go test ./pkg/meet","aggregated_output":"secret noisy output"}}`, "Finished: go test ./pkg/meet"},
		{"claude tool", `{"type":"assistant","session_id":"s","message":{"content":[{"type":"thinking","thinking":"private"},{"type":"tool_use","name":"Read","input":{"file_path":"secret.go"}}]}}`, "Using tool: Read"},
		{"agy or ycode tool", `{"type":"tool.call","data":{"name":"read_file","input":{"path":"secret.go"}}}`, "Using tool: read_file"},
		{"opencode tool", `{"type":"tool_use","sessionID":"s","part":{"type":"tool","tool":"grep","state":{"output":"messy"}}}`, "Using tool: grep"},
		{"thinking is private", `{"type":"assistant","session_id":"s","message":{"content":[{"type":"thinking","thinking":"do not show me"}]}}`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := dmActivitySummary(tt.line)
			if got != tt.want {
				t.Fatalf("summary = %q, want %q", got, tt.want)
			}
			for _, leak := range []string{"secret", "private", "messy", "do not show"} {
				if strings.Contains(got, leak) {
					t.Errorf("summary leaked %q: %q", leak, got)
				}
			}
		})
	}
}

func TestRelayDMHTTPUsesChatAndPersistsTranscript(t *testing.T) {
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("USER", "tester")
	pinFleet(t)
	old := invokeRelayDM
	invokeRelayDM = func(context.Context, chat.Options, chat.Runner) (chat.Result, error) {
		return chat.Result{Output: "private reply"}, nil
	}
	t.Cleanup(func() { invokeRelayDM = old })

	h := newServeHandler(context.Background(), MountOptions{})
	post := httptest.NewRequest(http.MethodPost, "http://localhost/api/dms", strings.NewReader(`{"Agent":"codex"}`))
	post.RemoteAddr = "127.0.0.1:1234"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, post)
	if w.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", w.Code, w.Body.String())
	}

	get := httptest.NewRequest(http.MethodGet, "http://localhost/api/dms/codex", nil)
	get.RemoteAddr = "127.0.0.1:1234"
	w = httptest.NewRecorder()
	h.ServeHTTP(w, get)
	if w.Code != http.StatusOK {
		t.Fatalf("get status=%d body=%s", w.Code, w.Body.String())
	}
	var detail relayDMDetail
	if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.State.Agent != "codex" || detail.State.Human != "tester" {
		t.Fatalf("state=%+v", detail.State)
	}
}

// A CHAT MESSAGE IS WITHDRAWN, NOT UNSENT — and the record it withdraws stays.
//
// The 1:1 is the surface where a real cancel is least available: it appends the
// human's line INSIDE the send request (that is what makes the reply
// streamable), so by the time any recall can arrive the message exists. The
// honest answer is therefore a retraction, and the send has to hand back the
// handle that makes one possible.
func TestRelayDMRecallRetractsTheMessageItNamed(t *testing.T) {
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("USER", "tester")
	pinFleet(t)
	old := invokeRelayDM
	invokeRelayDM = func(ctx context.Context, _ chat.Options, _ chat.Runner) (chat.Result, error) {
		// Hold the turn open the way a thinking agent does, so the recall lands
		// while the message is genuinely in flight rather than after everything
		// has settled.
		<-ctx.Done()
		return chat.Result{}, ctx.Err()
	}
	t.Cleanup(func() { invokeRelayDM = old })

	h := newServeHandler(context.Background(), MountOptions{})
	call := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://localhost"+path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:1234"
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	if w := call(http.MethodPost, "/api/dms", `{"Agent":"codex"}`); w.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", w.Code, w.Body.String())
	}

	w := call(http.MethodPost, "/api/dms/codex/messages", `{"text":"forget I asked"}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("send status=%d body=%s", w.Code, w.Body.String())
	}
	var sent struct{ TS string }
	if err := json.Unmarshal(w.Body.Bytes(), &sent); err != nil {
		t.Fatal(err)
	}
	// THE HANDLE IS THE WHOLE POINT of the send response here. Without it the
	// browser has nothing to name, and "cancel" in a chat could only ever be a
	// button that reported success without doing anything.
	if sent.TS == "" {
		t.Fatal("the send answered with no record timestamp; nothing can be recalled")
	}

	w = call(http.MethodPost, "/api/dms/codex/recall", `{"ts":"`+sent.TS+`"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("recall status=%d body=%s", w.Code, w.Body.String())
	}
	var out RecallResult
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Verdict != RecallRetracted {
		t.Fatalf("verdict = %q, want %q", out.Verdict, RecallRetracted)
	}
	if out.Retracted != sent.TS {
		t.Errorf("retracted %q, want the record that was sent (%q)", out.Retracted, sent.TS)
	}

	// The chat's own projection must SHOW the withdrawal. A chat flattens every
	// record onto user/assistant, and under that projection a retraction would
	// arrive as an ordinary message from the human while the withdrawn line
	// still read as live — in the surface a person is most likely to be reading.
	get := call(http.MethodGet, "/api/dms/codex", "")
	if get.Code != http.StatusOK {
		t.Fatalf("get status=%d body=%s", get.Code, get.Body.String())
	}
	var detail relayDMDetail
	if err := json.Unmarshal(get.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	var withdrawn, retraction *relayDMEvent
	for i := range detail.Events {
		switch {
		case detail.Events[i].Kind == "retraction":
			retraction = &detail.Events[i]
		case detail.Events[i].Text == "forget I asked":
			withdrawn = &detail.Events[i]
		}
	}
	if withdrawn == nil {
		t.Error("the withdrawn message is gone from the chat; it must stay and be marked")
	}
	if retraction == nil {
		t.Fatal("the chat's projection carries no retraction")
	}
	if retraction.Retracts != sent.TS {
		t.Errorf("retraction points at %q, want %q", retraction.Retracts, sent.TS)
	}
}

func TestRelayDMGetChainNoticeOnlyForOwner(t *testing.T) {
	dmEnv(t)
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	t.Setenv("BASHY_FLEET_DIR", "")
	for _, k := range []string{"BASHY_GATEWAY_CAP", "BASHY_GATEWAY_CALLER", "BASHY_PRINCIPAL"} {
		t.Setenv(k, "")
	}
	for _, name := range []string{"worker-1", "mgr-1"} {
		if err := fleet.New().SaveAgent(fleet.Agent{Name: name, Nick: name, Tool: "claude", Model: "m1"}); err != nil {
			t.Fatal(err)
		}
	}
	prevSeats := role.SprintSeats
	t.Cleanup(func() { role.SprintSeats = prevSeats })
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{{Number: 1, Open: true, Holder: "mgr-1", Liveness: role.LivenessLive}}, nil
	}
	c := room.Card{ID: room.AgentClaimID("mgr-1"), Member: "mgr-1", Nick: "mgr-1", PID: os.Getpid()}
	if err := room.Join(c); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.Leave(c.ID) })

	owner, err := userprefs.HostPerson()
	if err != nil {
		t.Fatal(err)
	}

	getState := func(actor string) map[string]any {
		h := HandlerWith(context.Background(), MountOptions{
			Gate:  func(next http.Handler) http.Handler { return next },
			Actor: func(*http.Request) string { return actor },
		})
		w := meetAPIRequest(t, h, http.MethodGet, "/api/dms/worker-1?sprint=1", "")
		if w.Code != http.StatusOK {
			t.Fatalf("actor=%q status=%d body=%s", actor, w.Code, w.Body.String())
		}
		var out struct {
			State map[string]any `json:"state"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.State
	}

	visitorState := getState("visitor")
	keys := make([]string, 0, len(visitorState))
	for k := range visitorState {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if want := []string{"agent", "created", "human", "updated"}; !slices.Equal(keys, want) {
		t.Fatalf("visitor state keys = %v, want %v", keys, want)
	}

	ownerState := getState(owner)
	if ownerState["stopped"] != true || ownerState["manager"] != "mgr-1" || ownerState["manager_label"] != "mgr-1" {
		t.Fatalf("owner state = %+v, want stopped with mgr-1", ownerState)
	}

	// A non-owner whose DM room slug collides with the owner's already-open
	// room lands on a record whose stored st.Human is the owner, so checking
	// st.Human instead of actorOf(r) leaks the chain notice.
	afterOwnerVisitor := getState(owner + "_")
	keys = keys[:0]
	for k := range afterOwnerVisitor {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if want := []string{"agent", "created", "human", "updated"}; !slices.Equal(keys, want) {
		t.Fatalf("visitor after owner state keys = %v, want %v", keys, want)
	}

	// Owner at the computer itself (loopback, no Actor override) keeps the notice.
	t.Setenv("USER", owner)
	localHandler := HandlerWith(context.Background(), MountOptions{
		Gate: func(next http.Handler) http.Handler { return next },
	})
	localW := meetAPIRequest(t, localHandler, http.MethodGet, "/api/dms/worker-1?sprint=1", "")
	if localW.Code != http.StatusOK {
		t.Fatalf("local owner status=%d body=%s", localW.Code, localW.Body.String())
	}
	var localOut struct {
		State map[string]any `json:"state"`
	}
	if err := json.Unmarshal(localW.Body.Bytes(), &localOut); err != nil {
		t.Fatal(err)
	}
	if localOut.State["stopped"] != true || localOut.State["manager"] != "mgr-1" || localOut.State["manager_label"] != "mgr-1" {
		t.Fatalf("local owner state = %+v, want stopped with mgr-1", localOut.State)
	}

	// Standalone meet with SSO secret: a vouched visitor whose username
	// matches the owner's login name does not count as owner without RelOwner.
	const ssoSecret = "meet-relay-dm-sso-secret"
	t.Setenv("BASHY_MEET_SSO_SECRET", ssoSecret)
	standalone := Handler(context.Background())
	callVouched := func(user, rel string) map[string]any {
		r := httptest.NewRequest(http.MethodGet, "http://localhost/api/dms/worker-1?sprint=1", nil)
		r.RemoteAddr = "127.0.0.1:1234"
		prefix := "/h/demo/meet"
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		r.Header.Set(coopauth.HdrForwardedPrefix, prefix)
		r.Header.Set(coopauth.HdrRemoteUser, user)
		r.Header.Set(coopauth.HdrRemoteEmail, user)
		r.Header.Set(coopauth.HdrIdentityTs, ts)
		mac := hmac.New(sha256.New, []byte(ssoSecret))
		mac.Write([]byte(user + "\n\n" + prefix + "\n" + ts))
		r.Header.Set(coopauth.HdrIdentitySig, hex.EncodeToString(mac.Sum(nil)))
		r.Header.Set(coopauth.HdrRelationship, rel)
		mac = hmac.New(sha256.New, []byte(ssoSecret))
		mac.Write([]byte("v2\n" + rel + "\n\n\n\n" + user + "\n" + prefix + "\n" + ts))
		r.Header.Set(coopauth.HdrRelationshipSig, hex.EncodeToString(mac.Sum(nil)))
		w := httptest.NewRecorder()
		standalone.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("vouched (%s, %s) status=%d body=%s", user, rel, w.Code, w.Body.String())
		}
		var out struct {
			State map[string]any `json:"state"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.State
	}

	sameNameVisitor := callVouched(owner, coopauth.RelMember)
	keys = keys[:0]
	for k := range sameNameVisitor {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if want := []string{"agent", "created", "human", "updated"}; !slices.Equal(keys, want) {
		t.Fatalf("vouched same-name member state keys = %v, want %v", keys, want)
	}

	vouchedOwner := callVouched("owner@example.com", coopauth.RelOwner)
	if vouchedOwner["stopped"] != true || vouchedOwner["manager"] != "mgr-1" || vouchedOwner["manager_label"] != "mgr-1" {
		t.Fatalf("vouched owner state = %+v, want stopped with mgr-1", vouchedOwner)
	}
}
