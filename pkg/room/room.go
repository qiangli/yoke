// Package room is the same-host "host room": the canonical registry of live
// agentic-tool instances (membership) plus an append-only event log (timeline).
//
// It is the P0 rung of the agent room mesh (docs/agent-room-mesh-design.md):
// discovery is membership, connection is the card's control socket, and the
// timeline is the coordination stream the notification bus, coach, and task
// continuity record all converge on. The Card and Event shapes are deliberately
// projection-friendly (A2A Agent Card / Matrix event) so the same-host store can
// later be pushed to a cloudbox and, eventually, federated — without changing the
// shape a member publishes.
package room

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/stateaccess"
)

// Card is one live member's record — who it is, what it is bound to, and how to
// reach it on this host.
//
// Two kinds of card share the board, and the difference is the ID:
//
//   - an AGENT SESSION card is keyed by the agent's NAME, because an agent is a
//     singleton identity on a host (one conversation store, one kb attribution,
//     one bus cursor, one API key). Mode is "interactive".
//   - a TASK card is keyed by the WORK (`weave-<issue>-<pid>`), because a task is
//     not an identity — many may run at once. Mode is "weave"/"foreman"/"meet".
//
// Keeping both in one board is deliberate: `chat sessions` should show
// everything live on the host. Keeping their ID SHAPES apart is what makes Join
// able to enforce the singleton without also refusing legitimate parallel tasks.
type Card struct {
	Turn *TurnStop `json:"turn_stop,omitempty"`

	Member          string    `json:"member,omitempty"`
	HarnessPID      int       `json:"harness_pid,omitempty"`
	HarnessStart    string    `json:"harness_start,omitempty"`
	ID              string    `json:"id"`
	Principal       string    `json:"principal,omitempty"`    // who launched it
	LaunchedBy      string    `json:"launched_by,omitempty"`  // the proven session that launched it
	LaunchStart     string    `json:"launch_start,omitempty"` // HolderStart of that session: a later one of the same name is another
	Instance        string    `json:"instance,omitempty"`     // this session's own instance, set by its launcher
	Tool            string    `json:"tool"`
	Model           string    `json:"model,omitempty"`
	Binding         string    `json:"binding"` // tool:model
	Nick            string    `json:"nick,omitempty"`
	Band            int       `json:"band,omitempty"`
	Mode            string    `json:"mode,omitempty"` // interactive | weave | foreman | meet | oneshot
	Role            string    `json:"role,omitempty"` // role alias a launch was routed under (conductor, reviewer, …), when given
	Connectors      string    `json:"connectors,omitempty"`
	Sprint          int64     `json:"sprint,omitempty"`
	Todo            string    `json:"todo,omitempty"`
	AssignmentStart time.Time `json:"assignment_start,omitzero"`
	Task            string    `json:"task,omitempty"` // what it is working on, if known
	Caps            []string  `json:"caps,omitempty"`
	CtlSock         string    `json:"ctl_sock,omitempty"` // same-host reach
	LogPath         string    `json:"log_path,omitempty"`
	// Cols/Rows are the geometry of the PTY whose raw bytes LogPath captures, so
	// a mirror can replay them at the size they were drawn for.
	Cols int `json:"cols,omitempty"`
	Rows int `json:"rows,omitempty"`
	// EventsPath is the structured-event stream this member writes, when Events.
	//
	// It is ADVERTISED rather than recomputed. A reader used to reconstruct it
	// from binding+pid, which meant two functions had to agree on a hash forever
	// and a card could not move its own stream. A card already publishes its
	// socket and its log; its event stream is the same category of fact.
	EventsPath string `json:"events_path,omitempty"`
	// PID is the process whose liveness the membership tracks — the room prunes a
	// card whose pid is gone on read, so it never asserts a dead member is live.
	PID int `json:"pid"`
	// OwnerPID is the stable agent-harness process that owns this session.
	// Short-lived Bashy commands are descendants of it even when a shell or
	// watcher process sits between them and the harness. It is an attribution
	// claim within the host OS trust boundary, not a cryptographic credential.
	OwnerPID int `json:"owner_pid,omitempty"`
	// SessionClaim is a one-way digest of the stable tool-session identifier
	// inherited by the agent and its command subprocesses. The raw vendor
	// session identifier must never enter this public room card.
	SessionClaim string `json:"session_claim,omitempty"`
	// HolderStart is the OS-reported start time of the holder process at
	// claim time — "1791590579.207208" on darwin, boot ticks on Linux. A
	// liveness probe answers for a pid, and pids are recycled; the start
	// time is what says the pid now wearing the number is the same process
	// that claimed the card. Opaque by design: only ever compared against
	// the same OS's fresh answer, never interpreted. Empty when the OS
	// cannot answer, and the identity proof is then skipped rather than
	// fenced on nothing.
	HolderStart string `json:"holder_start,omitempty"`
	Cwd         string `json:"cwd,omitempty"`
	Native      bool   `json:"native,omitempty"` // self-governing harness (ycode)
	Events      bool   `json:"events,omitempty"` // speaks a structured event channel
	Joined      string `json:"joined"`
	// Updated is the last publisher heartbeat. Joined is the assignment start
	// and must not be rewritten by a heartbeat; consumers need both elapsed
	// work time and liveness freshness.
	Updated string `json:"updated,omitempty"`
	// LeaseUntil bounds externally reported work whose worker is not a distinct
	// local process. The managing orchestrator renews it; expiry makes the card
	// stale even while the manager process remains alive.
	LeaseUntil string `json:"lease_until,omitempty"`
}

