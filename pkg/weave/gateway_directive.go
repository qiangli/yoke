package weave

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/agentlaunch"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/atlas"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/secrets"
	shapestate "github.com/qiangli/yoke/pkg/shape/state"
)

// Gateway directives use the task wire contract in docs/vendor-chat-gateway-mvp.md.
// The record is shared by the pull conductor and the loopback sync handler.
type gatewayDirective struct {
	Verb           string `json:"verb"`
	TaskID         string `json:"task_id"`
	IdempotencyKey string `json:"idempotency_key"`
	Host           string `json:"host"`
	Caller         string `json:"caller"`
	member         string
	memberRequest  bool
	record         bus.GatewayRecord
	// gated plain runs: the plan bashy's gateway gate described for this
	// argv, and the digest an approval settled (see gatewayConductor.plan).
	planText   string
	planDigest string
	Args       struct {
		Argv []string `json:"argv"`
		// Tool names the typed gateway tool a run stands for (atlas.TypedTools).
		// It selects that tool's effects and gate in place of the verb's, and
		// is honoured only when argv is exactly the tool's own command line.
		Tool   string              `json:"tool"`
		Today  *meet.TodayRequest  `json:"today,omitempty"`
		Answer *TodayAnswerRequest `json:"answer,omitempty"`
		// Client is the calling client's name (the OAuth client of a vendor
		// chat UI). Attribution for the shape ledger, never an identity.
		Client     string `json:"client"`
		Worker     string `json:"worker"`
		Prompt     string `json:"prompt"`
		ApprovalID string `json:"approval_id"`
		Digest     string `json:"digest"`
		Decision   string `json:"decision"`
		Reason     string `json:"reason"`
		Text       string `json:"text"`
		Ref        string `json:"ref"`
		After      int    `json:"after"`
		ClientID   string `json:"client_id"`
		// Shape is the input of the typed shape_handoff operation.
		Shape meet.ShapeHandoff `json:"shape"`
	} `json:"args"`
}

type gatewayTaskRecord struct {
	TaskID            string         `json:"task_id"`
	State             string         `json:"state"`
	Reason            string         `json:"reason,omitempty"`
	Result            *gatewayResult `json:"result,omitempty"`
	ResultSent        bool           `json:"result_sent,omitempty"`
	TerminalStateSent bool           `json:"terminal_state_sent,omitempty"`
	// ApprovalID and Digest bind a needs-approval task to its ask approval,
	// so a crash between raising and settling can re-emit the same event.
	ApprovalID   string `json:"approval_id,omitempty"`
	Digest       string `json:"digest,omitempty"`
	ApprovalSent bool   `json:"approval_sent,omitempty"`
	// Route is "sync" when the loopback sync handler claimed the key. Such a
	// record is executed by the sync handler only; the pull conductor adopts
	// it and publishes its outcome instead of running it again.
	Route string `json:"route,omitempty"`
	// SyncReply is the sync handler's verbatim reply, so a duplicate sync
	// call answers with the same shape the first call returned.
	SyncReply json.RawMessage `json:"sync_reply,omitempty"`
	// Steers keeps the say messages that arrived while the task ran. A
	// delegated worker is one vendor CLI turn with no channel into it, so a
	// say is kept here and returned with the result, never dropped.
	Steers []string `json:"steers,omitempty"`
	// AckOwed is the claimed directive until the hub accepts its
	// acknowledgement. Nothing runs before that, and every drain or poll tries
	// again: the hub may have kept an acknowledgement whose answer was lost,
	// and then offers the request to nobody. Its Created bounds how long.
	AckOwed *Event `json:"ack_owed,omitempty"`
}

// gatewayApprovalWait bounds how long a gated run waits for its approval
// before the conductor denies it as unanswered. Tests shrink it.
var gatewayApprovalWait = 10 * time.Minute

type gatewayResult struct {
	Text     string `json:"text"`
	Exit     int    `json:"exit"`
	Verified bool   `json:"verified"`
}

// gatewayStartLimit bounds how old a request may be when it starts after a
// repeated acknowledgement. The hub expires what nobody acknowledged after the
// same time; once it has the acknowledgement, only the machine can.
const gatewayStartLimit = 24 * time.Hour

// gatewayActive holds the cancel func of each run in this process by record
// path. Every drain has its own conductor, and a cancel comes in a later one.
var gatewayActive sync.Map

func stopGatewayRun(path string) {
	if cancel, ok := gatewayActive.LoadAndDelete(path); ok {
		cancel.(context.CancelFunc)()
	}
}

type gatewayConductor struct {
	admission func(context.Context, string, string) (bool, bool)
	client    SessionClient
	dir       string
	workdir   string
	mu        sync.Mutex
	wg        sync.WaitGroup
	// execute is replaceable in tests; a successful delegated answer is asserted,
	// while a deterministic command's exit code is verified by the host.
	execute func(context.Context, gatewayDirective) (string, int, bool)
	// plan asks bashy's gateway gate how it classifies a plain run argv
	// (`bashy gateway plan`): the group decides refusal, approval or run.
	plan func(context.Context, gatewayDirective) (gatewayPlanInfo, string, int)
}

// gatewayPlanInfo is `bashy gateway plan`'s answer for one argv.
type gatewayPlanInfo struct {
	Group   string   `json:"group"`
	Effects []string `json:"effects"`
	Plan    string   `json:"plan"`
	Digest  string   `json:"digest"`
}

// gatewayPlainRun reports whether d is a plain run (not a typed tool): every
// plain run goes through bashy's gateway gate, so the host's group table,
// effect cap and containment apply on the pull route exactly as on sync.
func gatewayPlainRun(d gatewayDirective) bool {
	return d.Verb == "run" && d.Args.Tool == "" && len(d.Args.Argv) > 0
}

func argvForRecord(argv []string) bool {
	if argv[0] == "bashy" {
		argv = argv[1:]
	}
	return len(argv) > 0 && (argv[0] == "todo" || argv[0] == "sprint")
}

func gatewayGateArgv(verb string, d gatewayDirective) []string {
	argv := []string{"bashy", "gateway", verb, "--task", d.TaskID, "--key", d.IdempotencyKey, "--caller", d.Caller}
	if verb == "run" && d.planDigest != "" {
		argv = append(argv, "--approved-plan", d.planDigest)
	}
	return append(append(argv, "--"), d.Args.Argv...)
}

func planGatewayDirective(ctx context.Context, d gatewayDirective, workdir string) (gatewayPlanInfo, string, int) {
	argv := gatewayGateArgv("plan", d)
	// A service-started host (the outpost daemon under launchd/systemd)
	// cannot find bashy by name: its PATH omits the user's install dir.
	// Resolve the paired binary first; a miss is loud about the real fix.
	bin, err := resolveGatewayBashy(gatewayBashyExecutable)
	if err != nil {
		return gatewayPlanInfo{}, "gateway gate unavailable: " + err.Error(), 126
	}
	cmd := exec.CommandContext(ctx, bin, argv[1:]...)
	cmd.Dir, cmd.Env = workdir, os.Environ()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return gatewayPlanInfo{}, strings.TrimSpace(stderr.String()), ee.ExitCode()
		}
		return gatewayPlanInfo{}, "gateway gate unavailable: " + err.Error() + "; upgrade bashy on this host", 126
	}
	var info gatewayPlanInfo
	if err := json.Unmarshal(stdout.Bytes(), &info); err != nil {
		return gatewayPlanInfo{}, "gateway gate answered without a plan; upgrade bashy on this host", 126
	}
	return info, "", 0
}

func newGatewayConductor(client SessionClient, dir string) *gatewayConductor {
	g := &gatewayConductor{admission: meet.GatewayAppAdmission, client: client, dir: dir}
	g.execute = func(ctx context.Context, d gatewayDirective) (string, int, bool) {
		return executeGatewayDirective(ctx, d, g.workdir)
	}
	g.plan = func(ctx context.Context, d gatewayDirective) (gatewayPlanInfo, string, int) {
		return planGatewayDirective(ctx, d, g.workdir)
	}
	return g
}

func gatewayRecordPath(dir, key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(dir, "gateway-tasks", hex.EncodeToString(sum[:])+".json")
}

func gatewayStateDir() (string, error) {
	home := strings.TrimSpace(os.Getenv("BASHY_HOME"))
	if home == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		home = filepath.Join(userHome, ".bashy")
	}
	return filepath.Join(home, "gateway"), nil
}

func gatewayCursorPath(dir, taskID string) string {
	sum := sha256.Sum256([]byte(taskID))
	return filepath.Join(dir, "gateway-cursors", hex.EncodeToString(sum[:]))
}

func readGatewayRecord(path string) (gatewayTaskRecord, error) {
	var r gatewayTaskRecord
	b, err := os.ReadFile(path)
	if err != nil {
		return r, err
	}
	err = json.Unmarshal(b, &r)
	return r, err
}

func writeGatewayRecord(path string, r gatewayTaskRecord) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".gateway-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// claimGatewayTask is the common sync/pull deduplication point. A sync caller
// must claim before executing; a later pull sees the same task id and skips.
func claimGatewayTask(dir, key, taskID string) (gatewayTaskRecord, bool, error) {
	return claimGatewayTaskRoute(dir, key, taskID, gatewayTaskRecord{TaskID: taskID, State: "queued"})
}

func claimGatewayTaskRoute(dir, key, taskID string, r gatewayTaskRecord) (gatewayTaskRecord, bool, error) {
	if key == "" || taskID == "" {
		return gatewayTaskRecord{}, false, errors.New("task_id and idempotency_key are required")
	}
	path := gatewayRecordPath(dir, key)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return gatewayTaskRecord{}, false, err
	}
	b, _ := json.Marshal(r)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		// The winner may still be writing the just-created record. Wait for a
		// complete value; an incomplete record fails closed after the deadline.
		for i := 0; i < 100; i++ {
			r, err = readGatewayRecord(path)
			if err == nil && r.TaskID != "" {
				return r, false, nil
			}
			time.Sleep(10 * time.Millisecond)
		}
		return gatewayTaskRecord{}, false, fmt.Errorf("idempotency record is incomplete: %v", err)
	}
	if err != nil {
		return gatewayTaskRecord{}, false, err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return r, err == nil, err
}

// ClaimGatewayTask reserves one task id for an idempotency key before either
// route starts work. The returned id is authoritative for duplicate calls.
// dir is a host-scoped gateway state directory.
func ClaimGatewayTask(dir, key, taskID string) (existingTaskID string, fresh bool, err error) {
	r, fresh, err := claimGatewayTask(dir, key, taskID)
	return r.TaskID, fresh, err
}

// ClaimGatewayTaskOnHost is the sync handler's entry point. It shares the
// conductor's host-scoped record so the pull fallback cannot launch twice.
// A fresh claim is recorded as running on the sync route: the caller must
// execute and then call CompleteGatewayTaskOnHost. A pull directive for the
// same key adopts the record and publishes its result without executing.
func ClaimGatewayTaskOnHost(key, taskID string) (existingTaskID string, fresh bool, err error) {
	dir, err := gatewayStateDir()
	if err != nil {
		return "", false, err
	}
	r, fresh, err := claimGatewayTaskRoute(dir, key, taskID, gatewayTaskRecord{TaskID: taskID, State: "running", Route: "sync"})
	return r.TaskID, fresh, err
}

// GatewayTask is the host record as the sync handler sees it.
type GatewayTask struct {
	TaskID    string
	State     string
	HasResult bool
	Text      string
	Exit      int
	Verified  bool
	// SyncReply is the sync handler's stored reply, if it recorded one.
	SyncReply json.RawMessage
}

// GatewayTaskOnHost reads the host record for an idempotency key, so a
// duplicate sync call can answer from it instead of executing.
func GatewayTaskOnHost(key string) (GatewayTask, error) {
	dir, err := gatewayStateDir()
	if err != nil {
		return GatewayTask{}, err
	}
	r, err := readGatewayRecord(gatewayRecordPath(dir, key))
	if err != nil {
		return GatewayTask{}, err
	}
	t := GatewayTask{TaskID: r.TaskID, State: r.State, SyncReply: r.SyncReply}
	if r.Result != nil {
		t.HasResult = true
		t.Text, t.Exit, t.Verified = r.Result.Text, r.Result.Exit, r.Result.Verified
	}
	return t, nil
}

// CompleteGatewayTaskOnHost writes a sync-route outcome into the same host
// record the pull conductor publishes from (state, text, exit, verified).
// reply is the sync handler's verbatim answer for duplicate sync calls. A
// cancellation that already won keeps its terminal state.
func CompleteGatewayTaskOnHost(key, taskID, text string, exit int, verified bool, reply []byte) error {
	dir, err := gatewayStateDir()
	if err != nil {
		return err
	}
	return completeSyncGatewayTask(dir, key, taskID, text, exit, verified, reply)
}

func completeSyncGatewayTask(dir, key, taskID, text string, exit int, verified bool, reply []byte) error {
	path := gatewayRecordPath(dir, key)
	r, err := readGatewayRecord(path)
	if err != nil {
		return err
	}
	if r.TaskID != taskID {
		return fmt.Errorf("idempotency key belongs to task %s", r.TaskID)
	}
	if r.Route != "sync" {
		return errors.New("idempotency key was not claimed by the sync route")
	}
	if r.State == "cancelled" || r.Result != nil {
		return nil
	}
	r.State = "done"
	if exit != 0 {
		r.State = "failed"
	}
	r.Result = &gatewayResult{Text: text, Exit: exit, Verified: verified}
	if len(reply) > 0 {
		r.SyncReply = append(json.RawMessage(nil), reply...)
	}
	return writeGatewayRecord(path, r)
}

// gatewayAdoptedPath marks a sync-claimed record as owed to the pull route.
// It is a separate file so the conductor never rewrites a record the sync
// handler (another process) may still be completing.
func gatewayAdoptedPath(recordPath string) string {
	return strings.TrimSuffix(recordPath, ".json") + ".pull"
}

func gatewayAdopted(recordPath string) bool {
	_, err := os.Stat(gatewayAdoptedPath(recordPath))
	return err == nil
}