// CapInboxDelivery means the member's owning harness watches its unified inbox
// and injects unread input through the member's real control transport. It is a
// delivery capability, not merely a background process printing to a terminal.
const CapInboxDelivery = "inbox-delivery-v1"

// CapInboxStream means an external agent harness owns the member's foreground
// stdout and is responsible for retaining and reading its inbox event stream.
// Unlike CapInboxDelivery, Bashy is not claiming it can inject a model turn.
const CapInboxStream = "inbox-stream-v1"

// CapKeyboardControl means the member's control channel accepts one
// exclusive keyboard controller (`chat attach --control`, story
// 43eec872b99f). Sessions started by an older bashy do not advertise it;
// steering them still works, keyboard control requires a restart.
const CapKeyboardControl = "keyboard-control-v1"

// CapReplyText identifies an answer stream without a tool terminal.
const CapReplyText = "reply-text-v1"

// HasCapability reports an exact capability advertised by a room member.
func HasCapability(c Card, capability string) bool {
	for _, candidate := range c.Caps {
		if candidate == capability {
			return true
		}
	}
	return false
}

// Event is one timeline entry — a join/leave/steer/command/status/note the room records.
type Event struct {
	SenderLabel string `json:"sender_label,omitempty"` // display only, never a principal

	Seq       int64  `json:"seq"`
	TS        string `json:"ts"`
	Type      string `json:"type"` // join | leave | steer | command | interrupt | status | note | notify | sprint | handoff | todo | approval | usage | inbound
	Actor     string `json:"actor,omitempty"`
	Target    string `json:"target,omitempty"`
	Body      string `json:"body,omitempty"`
	Principal string `json:"principal,omitempty"` // who sent this notification (REQUIRED for notify)
	Topic     string `json:"topic,omitempty"`     // topic broadcast key
	Room      string `json:"room,omitempty"`      // room-scoped addressing
	To        string `json:"to,omitempty"`        // 1:1 recipient (session or role)
	// Priority selects the DELIVERY TIER a subscriber's sidecar uses: "" or
	// "queued" is read at a turn boundary, "interrupt" may break into a running
	// turn. It is a REQUEST, not a guarantee — the subscriber decides whose
	// interrupts it accepts, so an unauthorized or rate-limited interrupt is
	// demoted to queued rather than honoured or dropped.
	Priority string `json:"priority,omitempty"`
	// Activity is the compact, durable fact emitted after a successful Coreutils
	// transaction.  It deliberately carries references, never operation bodies
	// or output.  Consumers use FetchRef under their own authorization to obtain
	// details.
	Activity *Activity `json:"activity,omitempty"`
	// MatchReason records why this addressed event reached its recipient (for
	// example owner, assignment, mention, membership, or subscription).
	MatchReason string `json:"match_reason,omitempty"`
}

// Activity is the versioned wire contract for a committed state change. Keep
// this shape additive: the room timeline is also consumed by the CLI, web,
// recovery and background paths.
type Activity struct {
	ID            string    `json:"id"`
	Version       int       `json:"version"`
	Actor         string    `json:"actor"`
	Verb          string    `json:"verb"`
	Noun          string    `json:"noun"`
	ObjectRef     string    `json:"object_ref"`
	Repo          string    `json:"repo,omitempty"`
	Sprint        string    `json:"sprint,omitempty"`
	Topic         string    `json:"topic,omitempty"`
	Origin        string    `json:"origin,omitempty"`
	CorrelationID string    `json:"correlation_id,omitempty"`
	Priority      string    `json:"priority,omitempty"`
	Timestamp     time.Time `json:"timestamp"`
	FetchRef      string    `json:"fetch_ref,omitempty"`
	Summary       string    `json:"summary"`
}

// Validate rejects incomplete envelopes before they can become durable facts.
func (a Activity) Validate() error {
	if strings.TrimSpace(a.ID) == "" || a.Version <= 0 || strings.TrimSpace(a.Actor) == "" ||
		strings.TrimSpace(a.Verb) == "" || strings.TrimSpace(a.Noun) == "" ||
		strings.TrimSpace(a.ObjectRef) == "" || a.Timestamp.IsZero() || strings.TrimSpace(a.Summary) == "" {
		return fmt.Errorf("activity: id, version, actor, verb, noun, object_ref, timestamp, and summary are required")
	}
	if len(a.Summary) > 160 {
		return fmt.Errorf("activity: summary exceeds 160 bytes")
	}
	return nil
}

const (
	EventJoin  = "join"
	EventLeave = "leave"
	EventSteer = "steer"
	// EventSteerCheck records who was allowed or refused to steer whom, and by
	// which right. It never carries the text.
	EventSteerCheck = "steer_check"
	EventCommand    = "command"
	EventInterrupt  = "interrupt"
	EventGrant      = "grant"
	EventStatus     = "status"
	EventNote       = "note"
	EventNotify     = "notify"
	EventAck        = "ack"

	// The host event log's domain types (bashy events). They ride the same
	// timeline as join/leave/notify — there is no second log — and are told apart
	// by Type: Target names the object ("sprint:#418", "todo:9ba6d26c",
	// "handoff:<id>"), Topic the sub-kind (a thread kind, a status, a verb), Body
	// a short clipped summary. Details stay in the owning store.
	EventSprint   = "sprint"   // a sprint thread entry, every kind (stage, progress, decision, ...)
	EventHandoff  = "handoff"  // a handoff created, claimed (resume --claim) or cancelled
	EventTodo     = "todo"     // a todo item changed status
	EventApproval = "approval" // a human/operator approval decision
	EventUsage    = "usage"    // a model/tool usage record
	EventInbound  = "inbound"  // a message that arrived from outside the host
	// TopicQuotaObservation carries a sanitized quotaobs.Observation in a usage event.
	TopicQuotaObservation = "quota-observation-v1"
)

// Brief clips a free-text body to at most max bytes without splitting a UTF-8
// sequence, so a producer can attach a summary without copying an operation's
// whole output onto the host log.
func Brief(s string, max int) string {
	s = strings.TrimSpace(s)
	if max <= 0 || len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}

// Record appends a domain event to the host log. It is best effort by design:
// the state change a producer just committed is the transaction, and an event
// log that could fail it would be worse than one that occasionally lags.
func Record(typ, actor, target, topic, body string) {
	_ = Emit(Event{Type: typ, Actor: actor, Target: target, Topic: topic, Body: Brief(body, 280)})
}

var appendMu sync.Mutex