// adoptSync answers a pull directive for a key the sync route claimed: it
// never executes. A stored result is published now; a running claim reports
// its state and flushOutbox publishes the result once the sync handler
// records it.
func (g *gatewayConductor) adoptSync(ctx context.Context, key string) error {
	path := gatewayRecordPath(g.dir, key)
	if err := os.WriteFile(gatewayAdoptedPath(path), nil, 0o600); err != nil {
		return err
	}
	g.mu.Lock()
	r, err := readGatewayRecord(path)
	g.mu.Unlock()
	if err != nil {
		return err
	}
	if r.Result != nil || r.State == "cancelled" {
		return g.flushRecordPath(ctx, path)
	}
	return g.emit(ctx, r.TaskID, "state", map[string]any{"state": r.State, "reason": r.Reason})
}

func (g *gatewayConductor) emit(ctx context.Context, id, kind string, payload any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = g.client.AppendEvent(ctx, id, AppendEventReq{Kind: kind, Summary: kind, Detail: b})
	return err
}

func maskSprintLeaseTokens(text string) string {
	dir, err := sprintStoreDir()
	if err != nil || strings.TrimSpace(dir) == "" {
		return text
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return text
	}
	r := secrets.NewRedactor()
	registered := false
	for _, entry := range entries {
		lower := strings.ToLower(entry.Name())
		if !strings.HasSuffix(lower, ".token") && !strings.HasPrefix(lower, ".lease-token-") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		data, readErr := io.ReadAll(io.LimitReader(f, 512))
		f.Close()
		if readErr != nil {
			continue
		}
		tok := strings.TrimSpace(string(data))
		if tok == "" {
			continue
		}
		if r.Register("sprint-lease-token", tok) == nil {
			registered = true
		}
		if upper := strings.ToUpper(tok); upper != tok {
			_ = r.Register("sprint-lease-token", upper)
		}
	}
	if !registered {
		return text
	}
	return string(r.Redact([]byte(text)))
}

func gatewayResultText(text string) string {
	text = maskSprintLeaseTokens(text)
	const hint = "\nOutput trimmed. Narrow the command (sprint board --column doing --brief or sprint status) or open the tool's pushed view."
	limit, err := strconv.Atoi(os.Getenv("BASHY_GATEWAY_RESULT_BYTES"))
	if err != nil || limit < len(hint) {
		limit = 60000
	}
	if len(text) <= limit {
		return text
	}
	end := limit - len(hint)
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + hint
}

// Trim only the wire copy. A failed post leaves the outbox record pending.
func (g *gatewayConductor) postResult(ctx context.Context, id string, result gatewayResult) error {
	result.Text = gatewayResultText(result.Text)
	err := g.emit(ctx, id, "result", result)
	if err != nil {
		fmt.Fprintf(os.Stderr, "weave conduct: posting result for %q failed: %v\n", id, err)
	}
	return err
}

func (g *gatewayConductor) approvalError(ctx context.Context, id, message string) error {
	_ = g.postResult(ctx, id, gatewayResult{Text: message, Exit: 1, Verified: true})
	return ctx.Err()
}

func gatewayDirectiveSeq(ev Event) any {
	if ev.Seq != 0 {
		return ev.Seq
	}
	return ev.ID
}

func (g *gatewayConductor) setState(ctx context.Context, key, id, state, reason string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	path := gatewayRecordPath(g.dir, key)
	r, err := readGatewayRecord(path)
	if err != nil {
		return err
	}
	if r.TaskID != id {
		return nil
	}
	if r.State == "cancelled" || r.State == "done" || r.State == "failed" {
		return nil
	}
	r.State = state
	if err := writeGatewayRecord(path, r); err != nil {
		return err
	}
	_ = g.emit(ctx, id, "state", map[string]any{"state": state, "reason": reason})
	return nil
}

func (g *gatewayConductor) apply(ctx context.Context, taskID string, ev Event) error {
	return g.applyEvent(ctx, taskID, ev, true)
}