var agentClaimUnsafe = regexp.MustCompile(`[^a-zA-Z0-9]+`)

var agentInstanceSuffix = regexp.MustCompile(`^(.*[a-zA-Z0-9].*)\+([0-9]+)$`)

// AgentClaimID maps a registered fleet agent name to the room key used by
// every singleton session surface. It deliberately preserves chat's original
// host identity spelling so existing conversation stores, sockets, and command
// targets do not move when the shared claim contract is adopted.
//
// Keep the public fleet name in Card.Nick. This value is the collision-safe
// room/storage key, not a replacement for the human-facing identity.
func AgentClaimID(name string) string {
	claim := strings.TrimSpace(name)
	// name+N is instance N of the same identity (the plus-address convention),
	// started when name is already live; the suffix survives as written so the
	// printed id is the one steer/attach resolve.
	if m := agentInstanceSuffix.FindStringSubmatch(claim); m != nil {
		return AgentClaimID(m[1]) + "+" + m[2]
	}
	claim = strings.Trim(agentClaimUnsafe.ReplaceAllString(claim, "-"), "-")
	if claim == "" {
		return "agent"
	}
	return claim
}

// Dir resolves the room root:
//
//	$BASHY_ROOM_DIR     the specific override, most precise
//	$BASHY_HOME/room    the whole bashy home relocated (tests, sandboxed runs)
//	~/.bashy/room       the default, unchanged
//
// The MIDDLE rung is not cosmetic. $BASHY_HOME is the documented way to
// relocate a whole bashy home, and sprint, foreman and webconsole all honour
// it for exactly that reason. Room did not, so a run sandboxed with
// $BASHY_HOME got an isolated sprint store whose stage announcements, mb posts
// and bus events still landed on the SHARED host board. Two smoke tests
// announced a throwaway sprint onto the operator's real board that way, and
// mb is append-only, so neither could be taken back.
//
// A sandbox that silently leaks is worse than no sandbox: the caller believes
// they are isolated, so nothing prompts them to check.
func Dir() string {
	if d := strings.TrimSpace(os.Getenv("BASHY_ROOM_DIR")); d != "" {
		return d
	}
	if h := strings.TrimSpace(os.Getenv("BASHY_HOME")); h != "" {
		return filepath.Join(h, "room")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "bashy-room")
	}
	return filepath.Join(home, ".bashy", "room")
}

func membersDir() (string, error) {
	d := filepath.Join(Dir(), "members")
	return d, os.MkdirAll(d, 0o700)
}

// memberClaimsLockPath stays outside members/: that directory is the public
// membership set, and consumers are entitled to treat every regular entry in
// it as a card. Synchronization metadata beside the set preserves that
// invariant while still coordinating every Join process on the host.
func memberClaimsLockPath() string { return filepath.Join(Dir(), "member-claims.lock") }

const memberClaimsStore = "room member registry"

// lockMemberClaims takes the member-claims lock, diagnosing a sandbox denial
// as such rather than reporting it like an ordinary I/O failure.
func lockMemberClaims(h lockfile.Holder, try bool) (*lockfile.Lock, error) {
	acquire := lockfile.Acquire
	if try {
		acquire = lockfile.TryAcquire
	}
	l, err := acquire(memberClaimsLockPath(), h)
	return l, stateaccess.Diagnose(memberClaimsStore, memberClaimsLockPath(), err)
}

// Preflight proves this session may write the room's member registry and
// timeline, without locking either.
func Preflight() error {
	if err := stateaccess.CheckLock(memberClaimsStore, memberClaimsLockPath()); err != nil {
		return err
	}
	return stateaccess.CheckLock("room timeline", filepath.Join(Dir(), "timeline.jsonl"))
}

func timelinePath() (string, error) {
	if err := os.MkdirAll(Dir(), 0o700); err != nil {
		return "", err
	}
	return filepath.Join(Dir(), "timeline.jsonl"), nil
}

func now() string { return time.Now().UTC().Format(time.RFC3339) }

// memberPath keeps opaque member IDs out of host path syntax. In particular,
// ':' is invalid in a Windows filename, while '/', '\\', and '..' must never
// let an ID escape the members directory on any host.
func memberPath(dir, id string) string {
	name := base64.RawURLEncoding.EncodeToString([]byte(id))
	return filepath.Join(dir, "id-"+name+".json")
}

func legacyMemberPath(dir, id string) (string, bool) {
	if id == "" || filepath.Base(id) != id || strings.ContainsAny(id, `/\\`) {
		return "", false
	}
	return filepath.Join(dir, id+".json"), true
}

// ErrLive reports that the id being joined is already held by a LIVE member.
// Callers unwrap it to tell "someone else is already this" apart from an I/O
// failure, and to say something useful about it.
type ErrLive struct {
	ID  string
	PID int
}

func (e *ErrLive) Error() string {
	return fmt.Sprintf("room: %q is already live (pid %d)", e.ID, e.PID)
}

// Join CLAIMS a membership id and records a join event — on an arrival: a
// fresh claim, or reclaiming a stale card. Revising a card the same live
// holder already holds is an update and emits no event.
//
// It is a claim, not a write. It used to be an unconditional WriteFile, so a
// second member taking an id already in use silently overwrote the first's card
// — and the first's Leave then deleted the survivor's. Nothing reported it,
// which is how two processes came to share one identity, one control socket and
// one bus cursor while looking like two healthy members.
//
// Re-joining an id this process already holds is an UPDATE and still succeeds:
// a member revises its own card (task, caps) as it works.
//
// A stale card left by a crash is not a conflict — its pid is dead, so it is
// reclaimed here exactly as Members would prune it on read. Reading is the
// reconciliation; there is still no sweeper.
func Join(c Card) error {
	dir, err := membersDir()
	if err != nil {
		return err
	}
	claimLock, err := lockMemberClaims(lockfile.Holder{
		Name: c.ID, PID: c.PID, Intent: "claim room member identity",
	}, false)
	if err != nil {
		return fmt.Errorf("room: serialize member claim: %w", err)
	}
	defer claimLock.Release()
	path := memberPath(dir, c.ID)
	prior, ok := readCard(path)
	legacy := ""
	if !ok {
		if candidate, safe := legacyMemberPath(dir, c.ID); safe {
			legacy = candidate
			prior, ok = readCard(candidate)
		}
	}
	revision := false
	if ok {
		// The holder, not the writer (see card_holder.go). A session card's
		// writer is a per-turn child command and is dead between turns, so
		// fencing on it let a plain Join overwrite a LIVE instance card — and a
		// plain Join carries no session digest, so it cannot prove it is that
		// instance's owning session. ClaimSession is the path that can.
		holder := holderPID(prior)
		if heldByOtherThan(prior, c.PID) {
			return &ErrLive{ID: c.ID, PID: holder}
		}
		if holder == c.PID {
			// Revising a card this live holder already holds is an update,
			// not an arrival — recorded by the card's Updated stamp, not by
			// another join event (3347a701: geometry republishes on every
			// resize step rendered as dozens of joins for one session).
			revision = cardAlive(prior)
			c.Turn = prior.Turn
			if !prior.AssignmentStart.IsZero() {
				c.Todo = prior.Todo
				c.Sprint, c.Task, c.AssignmentStart = prior.Sprint, prior.Task, prior.AssignmentStart
			}
			// The same holder revising its own card. Carry the fence forward:
			// a card left in place but claiming nothing refuses nobody, which
			// is the same end state as deleting it.
			if c.Joined == "" {
				c.Joined = prior.Joined
			}
			if c.OwnerPID == 0 {
				c.OwnerPID = prior.OwnerPID
			}
			if c.SessionClaim == "" {
				c.SessionClaim = prior.SessionClaim
			}
		}
	}
	if c.Joined == "" {
		c.Joined = now()
	}
	c.Updated = now()
	if err := writeCardFile(path, c); err != nil {
		return err
	}
	if legacy != "" && legacy != path {
		_ = os.Remove(legacy)
	}
	if revision {
		return nil
	}
	body := c.Binding
	if c.Connectors != "" {
		if body != "" {
			body += " — " + c.Connectors
		} else {
			body = c.Connectors
		}
	}
	return Emit(Event{Type: EventJoin, Actor: c.Principal, Target: c.ID, Body: body})
}