// applyEvent acts on a directive. fromHub is false for an event read back
// from a local task file that the hub did not return itself: any program of
// this user can write that file, so its author is no owner (no owner record,
// no owner-only tool) and verbs that never leave an owed acknowledgement are
// not replayed at all.
func (g *gatewayConductor) applyEvent(ctx context.Context, taskID string, ev Event, fromHub bool) error {
	var d gatewayDirective
	if err := json.Unmarshal(ev.Detail, &d); err != nil {
		return err
	}
	if d.TaskID != taskID || d.Host != sessionHostName() {
		return nil
	}
	if !fromHub && (d.Args.Tool == "today_chat" || d.Args.Tool == "today_answer" || d.Verb == "cancel" || d.Verb == "approve" || d.Verb == "say") {
		return nil
	}
	if d.Args.Tool == "today_chat" {
		return g.todayChat(ctx, ev, d)
	}
	if d.Args.Tool == "today_answer" {
		return g.todayAnswer(ctx, ev, d)
	}
	if d.Verb == "cancel" {
		if err := g.cancel(ctx, d); err != nil {
			return err
		}
		return g.ack(ctx, taskID, map[string]any{"directive_seq": gatewayDirectiveSeq(ev)})
	}
	if d.Verb == "approve" {
		if err := g.approve(ctx, ev, d); err != nil {
			return err
		}
		return g.ack(ctx, taskID, map[string]any{"directive_seq": gatewayDirectiveSeq(ev)})
	}
	if d.Verb == "say" {
		ack := g.steer(d)
		ack["directive_seq"] = gatewayDirectiveSeq(ev)
		return g.ack(ctx, taskID, ack)
	}
	if ev.Created.IsZero() {
		ev.Created = time.Now().UTC()
	}
	record := gatewayTaskRecord{TaskID: taskID, State: "queued", AckOwed: &ev}
	var unsupported string
	switch {
	case gatewayRoomVerb(d.Verb):
		if !authenticRoomDirective(ev, d) {
			return nil
		}
		d.member = ev.Author
	case d.Verb == "run" && d.Args.Tool == GatewayContactsReachTool:
		if !fromHub || !authenticGatewayDirective(ev, d) || !strings.EqualFold(ev.Author, fleet.PairedOwnerEmail()) {
			return nil
		}
	case d.Verb == "run":
		if _, ok := atlas.LookupTypedTool(d.Args.Tool); d.Args.Tool != "" && !ok {
			unsupported = d.Args.Tool
		}
	case d.Verb == "delegate":
	default:
		// Only a gateway-issued directive may settle an unsupported task.
		if d.Verb == "" || !authenticGatewayDirective(ev, d) {
			return nil
		}
		unsupported = d.Verb
	}
	if d.Verb == "run" || d.Verb == "delegate" {
		admitted, owner := g.admission(ctx, "bashy-mcp", ev.Author)
		owner = owner && fromHub
		if !admitted {
			msg := "gateway access refused; check the outpost connection and ask the owner to grant bashy-mcp access"
			fmt.Fprintf(os.Stderr, "weave conduct: would refuse %s for %q: %s\n", d.Verb, ev.Author, msg)
			record.State, record.Reason = "failed", "access-denied"
			record.Result = &gatewayResult{Text: msg, Exit: 126, Verified: true}
		}
		d.member = ev.Author
		d.memberRequest = !owner
		if admitted && owner && gatewayPlainRun(d) && authenticGatewayDirective(ev, d) {
			d.record = bus.GatewayRecord{Owner: ev.Author, Client: d.Args.Client}
		}
	}
	if unsupported != "" && record.Result == nil {
		record.State = "failed"
		record.Reason = "unsupported-tool"
		record.Result = &gatewayResult{Text: gatewayToolUpgrade(unsupported), Exit: 126, Verified: true}
	}
	r, fresh, err := claimGatewayTaskRoute(g.dir, d.IdempotencyKey, d.TaskID, record)
	if err != nil {
		return err
	}
	path := gatewayRecordPath(g.dir, d.IdempotencyKey)
	err = g.emit(ctx, taskID, "ack", map[string]any{"directive_seq": gatewayDirectiveSeq(ev), "task_id": r.TaskID})
	if !fresh && r.AckOwed == nil {
		if r.Route == "sync" {
			return g.adoptSync(ctx, d.IdempotencyKey)
		}
		if errors.Is(err, ErrHubConflict) {
			return nil
		}
		return err // the hub still offers this request
	}
	if errors.Is(err, ErrHubConflict) {
		return g.dropRefused(path)
	}
	if hubRefusedForGood(err) {
		return errors.Join(err, g.endUnacknowledged(path, "Not run: the hub refused this machine's acknowledgement: "+err.Error()))
	}
	if err != nil {
		return err
	}
	// Two processes may both hold the hub's yes; one of them starts the run.
	f, err := os.OpenFile(gatewayStartedPath(path), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	f.Close()
	g.mu.Lock()
	if r, err = readGatewayRecord(path); err == nil {
		if !fresh && r.Result == nil && time.Since(r.AckOwed.Created) > gatewayStartLimit {
			r.State, r.Reason = "cancelled", fmt.Sprintf("Expired: %s could not start this request within 24 hours, and it will not run now. Nothing ran. If you still want it, send it again with a new idempotency_key.", d.Host)
		}
		r.AckOwed = nil
		err = writeGatewayRecord(path, r)
	}
	g.mu.Unlock()
	if err != nil {
		return err
	}
	if r.Result != nil || r.State == "cancelled" {
		return g.flushRecord(ctx, d.IdempotencyKey)
	}
	_ = g.emit(ctx, taskID, "state", map[string]any{"state": "queued", "reason": ""})
	runCtx, cancel := context.WithCancel(ctx)
	gatewayActive.Store(path, cancel)
	g.wg.Add(1)
	go g.run(runCtx, d)
	return nil
}

func gatewayStartedPath(recordPath string) string {
	return strings.TrimSuffix(recordPath, ".json") + ".started"
}

// ack acknowledges a directive that acts on a task. On a task the hub already
// settled there is nothing left to acknowledge.
func (g *gatewayConductor) ack(ctx context.Context, taskID string, payload map[string]any) error {
	if err := g.emit(ctx, taskID, "ack", payload); !errors.Is(err, ErrHubConflict) {
		return err
	}
	return nil
}

// dropRefused ends a claim the hub refused because it settled the request
// first (cancelled, or waiting too long). The hub has told the sender, so
// nothing runs and nothing is posted.
func (g *gatewayConductor) dropRefused(path string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := readGatewayRecord(path)
	if err != nil {
		return err
	}
	r.State, r.Reason = "cancelled", "settled on the hub before this machine collected it"
	r.Result, r.AckOwed, r.TerminalStateSent = nil, nil, true
	return writeGatewayRecord(path, r)
}

// endUnacknowledged ends a claim whose acknowledgement will never be accepted.
// Nothing runs. The outcome stays in the outbox, for when the hub takes it.
func (g *gatewayConductor) endUnacknowledged(path, reason string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := readGatewayRecord(path)
	if err != nil {
		return err
	}
	r.State, r.Reason = "cancelled", reason
	r.Result, r.AckOwed = nil, nil
	fmt.Fprintf(os.Stderr, "weave conduct: request %q ended: %s\n", r.TaskID, reason)
	return writeGatewayRecord(path, r)
}

func (g *gatewayConductor) run(ctx context.Context, d gatewayDirective) {
	defer g.wg.Done()
	defer stopGatewayRun(gatewayRecordPath(g.dir, d.IdempotencyKey))
	var effects, gated []string
	var needsApproval bool
	var gateErr error
	var refusal string
	refusalExit := 0
	if gatewayPlainRun(d) {
		info, text, exit := g.plan(ctx, d)
		switch {
		case exit != 0:
			refusal, refusalExit = text, exit
		case info.Group == "approve":
			effects, gated = info.Effects, info.Effects
			// A plan can require approval even when its effects are unknown.
			needsApproval = true
			d.planText, d.planDigest = info.Plan, info.Digest
		default:
			effects = info.Effects
		}
	} else {
		effects, gated, gateErr = gatewayRunEffects(d)
	}
	if d.memberRequest && (d.Verb == "delegate" || gatewayHasEffect(effects, atlas.EffExec)) && !gatewayHasEffect(gated, atlas.EffExec) {
		fmt.Fprintf(os.Stderr, "weave conduct: would refuse %s without owner approval; approve the request on the receiving host or in the owner's chat\n", d.Verb)
		gated = append(append([]string(nil), gated...), atlas.EffExec)
	}
	if gateErr == nil && g.setState(context.Background(), d.IdempotencyKey, d.TaskID, "running", "") != nil {
		return
	}
	g.mu.Lock()
	r, err := readGatewayRecord(gatewayRecordPath(g.dir, d.IdempotencyKey))
	g.mu.Unlock()
	if err != nil || r.State == "cancelled" {
		return
	}
	if gateErr != nil {
		g.finishResult(context.Background(), d, gateErr.Error(), 126, true, "gated-effect")
		return
	}
	if refusalExit != 0 {
		g.finishResult(context.Background(), d, refusal, refusalExit, true, "gateway-refused")
		return
	}
	// A destroy/spend/cred/priv effect never executes on a stored candidate:
	// it raises a digest-bound approval first and runs only after the owning
	// host settles it through ask.ApplyRemote.
	if needsApproval || len(gated) > 0 {
		if !g.awaitApproval(ctx, d, gated) {
			return
		}
		if d.memberRequest {
			if admitted, _ := g.admission(ctx, "bashy-mcp", d.member); !admitted {
				msg := "gateway access expired during approval; check the outpost connection and ask the owner to renew bashy-mcp access"
				fmt.Fprintf(os.Stderr, "weave conduct: would refuse %s for %q: %s\n", d.Verb, d.member, msg)
				g.finishResult(context.Background(), d, msg, 126, true, "access-denied")
				return
			}
		}
	}
	if gatewayRoomWrites(d.Verb) || (d.Verb == "run" && gatewayHasEffect(effects, atlas.EffWrite)) {
		verb := d.Verb
		if d.Verb == "run" {
			verb = d.Args.Argv[0]
		}
		if err := g.emit(context.Background(), d.TaskID, "audit", map[string]any{"verb": verb, "effects": effects}); err != nil {
			g.finishResult(context.Background(), d, "write audit unavailable", 126, true, "audit-unavailable")
			return
		}
	}
	// A cancel may have come through another conductor since the approval.
	if r, err := readGatewayRecord(gatewayRecordPath(g.dir, d.IdempotencyKey)); err != nil || r.State == "cancelled" {
		return
	}
	text, exit, verified := g.execute(ctx, d)
	g.finishResult(context.Background(), d, text, exit, verified, "")
}

// steer handles a say for a task. Nothing reaches a running delegated worker
// mid-turn (it is one vendor CLI call; live steering comes when delegate runs
// as a weave run). So the message is kept on the task and returned with its
// result, and the ack says plainly that it was not delivered and what to do.
func (g *gatewayConductor) steer(d gatewayDirective) map[string]any {
	text := strings.TrimSpace(d.Args.Text)
	ack := map[string]any{"delivered": false}
	if text == "" {
		ack["reason"] = "nothing to say: the message is empty"
		ack["fix"] = "call reply again with the text of the message"
		return ack
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	path := gatewayRecordPath(g.dir, d.IdempotencyKey)
	r, err := readGatewayRecord(path)
	switch {
	case d.IdempotencyKey == "" || err != nil || r.TaskID != d.TaskID:
		ack["reason"] = "no task with this key on this host, so the message has nowhere to go"
		ack["fix"] = "start the work with delegate and put the instruction in its prompt"
	case r.State == "done" || r.State == "failed" || r.State == "cancelled":
		ack["reason"] = "the task already ended (" + r.State + ")"
		ack["fix"] = "delegate again with the instruction in the prompt"
	default:
		r.Steers = append(r.Steers, text)
		if err := writeGatewayRecord(path, r); err != nil {
			ack["reason"] = "the message could not be kept: " + err.Error()
			ack["fix"] = "cancel the task and delegate again with the instruction in the prompt"
			return ack
		}
		ack["kept"] = true
		ack["reason"] = "a delegated worker runs one turn and cannot read messages mid-run; the message is kept and returned with the result"
		ack["fix"] = "to apply it now, cancel this task and delegate again with the instruction in the prompt"
	}
	return ack
}

// gatewaySteerNote lists the kept say messages ahead of a result (the wire
// trim keeps the head), so the caller sees that the worker never read them.
func gatewaySteerNote(steers []string) string {
	if len(steers) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Not read by the worker (sent while it ran; a delegated worker cannot be steered mid-run). To apply them, delegate again with them in the prompt:\n")
	for _, s := range steers {
		b.WriteString("- " + s + "\n")
	}
	b.WriteString("\n")
	return b.String()
}

// finishResult records a terminal run outcome unless a cancellation won the
// race, then hands the result and state to the outbox.
func (g *gatewayConductor) finishResult(ctx context.Context, d gatewayDirective, text string, exit int, verified bool, reason string) {
	g.mu.Lock()
	r, err := readGatewayRecord(gatewayRecordPath(g.dir, d.IdempotencyKey))
	if err != nil || r.State == "cancelled" {
		g.mu.Unlock()
		return
	}
	state := "done"
	if exit != 0 {
		state = "failed"
	}
	r.State = state
	r.Reason = reason
	r.Result = &gatewayResult{Text: gatewaySteerNote(r.Steers) + text, Exit: exit, Verified: verified}
	if err := writeGatewayRecord(gatewayRecordPath(g.dir, d.IdempotencyKey), r); err != nil {
		fmt.Fprintln(os.Stderr, "weave conduct: persist result:", err)
		g.mu.Unlock()
		return
	}
	g.mu.Unlock()
	_ = g.flushRecord(ctx, d.IdempotencyKey)
}

// cancelRecord moves a task to cancelled with a reason unless it already
// reached a terminal state, then hands the state to the outbox.
func (g *gatewayConductor) cancelRecord(ctx context.Context, d gatewayDirective, reason string) {
	g.mu.Lock()
	r, err := readGatewayRecord(gatewayRecordPath(g.dir, d.IdempotencyKey))
	if err != nil || r.State == "done" || r.State == "failed" || r.State == "cancelled" {
		g.mu.Unlock()
		return
	}
	r.State = "cancelled"
	r.Reason = reason
	if err := writeGatewayRecord(gatewayRecordPath(g.dir, d.IdempotencyKey), r); err != nil {
		fmt.Fprintln(os.Stderr, "weave conduct: persist cancellation:", err)
		g.mu.Unlock()
		return
	}
	g.mu.Unlock()
	_ = g.flushRecord(ctx, d.IdempotencyKey)
}

// awaitApproval raises the digest-bound approval for a gated run, publishes
// its approval event and then the needs-approval state, and waits for the owning
// host to settle it. It reports whether the run may proceed; a deny or an
// unanswered wait records the terminal state itself.
func (g *gatewayConductor) awaitApproval(ctx context.Context, d gatewayDirective, gated []string) bool {
	argv := d.Args.Argv
	prompt := "gateway run " + strings.Join(argv, " ") + " on " + d.Host
	if d.planText != "" {
		prompt += "\n" + d.planText
	}
	source := ask.SourceGateway
	if d.memberRequest && gatewayHasEffect(gated, atlas.EffExec) {
		source = ask.SourceGatewayMember
	}
	if d.Verb == "delegate" {
		argv = []string{"delegate", d.Args.Worker, d.Args.Prompt}
		prompt = "gateway " + strings.Join(argv, " ") + " on " + d.Host
	}
	digest := ask.GatewayDigest(argv, d.Host, d.TaskID)
	req, err := ask.Raise(ask.ApprovalSpec{
		Source:  source,
		Argv:    append([]string(nil), argv...),
		Effects: append([]string(nil), gated...),
		Session: d.TaskID,
		Token:   digest,
		Prompt:  prompt,
	})
	if err != nil {
		g.finishResult(context.Background(), d, "approval unavailable: "+err.Error(), 126, true, "approval-unavailable")
		return false
	}
	g.mu.Lock()
	r, err := readGatewayRecord(gatewayRecordPath(g.dir, d.IdempotencyKey))
	if err != nil || r.State == "cancelled" {
		g.mu.Unlock()
		return false
	}
	r.ApprovalID = req.ID
	r.Digest = digest
	if werr := writeGatewayRecord(gatewayRecordPath(g.dir, d.IdempotencyKey), r); werr != nil {
		g.mu.Unlock()
		return false
	}
	g.mu.Unlock()
	// The approval goes out before the state that points to it, so whoever
	// reads the state also finds what to approve.
	_ = g.emit(context.Background(), d.TaskID, "approval", map[string]any{
		"approval_id": req.ID,
		"digest":      digest,
		"summary":     req.ApprovalSummary(),
		"effects":     gated,
	})
	g.mu.Lock()
	if r, err := readGatewayRecord(gatewayRecordPath(g.dir, d.IdempotencyKey)); err == nil {
		r.ApprovalSent = true
		_ = writeGatewayRecord(gatewayRecordPath(g.dir, d.IdempotencyKey), r)
	}
	g.mu.Unlock()
	if g.setState(context.Background(), d.IdempotencyKey, d.TaskID, "needs-approval", "") != nil {
		return false
	}
	waitCtx, cancel := context.WithTimeout(ctx, gatewayApprovalWait)
	defer cancel()
	dec, err := ask.WaitDecision(waitCtx, req.ID)
	if err != nil {
		// A cancellation that arrived mid-wait owns the outcome; only an
		// actually unanswered approval is denied here.
		g.mu.Lock()
		cancelled := false
		if r, rerr := readGatewayRecord(gatewayRecordPath(g.dir, d.IdempotencyKey)); rerr == nil {
			cancelled = r.State == "cancelled"
		}
		g.mu.Unlock()
		if cancelled {
			return false
		}
		dec = ask.DenyUnanswered(req.ID, "gateway approval went unanswered")
	}
	if !dec.Allowed() {
		reason := "denied"
		if dec.Via == ask.ViaTimeout {
			reason = "approval-unanswered"
		}
		g.cancelRecord(context.Background(), d, reason)
		return false
	}
	return true
}

// gatewayGatedEffects returns the subset of a candidate's effects that needs
// a digest-bound approval, in atlas vocabulary order.
func gatewayGatedEffects(effects []string) []string {
	var gated []string
	for _, effect := range atlas.Effects() {
		switch effect {
		case atlas.EffDestroy, atlas.EffSpend, atlas.EffCred, atlas.EffPriv:
		default:
			continue
		}
		if gatewayHasEffect(effects, effect) {
			gated = append(gated, effect)
		}
	}
	return gated
}

func gatewayHasEffect(effects []string, want string) bool {
	for _, effect := range effects {
		if effect == want {
			return true
		}
	}
	return false
}

// The atlas is the exported source used by the MCP policy. A missing record
// has no known effect set and must never reach the process launcher.
// Gated effects (destroy, spend, cred, priv) are reported separately: the
// run raises a digest-bound approval for them instead of executing.
func gatewayRunEffects(d gatewayDirective) (effects, gated []string, err error) {
	if gatewayRoomWrites(d.Verb) {
		return []string{atlas.EffWrite}, nil, nil
	}
	if d.Verb != "run" {
		return nil, nil, nil
	}
	if len(d.Args.Argv) == 0 {
		return nil, nil, errors.New("argv required")
	}
	if d.Args.Tool == GatewayContactsReachTool {
		if !gatewayContactsReachArgv(d.Args.Argv) {
			return nil, nil, errors.New("invalid contacts_reach approval arguments")
		}
		return []string{atlas.EffRead, atlas.EffWrite, atlas.EffNet}, []string{atlas.EffWrite}, nil
	}
	if d.Args.Tool != "" {
		tool, ok := atlas.LookupTypedTool(d.Args.Tool)
		if !ok {
			return nil, nil, errors.New(gatewayToolUpgrade(d.Args.Tool))
		}
		if !gatewayTypedArgv(tool, d.Args.Argv) {
			return nil, nil, fmt.Errorf("argv is not %s's command line", tool.Name)
		}
		return tool.Effects, tool.Gated, nil
	}
	entry, ok := atlas.Lookup(d.Args.Argv[0])
	if !ok || len(entry.Effects) == 0 {
		return nil, nil, fmt.Errorf("unknown atlas verb %q", d.Args.Argv[0])
	}
	effects = atlas.ArgvEffects(d.Args.Argv, entry.Effects)
	return effects, gatewayGatedEffects(effects), nil
}

func gatewayToolUpgrade(tool string) string {
	return fmt.Sprintf("host bashy too old for %s; upgrade bashy", tool)
}

// gatewayTypedArgv reports whether argv is exactly the typed tool's command
// line: VERB SUB APP [OPERAND] --json, with no flag in an operand position.
// Anything else keeps the plain run gate by being refused here, so a tool
// name cannot carry another subcommand or an extra flag past its gate.
func gatewayTypedArgv(tool atlas.TypedTool, argv []string) bool {
	want := 4
	if tool.Operand != "" {
		want = 5
	}
	if len(argv) != want || argv[0] != tool.Verb || argv[1] != tool.Sub || argv[want-1] != "--json" {
		return false
	}
	for _, operand := range argv[2 : want-1] {
		if operand == "" || strings.HasPrefix(operand, "-") {
			return false
		}
	}
	return true
}

func (g *gatewayConductor) cancel(ctx context.Context, d gatewayDirective) error {
	if d.IdempotencyKey == "" {
		return errors.New("cancel needs idempotency_key")
	}
	// The hub gives every directive its own key; the task names the request.
	path, err := gatewayTaskRecordPath(g.dir, d.TaskID)
	if err != nil {
		return err
	}
	if path == "" {
		// A cancellation may arrive while the sync route is failing over, before
		// the pull run directive. Reserve its key now so that later run is skipped.
		path = gatewayRecordPath(g.dir, d.IdempotencyKey)
		if _, _, err := claimGatewayTask(g.dir, d.IdempotencyKey, d.TaskID); err != nil {
			return err
		}
	}
	g.mu.Lock()
	r, err := readGatewayRecord(path)
	if err != nil {
		g.mu.Unlock()
		return err
	}
	if r.TaskID != d.TaskID {
		g.mu.Unlock()
		return fmt.Errorf("idempotency key belongs to task %s", r.TaskID)
	}
	if r.Route == "sync" {
		// The cancel names this task on the pull timeline, so a durable
		// cancellation of a sync claim is retried by flushOutbox too.
		_ = os.WriteFile(gatewayAdoptedPath(path), nil, 0o600)
	}
	if r.State == "done" || r.State == "failed" || r.State == "cancelled" {
		g.mu.Unlock()
		return nil
	}
	r.State = "cancelled"
	r.AckOwed = nil
	r.Reason = d.Args.Reason
	err = writeGatewayRecord(path, r)
	g.mu.Unlock()
	if err != nil {
		return err
	}
	stopGatewayRun(path)
	if err := g.emit(ctx, d.TaskID, "state", map[string]any{"state": "cancelled", "reason": d.Args.Reason}); err != nil {
		return nil // durable cancellation is retried by flushOutbox
	}
	g.mu.Lock()
	r.TerminalStateSent = true
	err = writeGatewayRecord(path, r)
	g.mu.Unlock()
	return err
}

// gatewayTaskRecordPath finds the record of a task's request, "" when this
// host has none. One that can still run wins over an ended one.
func gatewayTaskRecordPath(dir, taskID string) (string, error) {
	dir = filepath.Join(dir, "gateway-tasks")
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	found := ""
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		r, err := readGatewayRecord(path)
		if err != nil || r.TaskID != taskID {
			continue
		}
		found = path
		if r.State != "done" && r.State != "failed" && r.State != "cancelled" {
			break
		}
	}
	return found, nil
}

func (g *gatewayConductor) approve(ctx context.Context, ev Event, d gatewayDirective) error {
	// A directive for another host's queue never settles here, even when it
	// reaches this method directly: the digest binds the owning host, and a
	// foreign decision must fail closed.
	if d.Host != sessionHostName() {
		return g.approvalError(ctx, d.TaskID, "approval is not for this host")
	}
	admitted, hostOwner := g.admission(ctx, "bashy-mcp", ev.Author)
	if !admitted {
		msg := "gateway approval refused; check the outpost connection and ask the owner to grant bashy-mcp access"
		fmt.Fprintf(os.Stderr, "weave conduct: would refuse approval for %q: %s\n", ev.Author, msg)
		return g.approvalError(ctx, d.TaskID, msg)
	}
	// Trust only the server-stamped author, never the opaque caller in detail.
	tasks, err := g.client.ListTasks(ctx)
	if err != nil {
		return err
	}
	owner := ""
	for _, task := range tasks {
		if task.ID == d.TaskID {
			owner = task.Owner
			break
		}
	}
	if owner == "" || ev.Author == "" || (!hostOwner && ev.Author != owner && !allowedRemoteAuthor(ev.Author, owner)) {
		return g.approvalError(ctx, d.TaskID, "approval author is not allowed")
	}
	verdict := ask.VerdictDeny
	if d.Args.Decision == "approve" {
		verdict = ask.VerdictAllow
	} else if d.Args.Decision != "deny" {
		return errors.New("decision must be approve or deny")
	}
	by := "person:" + ev.Author
	if !strings.Contains(ev.Author, "@") {
		by += "@gateway"
	}
	_, err = ask.ApplyRemote(ask.RemoteDirective{
		ID: ev.ID, Approval: d.Args.ApprovalID, Host: d.Host,
		Token: d.Args.Digest, Verdict: verdict, By: by,
		At: time.Now().UTC().Format(time.RFC3339Nano),
	}, ask.RemotePolicy{GatewayOwner: hostOwner, GatewayTask: d.TaskID, Approvers: []string{by}})
	if err != nil {
		// The request waiter and weave conduct both see this directive. The
		// second one finds the first one's answer: that is no refusal.
		if dec, ok := ask.LoadDecision(d.Args.ApprovalID); ok && dec.Via == ask.ViaRemote && dec.By == by && dec.Verdict == verdict {
			return nil
		}
		return g.approvalError(ctx, d.TaskID, err.Error())
	}
	return nil
}

// gatewayWorkerProbeTimeout bounds the pre-launch subscription check.
var gatewayWorkerProbeTimeout = fleet.SubscriptionProbeTimeout

// gatewayDelegateTool resolves a delegate worker from the fleet catalog: a
// CLI tool by name or alias, or an agent whose bound tool is a CLI tool.
func gatewayDelegateTool(cat *fleet.Catalog, worker string) (fleet.Tool, bool) {
	if cat == nil || worker == "" {
		return fleet.Tool{}, false
	}
	if tool, ok := cat.Tool(worker); ok && tool.IsCLI() {
		return tool, true
	}
	if agent, ok := cat.Agent(worker); ok {
		if tool, ok := cat.Tool(agent.Tool); ok && tool.IsCLI() {
			return tool, true
		}
	}
	return fleet.Tool{}, false
}

// gatewayInWeaveRoster reports whether worker is a member of the weave
// roster (rosters/weave.yaml), the operator-reshapable default fleet.
func gatewayInWeaveRoster(cat *fleet.Catalog, worker string) bool {
	if cat == nil || worker == "" {
		return false
	}
	for _, m := range cat.RosterMembers(fleet.RosterWeave, nil) {
		if m == worker {
			return true
		}
	}
	return false
}

func executeGatewayDirective(ctx context.Context, d gatewayDirective, workdir string) (string, int, bool) {
	if d.Verb == "run" && d.Args.Tool == GatewayContactsReachTool {
		return executeGatewayContactsReach(ctx, d.Args.Argv)
	}
	if gatewayRoomVerb(d.Verb) {
		if !meet.GatewayRoomAdmitted(ctx, d.member) {
			return "meet room access refused", 1, true
		}
		var result []byte
		var err error
		if d.Verb == "shape_handoff" {
			result, err = meet.GatewayShape(d.member, d.Args.Client, d.Args.ClientID, d.Args.Ref, d.Args.Shape)
		} else {
			result, err = meet.GatewayRoom(d.member, d.Args.Client, d.Args.ClientID, d.Verb, d.Args.Ref, d.Args.Text, d.Args.After)
		}
		if err != nil {
			return err.Error(), 1, true
		}
		return string(result), 0, true
	}
	argv := d.Args.Argv
	verified := true
	var launchEnv []string
	var delegateTool string
	if d.Verb == "delegate" {
		verified = false
		if strings.TrimSpace(d.Args.Prompt) == "" {
			return "prompt required", 2, true
		}
		worker := strings.TrimSpace(d.Args.Worker)
		if worker == "" {
			worker = strings.TrimSpace(os.Getenv("BASHY_GATEWAY_DEFAULT_WORKER"))
		}
		cat := fleetCatalog()
		tool, resolvable := gatewayDelegateTool(cat, worker)
		if worker == "" || (!resolvable && !gatewayInWeaveRoster(cat, worker)) {
			return fmt.Sprintf("worker missing or unsupported: %q is not a fleet catalog tool or weave roster member", worker), 2, true
		}
		if !resolvable {
			return fmt.Sprintf("worker missing or unsupported: %q is in the weave roster but not in the fleet catalog", worker), 2, true
		}
		// Honest worker state before any launch (Sprint 646 decision 5, O2):
		// run the tool's declared subscription check and refuse to start a
		// worker that is not signed in, reporting missing/expired/plan-limit/
		// offline instead of whatever a half-started vendor CLI prints.
		if rep := fleet.ProbeWorker(ctx, tool, gatewayWorkerProbeTimeout); rep.State != fleet.WorkerOK {
			detail := strings.TrimSpace(rep.Detail)
			if detail != "" {
				detail = ": " + detail
			}
			return fmt.Sprintf("worker %s credential state %s%s", worker, rep.State, detail), 1, true
		}
		launch, err := agentlaunch.ResolveWithCatalog(worker, agentlaunch.Options{Workspace: workdir}, fleetCatalog)
		if err != nil {
			return err.Error(), 1, true
		}
		argv = launch.Argv(d.Args.Prompt)
		argv = agentlaunch.InsertBeforePrompt(argv, chat.DelegateSubscriptionArgs(launch.ToolName))
		delegateTool = launch.ToolName
		launchEnv = launch.Env
		if len(argv) == 0 {
			return "worker unavailable", 1, true
		}
	} else if len(argv) == 0 {
		return "argv required", 2, true
	} else if gatewayPlainRun(d) {
		argv = gatewayGateArgv("run", d)
	} else {
		argv = append([]string{"bashy"}, argv...)
	}
	bin := argv[0]
	if bin == "bashy" {
		// The gate and the first-party verbs run the paired bashy, which a
		// service-started host cannot find by name on its narrow PATH.
		resolved, err := resolveGatewayBashy(gatewayBashyExecutable)
		if err != nil {
			return err.Error(), 126, verified
		}
		bin = resolved
	}
	cmd := exec.CommandContext(ctx, bin, argv[1:]...)
	cmd.Dir = workdir
	var offer *bus.GatewayRecordOffer
	if d.Verb == "delegate" {
		cmd.Env = chat.DelegateWorkerEnv(delegateTool, append(os.Environ(), launchEnv...))
	} else {
		cmd.Env = os.Environ()
		// Give only the gate this display record, on a socket the gate checks
		// back at this process, separate from the caller flag and the argv.
		// No socket (Windows): no record, and the verb reads assistant.
		if gatewayPlainRun(d) && d.record.Owner != "" && argvForRecord(d.Args.Argv) {
			d.record.Client = strings.TrimSpace(d.record.Client)
			if len(d.record.Client) > 40 {
				d.record.Client = ""
			}
			offer, _ = bus.OfferGatewayRecord(cmd, d.record)
		}
		// Apply the same contact policy when a gateway run uses a CLI route.
		switch d.Args.Argv[0] {
		case "contacts", "sphere", "peer", "herald":
			cmd.Env = append(cmd.Env, "BASHY_AGENT="+book.GatewayAgent)
		}
		if client := shapestate.CleanClient(d.Args.Client); client != "" {
			cmd.Env = append(cmd.Env, shapestate.ClientEnv+"="+client)
		}
	}
	var combined bytes.Buffer
	cmd.Stdout, cmd.Stderr = &combined, &combined
	err := offer.Run(cmd)
	out := combined.Bytes()
	if err == nil {
		return string(out), 0, verified
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return string(out), ee.ExitCode(), verified
	}
	return err.Error(), 1, verified
}

func (g *gatewayConductor) flushRecord(ctx context.Context, key string) error {
	return g.flushRecordPath(ctx, gatewayRecordPath(g.dir, key))
}

func (g *gatewayConductor) flushOutbox(ctx context.Context) error {
	dir := filepath.Join(g.dir, "gateway-tasks")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	// One record that fails must not hold back the others.
	var failed []error
	for _, entry := range entries {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		keyPath := filepath.Join(dir, entry.Name())
		r, err := readGatewayRecord(keyPath)
		if err != nil {
			failed = append(failed, fmt.Errorf("gateway record %s: %w", entry.Name(), err))
			continue
		}
		if r.AckOwed != nil {
			if _, err := os.Stat(gatewayStartedPath(keyPath)); err == nil {
				continue
			}
			if err := g.applyEvent(ctx, r.TaskID, *r.AckOwed, g.hubReturns(ctx, r.TaskID, *r.AckOwed)); err != nil {
				failed = append(failed, fmt.Errorf("request %s: %w", r.TaskID, err))
			}
			continue
		}
		// A sync-route record is owed to the pull timeline only after a pull
		// directive adopted it; a sync call that answered needs no event.
		if r.Route == "sync" && !gatewayAdopted(keyPath) {
			continue
		}
		if r.Result == nil && (r.State != "cancelled" || r.TerminalStateSent) {
			continue
		}
		if r.Result != nil && r.ResultSent && r.TerminalStateSent {
			continue
		}
		if err := g.flushRecordPath(ctx, keyPath); err != nil {
			failed = append(failed, fmt.Errorf("outcome of %s: %w", r.TaskID, err))
		}
	}
	return errors.Join(failed...)
}

// hubReturns reports whether the hub's own event feed for the task holds
// exactly this event (ID, author, kind and detail). No answer, no match.
func (g *gatewayConductor) hubReturns(ctx context.Context, taskID string, ev Event) bool {
	var want bytes.Buffer
	if json.Compact(&want, ev.Detail) != nil {
		return false
	}
	cursor := ""
	for range 100 {
		resp, err := g.client.GetEvents(ctx, taskID, cursor, directiveEventLimit)
		if err != nil {
			return false
		}
		for _, h := range resp.Events {
			var got bytes.Buffer
			if h.ID == ev.ID && h.Author == ev.Author && h.Kind == ev.Kind && json.Compact(&got, h.Detail) == nil {
				return bytes.Equal(got.Bytes(), want.Bytes())
			}
		}
		if resp.Cursor == "" || resp.Cursor == cursor || len(resp.Events) == 0 {
			return false
		}
		cursor = resp.Cursor
	}
	return false
}

func (g *gatewayConductor) flushRecordPath(ctx context.Context, path string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	// Another process may serve the same outbox (outpost's pick-up beside the
	// manager loop). Who holds the lock posts this record; the other leaves it.
	lock, err := lockfile.TryAcquire(strings.TrimSuffix(path, ".json")+".posting", lockfile.Holder{Name: "gateway-outbox", Intent: "post the outcome"})
	if errors.Is(err, lockfile.ErrHeld) {
		return nil
	}
	if err != nil {
		return err
	}
	defer lock.Release()
	r, err := readGatewayRecord(path)
	if err != nil {
		return err
	}
	if r.Result != nil && !r.ResultSent {
		if err := g.postResult(ctx, r.TaskID, *r.Result); err != nil {
			return ctx.Err()
		}
		r.ResultSent = true
		if err := writeGatewayRecord(path, r); err != nil {
			return err
		}
	}
	if !r.TerminalStateSent && (r.Result != nil || r.State == "cancelled") {
		err := g.emit(ctx, r.TaskID, "state", map[string]any{"state": r.State, "reason": r.Reason})
		if hubRefusedForGood(err) {
			fmt.Fprintf(os.Stderr, "weave conduct: posting state for %q refused: %v\n", r.TaskID, err)
			return nil // stays pending, like a result the hub does not take
		}
		if err != nil && !errors.Is(err, ErrHubConflict) {
			return err
		}
		r.TerminalStateSent = true
		if err := writeGatewayRecord(path, r); err != nil {
			return err
		}
	}
	return nil
}

func (g *gatewayConductor) poll(ctx context.Context) error {
	// One bad record or task must not hide the others.
	failed := []error{g.flushOutbox(ctx)}
	tasks, err := g.client.ListTasks(ctx)
	if err != nil {
		return errors.Join(append(failed, err)...)
	}
	for _, task := range tasks {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := g.pollTask(ctx, task); err != nil {
			failed = append(failed, fmt.Errorf("task %s: %w", task.ID, err))
		}
	}
	return errors.Join(failed...)
}

func (g *gatewayConductor) pollTask(ctx context.Context, task TaskSummary) error {
	cursorPath := gatewayCursorPath(g.dir, task.ID)
	cursorBytes, readErr := os.ReadFile(cursorPath)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return readErr
	}
	cursor := string(cursorBytes)
	resp, err := g.client.GetEvents(ctx, task.ID, cursor, directiveEventLimit)
	if err != nil {
		return err
	}
	for _, ev := range resp.Events {
		if ev.Kind != "directive" {
			continue
		}
		// The feed also holds what any client with write access to the task
		// put there. Only the gateway stamps its directives, so a run or an
		// approval without that stamp never reaches this machine's gate.
		if !gatewayStamped(ev) {
			continue
		}
		if err := g.apply(ctx, task.ID, ev); err != nil {
			return err
		}
	}
	if resp.Cursor != "" && resp.Cursor != cursor {
		if err := os.MkdirAll(filepath.Dir(cursorPath), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(cursorPath, []byte(resp.Cursor), 0o600); err != nil {
			return err
		}
	}
	return nil
}