// writeCardFile persists a card ATOMICALLY. Shared by Join and ClaimSession so
// the two claim paths cannot drift on encoding, durability or file mode — the
// second one was written by copying the first, which is exactly how they would.
//
// It was an os.WriteFile, which truncates before it writes. Every reader in
// this package treats an unparseable card as NO CARD (readCard), so a reader
// landing in that window — or after a crash or a full disk left the card
// half-written — sees a live instance as absent, and an absent claim fences
// nobody. Staging a complete file and renaming it over the old one means a
// reader sees either the previous card or the new one; the fsync is what makes
// that true across a power loss rather than only across a concurrent read.
//
// The staging file is deliberately OUTSIDE members/: that directory is the
// public membership set and consumers are entitled to treat every entry in it
// as a card (same reasoning as memberClaimsLockPath).
//
// It also stamps HolderStart, here for the same anti-drift reason: the stamp
// and the cardAlive check that judges it are two halves of one rule, and two
// claim paths stamping independently is how they would come to disagree.
func writeCardFile(path string, c Card) error {
	if start, ok := pidStart(holderPID(c)); ok {
		c.HolderStart = start
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	stage, err := os.CreateTemp(Dir(), "card-*.tmp")
	if err != nil {
		return err
	}
	tmp := stage.Name()
	defer func() {
		// Only reached when the rename did not happen; after a successful
		// rename the path no longer exists and the remove is a no-op.
		_ = os.Remove(tmp)
	}()
	if err := stage.Chmod(0o600); err != nil {
		_ = stage.Close()
		return err
	}
	if _, err := stage.Write(b); err != nil {
		_ = stage.Close()
		return err
	}
	if err := stage.Sync(); err != nil {
		_ = stage.Close()
		return err
	}
	if err := stage.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// PeekMember reads one current card without scanning or pruning the room.
// Callers following a launch must also check its original process and start.
func PeekMember(id string) (Card, bool) {
	c, ok := readCard(memberPath(filepath.Join(Dir(), "members"), id))
	return c, ok && c.ID == id && cardAlive(c)
}

// readCard loads one card file. A missing or unreadable card is "no card" —
// membership is advisory and a garbled file must never wedge a claim.
func readCard(path string) (Card, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Card{}, false
	}
	var c Card
	if json.Unmarshal(b, &c) != nil || c.ID == "" {
		return Card{}, false
	}
	return c, true
}

// Leave removes THIS PROCESS'S membership card and records a leave event.
//
// The pid check is load-bearing, not defensive dressing. Every caller pairs
// `Join` with a deferred `Leave`, and that defer runs whether the Join was
// granted or REFUSED — so without this, a process that lost a claim would
// evict the winner's card on its way out and hand the id back to nobody.
// Leaving an id you do not hold is a no-op, not an error.
func Leave(id string) {
	LeavePID(id, os.Getpid())
}

// LeavePID removes a membership card owned by pid.
//
// Most members own their card directly and use Leave, which supplies the
// caller's pid. External orchestrators are different: a short-lived `bashy`
// command publishes work on behalf of its long-lived parent and a later
// command retires that same card. LeavePID lets that launcher prove the same
// parent still owns the card without weakening the incumbent protection.
// It takes the SAME lock the claim paths take, and re-reads under it. Without
// that, the read that proved the card was ours and the remove that acted on it
// straddled a window in which a stale card could be legitimately reclaimed by
// somebody else — and the remove then deleted the NEW holder's card.
func LeavePID(id string, pid int) {
	dir, err := membersDir()
	if err != nil {
		return
	}
	claimLock, err := lockMemberClaims(lockfile.Holder{
		Name: id, PID: os.Getpid(), Intent: "retire room member identity",
	}, false)
	if err != nil {
		return
	}
	defer claimLock.Release()

	path := memberPath(dir, id)
	if _, ok := readCard(path); !ok {
		if legacy, safe := legacyMemberPath(dir, id); safe {
			path = legacy
		}
	}
	// Holder liveness, not writer liveness: a per-turn child command's deferred
	// Leave used to evict the card of the live harness that spawned it, because
	// the card's recorded writer pid was that child's dead predecessor.
	if prior, ok := readCard(path); ok && heldByOtherThan(prior, pid) {
		return
	}
	_ = os.Remove(path)
	_ = Emit(Event{Type: EventLeave, Target: id})
}

// RemoveMember removes a membership card for id regardless of whether the
// holder pid is alive. It takes the same member-claims lock LeavePID uses
// and returns the removed card, whether a card was found and removed, and any
// error encountered.
func RemoveMember(id string) (Card, bool, error) {
	dir, err := membersDir()
	if err != nil {
		return Card{}, false, err
	}
	claimLock, err := lockMemberClaims(lockfile.Holder{
		Name: id, PID: os.Getpid(), Intent: "remove room member identity",
	}, false)
	if err != nil {
		return Card{}, false, fmt.Errorf("room: serialize member removal: %w", err)
	}
	defer claimLock.Release()

	path := memberPath(dir, id)
	prior, ok := readCard(path)
	legacyPath := ""
	if !ok {
		if legacy, safe := legacyMemberPath(dir, id); safe {
			legacyPath = legacy
			prior, ok = readCard(legacy)
			if ok {
				path = legacy
			}
		}
	}
	if !ok {
		return Card{}, false, nil
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return Card{}, false, err
	}
	if legacyPath != "" && legacyPath != path {
		_ = os.Remove(legacyPath)
	}
	_ = Emit(Event{Type: EventLeave, Target: id})
	return prior, true, nil
}

// Members returns the live membership, newest first, pruning any card whose
// HOLDER is gone (a crash left the file behind). Reading IS the reconciliation
// — no sweeper, so the board never asserts a dead member is live.
//
// It pruned on Card.PID, the per-turn writer, so between two turns of a live
// agent session it DELETED that session's claim; the next competing session
// then found no incumbent to be refused by. The holder rule (card_holder.go) is
// the same one ClaimSession fences on, which is the point: when the reader and
// the claim disagreed about who was alive, the claim lost.
//
// Deletion is a TRY, never a wait. Members is called from inside
// WithMemberClaimsGuard (weave's agent retirement reads the board while holding
// the claim lock), so blocking for that lock here would deadlock the caller.
// The returned view is already correct without the deletion; a skipped prune is
// retried by the next reader.
func Members() ([]Card, error) {
	return readMembers(true)
}

// PeekMembers reports the live set without creating directories or pruning
// stale cards. Cleanup dry runs use this so observing a room cannot change it.
func PeekMembers() ([]Card, error) { return readMembers(false) }

func readMembers(prune bool) ([]Card, error) {
	var dir string
	var err error
	if prune {
		dir, err = membersDir()
	} else {
		dir = filepath.Join(Dir(), "members")
	}
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !prune && os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []Card
	var stale []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		p := filepath.Join(dir, e.Name())
		c, ok := readCard(p)
		if !ok {
			continue
		}
		if !cardAlive(c) {
			stale = append(stale, p)
			continue
		}
		out = append(out, c)
	}
	if prune {
		pruneStaleCards(stale)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Joined > out[j].Joined })
	return out, nil
}

// pruneStaleCards removes cards read as dead, under the claim lock and only if
// they are STILL dead.
//
// The re-read is the whole point: a stale card is reclaimable, so between the
// read above and this removal a live member may legitimately have taken the id,
// and deleting its card would leave that member believing it held a claim that
// no longer existed — the same unowned-but-believed-owned state the fencing in
// Join and ClaimSession exists to prevent.
func pruneStaleCards(paths []string) {
	if len(paths) == 0 {
		return
	}
	claimLock, err := lockMemberClaims(lockfile.Holder{
		Name: "room-prune", PID: os.Getpid(), Intent: "prune stale member cards",
	}, true)
	if err != nil {
		return // held: a claim is in flight, or this process already holds it
	}
	defer claimLock.Release()
	for _, p := range paths {
		if c, ok := readCard(p); ok && (cardAlive(c) || heldOutOfReach(c)) {
			continue
		}
		_ = os.Remove(p)
	}
}

// Find resolves an id to a live member. A unique id/nick prefix matches, so an
// operator can type `elif` when only one such member is up.
func Find(id string) (Card, bool, error) {
	id = strings.TrimSpace(id)
	members, err := Members()
	if err != nil {
		return Card{}, false, err
	}
	if id == "" {
		if len(members) == 1 {
			return members[0], true, nil
		}
		return Card{}, false, nil
	}
	for _, c := range members {
		if c.ID == id {
			return c, true, nil
		}
	}
	var pref []Card
	for _, c := range members {
		if strings.HasPrefix(c.ID, id) || strings.EqualFold(c.Nick, id) {
			pref = append(pref, c)
		}
	}
	if len(pref) == 1 {
		return pref[0], true, nil
	}
	return Card{}, false, nil // 0 or ambiguous — caller reports the count
}

// Emit appends an event to the timeline. Seq is never stored — Timeline
// recomputes it from line position plus the archive offset on every read
// (see archive.go) — so the append itself stays a plain, cheap write.
//
// The append is guarded by appendMu (in-process) AND a short cross-process
// lock (see timelineLockPath) — the latter is what makes it safe for
// RotateTimeline to later rewrite this same file: without it, a rewrite
// racing a concurrent process's append could silently drop that append.
// Locking is best-effort, matching pkg/bus's withBoardLock: on any failure to
// acquire (contention, or advisory locking unsupported on this platform) the
// append still proceeds, which is the pre-existing behavior this must not
// regress.
//
// Rotation runs opportunistically after the append, outside both locks and
// throttled — see rotateTimelineOpportunistic — so a hygiene sweep never
// sits on the critical path of recording an event.
func Emit(e Event) error {
	path, err := timelinePath()
	if err != nil {
		return err
	}
	if e.TS == "" {
		e.TS = time.Now().UTC().Format(time.RFC3339)
	}
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}

	appendMu.Lock()
	lock, lerr := lockfile.AcquireWithin(timelineLockPath(), 2*time.Second, lockfile.Holder{
		Name: "room-emit", PID: os.Getpid(), Intent: "append",
	})
	f, ferr := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	var werr, cerr error
	if ferr == nil {
		_, werr = f.Write(append(b, '\n'))
		cerr = f.Close()
	}
	if lerr == nil {
		lock.Release()
	}
	appendMu.Unlock()
	if ferr != nil {
		return ferr
	}
	if werr != nil {
		return werr
	}
	if cerr != nil {
		return cerr
	}

	rotateTimelineOpportunistic()
	return nil
}

// Timeline returns the last n events (all when n <= 0), oldest-first. Seq is
// LINE POSITION PLUS archivedThrough(): the file itself only ever holds the
// live tail once rotation has run, so the offset is what keeps a seq stable
// across a rotation that removed everything before it.
func Timeline(n int) ([]Event, error) {
	path, err := timelinePath()
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var all []Event
	seq := archivedThrough()
	for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var e Event
		if json.Unmarshal([]byte(line), &e) != nil {
			continue
		}
		seq++
		e.Seq = seq
		all = append(all, e)
	}
	if n > 0 && len(all) > n {
		all = all[len(all)-n:]
	}
	return all, nil
}

// Notify publishes a notification event to the timeline after enforcing the
// REPORT/AUTHOR invariant: every notification must carry a non-empty Principal
// asserting who sent it. A notification with no principal is rejected.
func Notify(e Event) error {
	if strings.TrimSpace(e.Principal) == "" {
		return fmt.Errorf("notify: principal is required (REPORT/AUTHOR invariant)")
	}
	if e.Type == "" {
		e.Type = EventNotify
	}
	return Emit(e)
}
