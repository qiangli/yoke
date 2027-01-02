package weave

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/qiangli/yoke/pkg/fleet"
	todopkg "github.com/qiangli/yoke/pkg/todo"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/qiangli/coreutils/pkg/weavecli"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/issue"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
)

// weaveStory is the epic/sprint layer above the task queue: the DURABLE
// unit a conductor owns and hands off. Tasks (weaveItem) are its
// ephemeral workers; the sprint carries the spec, acceptance, kanban
// position, a continuity record (the resume brief a fresh conductor
// reads after an interruption), a thread, and a conductor lease. This
// is what makes conductor switches — graceful handoff OR recovery from
// a SIGKILL/token-exhaustion death — work: the successor reconstructs
// state from the sprint, never from the dead conductor's memory.
type weaveStory struct {
	ID int64 `json:"id"`
	// UUID and Slug are the sprint's other two handles (D14): the identity
	// across hosts and the readable name. Minted on demand when a card lacks
	// them — see sprint_handles.go.
	UUID            string       `json:"uuid,omitempty"`
	Slug            string       `json:"slug,omitempty"`
	Title           string       `json:"title"`
	Epic            string       `json:"epic,omitempty"`         // grouping label
	PrimaryGoal     string       `json:"primary_goal,omitempty"` // one-sentence outcome the manager protects
	SpecRef         string       `json:"spec_ref,omitempty"`     // handoff/spec doc reference
	Acceptance      string       `json:"acceptance,omitempty"`   // done criteria
	Column          string       `json:"column"`                 // backlog|doing|done
	Continuity      string       `json:"continuity,omitempty"`   // the resume brief
	Owner           string       `json:"owner,omitempty"`        // durable coordination identity across pauses
	Reviewer        string       `json:"reviewer,omitempty"`
	Offer           *reviewOffer `json:"review_offer,omitempty"`
	ReviewerSession string       `json:"reviewer_session,omitempty"`
	ReviewerStart   string       `json:"reviewer_start,omitempty"`
	AssignedManager string       `json:"assigned_manager,omitempty"`
	Plan            *sprintPlan  `json:"supervision,omitempty"`
	PoolLease       string       `json:"pool_lease,omitempty"`
	Successor       string       `json:"successor,omitempty"` // retired seat mail and follow-ups
	// SupersededBy / Supersedes link a superseded sprint and its replacement
	// both ways (S914 W4, sprint supersede).
	SupersededBy string           `json:"superseded_by,omitempty"`
	Supersedes   []string         `json:"supersedes,omitempty"`
	Goal         []sprintGoalItem `json:"goal,omitempty"`        // durable outcomes; completion is derived
	StoryRoots   []string         `json:"story_roots,omitempty"` // repo todo stores contributing stories
	// RecordColumn is the column last written to the sprint's committed record
	// (sprint_repo_record.go); empty when none was written.
	RecordColumn string           `json:"record_column,omitempty"`
	Execution    sprintExecution  `json:"execution,omitempty"`   // policy + current focus, never a copied order
	Lease        *weaveStoryLease `json:"lease,omitempty"`       // current conductor + heartbeat
	LeaseEpoch   uint64           `json:"lease_epoch,omitempty"` // fencing token: bumped each time the seat changes hands
	LeaseRev     uint64           `json:"lease_rev,omitempty"`   // coord CAS token: bumped on every committed lease write, kept across release
	Thread       []weaveComment   `json:"thread,omitempty"`      // sprint-level history
	Runs         []sprintRun      `json:"runs,omitempty"`        // linked weave runs, CROSS-REPO
	Arena        *sprintArena     `json:"arena,omitempty"`
	// Keep prior pool managers reachable through sprint end.
	RetainedPoolLeases []string `json:"retained_pool_leases,omitempty"`
	// Boxes are the sprint's TIME CYCLES, oldest first — orthogonal to Column
	// (position) and Lease (conductor liveness). A sprint is stopped and
	// restarted freely over its life, so this is a LIST: one entry per
	// start/stop cycle, the last running if it has no StoppedAt. The history is
	// the point — see weave_story_box.go.
	Boxes []weaveStoryBox `json:"boxes,omitempty"`
	// Contact is how to reach the conductor while this sprint runs — a meet
	// room to talk in, and a bus topic to make someone notice. See
	// weave_story_contact.go.
	Contact     *sprintContact     `json:"contact,omitempty"`
	QuotaImmune *quotaImmuneRecord `json:"quota_immune,omitempty"`
	// Capabilities are the impacted capability IDs `sprint end` gates on —
	// see sprint_capability_gate.go. Empty means no capability gate.
	Capabilities    []sprintCapability `json:"capabilities,omitempty"`
	Directives      []SprintDirective  `json:"directives,omitempty"`
	NextDirectiveID int64              `json:"next_directive_id,omitempty"`
	// Budget is the paid-work record (Sprint 926, sprint_budget.go): range,
	// weights and the accepted bid. Host-local, like the rest of the card.
	Budget    *sprintBudget `json:"budget,omitempty"`
	Created   time.Time     `json:"created"`
	UpdatedAt time.Time     `json:"updated_at,omitempty"`
}

// sprintRun links a sprint to a weave run (issue) in a SPECIFIC repo.
// A sprint spans multiple repos; each repo keeps its own per-repo weave
// queue, so a durable link is (opaque queue tag, id). Repo remains the human
// label; Queue prevents an old same-named checkout from changing its meaning.
type sprintRun struct {
	Progress *sprintWorkerProgress `json:"progress,omitempty"`
	Repo     string                `json:"repo"`
	ID       int64                 `json:"id"`
	Queue    string                `json:"queue,omitempty"` // stable opaque <repo>-<path-hash> queue identity
	// Born is the linked run's creation time — the GENERATION discriminator.
	//
	// Queue identity names a CHECKOUT, not a run. Issue ids are queue-local
	// and RECYCLED: prune a queue and the next `weave add` reuses the freed
	// numbers. So (repo, queue, id) is not a stable name for a unit of work,
	// and a brand-new run silently inherits the identity of a retired one —
	// which made `sprint link` refuse three legitimate links across two
	// sprints, each time reporting the run as "already linked" to a sprint
	// that had long since shipped.
	//
	// Created is set once by `weave add` and never rewritten, so it separates
	// generations without a schema migration or a new id space. Empty on
	// records written before this field existed; see sameSprintRun for how
	// those are handled.
	Born time.Time `json:"born,omitempty"`
	// Story is the sprint story this run delivers, recorded by
	// `sprint link --story`. It is the explicit, cross-repo join acceptance
	// rates from; empty means the link names no story (see
	// sprintLadderDelivery for the legacy joins still honored).
	Story string `json:"story,omitempty"`
}

// weaveStoryLease is the conductor lease on a sprint. Liveness is a
// HEARTBEAT, not a PID: an LLM conductor invokes weave commands
// ephemerally (no stable process), so a lease goes stale when its
// holder stops checkpointing (death by SIGKILL / token exhaustion /
// OOM). A graceful handoff clears it; a successor takes a stale one.
//
// AttachedPID does not overturn that — it is the exception that proves it.
// The heartbeat rule is the only one available when nothing is running, and
// it stays the rule. But when a process IS holding the seat open, refusing to
// record which one throws away the single piece of evidence that can be
// rechecked at read time, and leaves a killed watch looking alive for a TTL.
type weaveStoryLease struct {
	TokenHash string    `json:"token_hash,omitempty"`
	Holder    string    `json:"holder"`
	At        time.Time `json:"at"`
	// AttachedPID is set ONLY while a foreground process is holding this seat
	// open on this host — today the `sprint take/start --watch` stream. It is
	// not a second liveness model competing with the heartbeat; it is what
	// makes the heartbeat's own claim checkable in the one case where the
	// heartbeat lies.
	//
	// The lie is specific. An attached watch beats every TTL/3, so its last
	// beat is up to ten minutes old when the process dies — and a heartbeat
	// records only that somebody was alive THEN. Killed at beat+1s, the seat
	// goes on reading healthy for the rest of the TTL with nothing running,
	// which is exactly the ghost `bashy agent` reported. A holder that named
	// no process could not be caught out; one that names its own can.
	//
	// Zero is the ordinary case and means "no process claims to be holding
	// this open" — an ephemeral conductor refreshing by reading its mail
	// (RefreshSprintOwnerActivity) MUST clear it, because a one-shot read's
	// pid dies with the command and would otherwise sentence the seat to
	// death the moment the read returned.
	AttachedPID int `json:"attached_pid,omitempty"`

	// Instance and Session say WHICH CONVERSATION holds this seat, and under
	// which owning session.
	//
	// Holder is a name, and a name is no longer unique to one conversation: a
	// family may have several live instances, all answering to it. So the
	// holder alone cannot tell a heartbeat from a second driver — see
	// sprint_lease_instance.go, which is where that decision lives. Empty
	// means a legacy or unattributed lease and is accepted unchanged; live
	// conductors took their seats before these fields existed.
	Instance string `json:"instance,omitempty"`
	Session  string `json:"session,omitempty"`
}

// SprintLeaseTTL is how long a conductor's heartbeat stays believable.
//
// EXPORTED because it is not private policy: `bashy agent` grades the very
// same lease when it projects the board into the live-work roster, and a
// roster ageing leases on a different clock than the board reports a conductor
// the board has already released. It carried a hand-copied literal until an
// unageable lease shipped; a constant other modules can name is the only form
// of that agreement a compiler checks.
const SprintLeaseTTL = 30 * time.Minute

var weaveStoryColumns = []string{"backlog", "doing", "done"}

func isValidColumn(c string) bool {
	for _, v := range weaveStoryColumns {
		if v == c {
			return true
		}
	}
	return false
}

func findWeaveStory(q *weaveQueue, id int64) *weaveStory {
	for _, s := range q.Stories {
		if s.ID == id {
			return s
		}
	}
	return nil
}

// weaveStoryLeaseState returns a short human marker for a sprint's lease:
// holder + fresh/STALE/free. Stale = heartbeat older than SprintLeaseTTL.
func weaveStoryLeaseState(s *weaveStory) (holder string, stale bool, free bool) {
	l := s.seat()
	switch l.Live(time.Now()) {
	case role.LivenessVacant:
		return "", false, true
	case role.LivenessLive:
		return l.Holder, false, false
	default:
		// Lapsed AND unknown both read as stale to this caller, which only has
		// two words. They are not the same thing — see role.LivenessUnknown —
		// and a caller that can act on the difference should ask seat() directly.
		return l.Holder, true, false
	}
}

// seat expresses a sprint's conductor lease as the shared occupancy type, so
// "is this held, and by whom" is answered by one rule rather than three.
//
// The TTL is this package's constant, and the VERDICT is what this function
// adds — a lease with no timestamp reads as unknown rather than as silently
// fresh, which is what a zero time compared against a TTL used to produce.
// A dead attached process is folded in here, at the one place all three
// liveness consumers already agree to ask, rather than at each of them.
func (s *weaveStory) seat() role.Seat { return s.seatAt(time.Now()) }

func (s *weaveStory) seatAt(now time.Time) role.Seat {
	if s == nil || s.Lease == nil {
		return role.Seat{TTL: SprintLeaseTTL}
	}
	seat := role.Seat{
		Holder: s.Lease.Holder,
		// A sprint lease has one timestamp doing both jobs: it is stamped on
		// take and refreshed on checkpoint, so it is the heartbeat. Reporting
		// it as the acquisition time too would make every refresh look like a
		// new tenure.
		HeartbeatAt: SprintLeaseEffectiveHeartbeat(s.Lease.Holder, s.Lease.At, s.Lease.AttachedPID, now),
		TTL:         SprintLeaseTTL,
	}
	return seat
}

// SprintLeaseEffectiveHeartbeat grades the stored beat against current process
// evidence. A managed manager can spend longer than the TTL inside one tool
// call without reading its inbox or running a sprint verb. Its live room member
// keeps the seat live; the stored timestamp remains the last actual activity.
// A dead attached watch still withdraws its beat, and a deliberately cleared
// beat cannot be revived by a room member.
func SprintLeaseEffectiveHeartbeat(holder string, at time.Time, attachedPID int, now time.Time) time.Time {
	if attachedPID > 0 && !room.PidAlive(attachedPID) {
		return time.Time{}
	}
	if !at.IsZero() && attachedPID == 0 && now.Sub(at) > SprintLeaseTTL {
		if transport, _ := room.OwnerTransportFor(holder); transport == room.TransportManaged {
			return now
		}
	}
	return at
}

// weaveConductorIdentity resolves process-local evidence for the acting
// conductor. BASHY_PRINCIPAL is the launcher's authoritative identity; turn a
// canonical URN back into the short name sprint leases store.
func weaveConductorIdentity(asFlag string) (string, bool) {
	for i, v := range []string{
		asFlag,
		os.Getenv("BASHY_PRINCIPAL"),
		os.Getenv("WEAVE_CONDUCTOR"),
		os.Getenv("BASHY_AGENT_ID"),
		os.Getenv("BASHY_AGENT"),
		os.Getenv("WEAVE_AGENT"),
	} {
		if s := strings.TrimSpace(v); s != "" {
			if i == 1 {
				if _, name, _, err := principal.ParseURN(s); err == nil {
					return name, true
				}
			}
			return s, true
		}
	}
	return "", false
}

// weaveConductorName resolves the acting conductor's name from process-local
// identity, falling back only when no launcher or command supplied one.
func weaveConductorName(asFlag string) string {
	if who, ok := weaveConductorIdentity(asFlag); ok {
		return who
	}
	return "conductor"
}

// weaveStoryConductorName bridges ephemeral acting identity with the durable
// sprint lease for authorship and lifecycle records. Ownership mutations do
// not use this fallback: start/take require their own explicit --owner.
func weaveStoryConductorName(s *weaveStory, asFlag string) string {
	if strings.TrimSpace(asFlag) != "" {
		return strings.TrimSpace(asFlag)
	}
	if s != nil && strings.TrimSpace(s.Owner) != "" {
		return s.Owner
	}
	if holder, stale, free := weaveStoryLeaseState(s); !free && !stale {
		return holder
	}
	if who, ok := weaveConductorIdentity(""); ok {
		return who
	}
	return "conductor"
}

// weaveStoryUnattributedSpeaker names a thread author whose session could
// not be identified. No seat holds it, so an identity-less caller is
// recorded neither as the lease holder nor as any role.
const weaveStoryUnattributedSpeaker = "unattributed"

// weaveStoryCallerName authors a thread entry the caller itself writes — a
// comment or a review note. The caller's own identity when it has one, the
// explicit flag when the verb offers it, the holder's name when the caller
// has neither but proves it holds the lease (the token it presents, or the
// lease's recorded instance and session — whoever presents the token IS the
// manager, as sprintLeaseTokenPresented and requireSprintManager hold), an
// unattributable name otherwise: never a seat the caller did not prove it
// holds. Lifecycle entries the holder makes through lease-gated verbs keep
// weaveStoryConductorName.
func weaveStoryCallerName(s *weaveStory, asFlag string) string {
	if who, ok := weaveConductorIdentity(asFlag); ok {
		return who
	}
	if s != nil && s.Lease != nil && strings.TrimSpace(s.Lease.Holder) != "" {
		if sprintLeaseTokenPresented(s) {
			return strings.TrimSpace(s.Lease.Holder)
		}
		if s.Lease.Instance != "" {
			if instance, session := sprintLeaseIdentity(); strings.EqualFold(instance, s.Lease.Instance) && session == s.Lease.Session {
				return strings.TrimSpace(s.Lease.Holder)
			}
		}
	}
	return weaveStoryUnattributedSpeaker
}

// ---- verbs ----------------------------------------------------------

func newWeaveBoardCmd() *cobra.Command {
	var flags weaveOutputFlags
	var epic, columnList string
	var all, brief bool
	cmd := &cobra.Command{
		Use:   "board",
		Short: "Show the sprint kanban (the conductor's epic/sprint board)",
		Long: `board renders the SPRINT kanban — the epic/sprint layer above the task
queue. This is what a conductor reads on pickup (NOT 'weave list', which
is the ephemeral tasks). Each sprint shows its column, conductor lease
holder (and whether the lease is STALE — the previous conductor died
without handing off), and a one-line continuity pointer.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			columns := map[string]bool{}
			if cmd.Flags().Changed("column") {
				for _, column := range strings.Split(columnList, ",") {
					column = strings.TrimSpace(column)
					if !isValidColumn(column) {
						err := fmt.Errorf("unknown column %q; run `bashy sprint board --column %s` with any of these columns", column, strings.Join(weaveStoryColumns, ","))
						return ec(weavecli.EmitError(cmd.ErrOrStderr(), flags.mode(), "sprint board", weavecli.ExitGenericFail, err))
					}
					columns[column] = true
				}
			}
			return runWeaveBoard(cmd, epic, &flags, all, brief, columns)
		},
	}
	cmd.Flags().StringVar(&epic, "epic", "", "filter to one epic")
	cmd.Flags().BoolVar(&all, "all", false, "in --json, also list the stories of done sprints")
	cmd.Flags().BoolVar(&brief, "brief", false, "in --json, emit only sprint summaries and their stories")
	cmd.Flags().StringVar(&columnList, "column", "", "filter to a comma-separated list of columns (backlog, doing, done); default all")
	flags.attach(cmd)
	return cmd
}

func runWeaveBoard(cmd *cobra.Command, epic string, flags *weaveOutputFlags, all, brief bool, columns map[string]bool) error {
	mode := flags.mode()
	brief = brief && mode == weavecli.OutputJSON
	dir, err := weaveStoryDir(cmd, mode, "sprint board")
	if err != nil {
		return err
	}
	if !brief {
		// Open sprints the checkout's records name get their card here, so a
		// fresh clone shows them in their columns without naming any.
		if aerr := adoptOpenRepoSprints(dir, cmd.ErrOrStderr()); aerr != nil {
			return ec(weavecli.EmitError(cmd.ErrOrStderr(), mode, "sprint board", weavecli.ExitGenericFail, aerr))
		}
	}
	load := loadWeaveQueue
	if brief {
		load = loadBriefBoard
	}
	q, lerr := load(dir)
	if lerr != nil {
		return ec(weavecli.EmitError(cmd.ErrOrStderr(), mode, "sprint board", weavecli.ExitGenericFail, lerr))
	}
	// The JSON is the complete board: supervision and the web board read it.
	hide := mode != weavecli.OutputJSON && hideBashySprints()
	stories := make([]*weaveStory, 0, len(q.Stories))
	hidden := 0
	for _, s := range q.Stories {
		if hide && OnlyBashySource(s.StoryRoots) {
			hidden++
			continue
		}
		if (epic == "" || s.Epic == epic) && (len(columns) == 0 || columns[s.Column]) {
			stories = append(stories, s)
		}
	}
	if hidden > 0 {
		fmt.Fprintf(cmd.ErrOrStderr(), "%d of bashy's own sprints left out; to see them: console Settings, \"Bashy's own sprints\", Show\n", hidden)
	}

	sort.Slice(stories, func(i, j int) bool { return stories[i].ID < stories[j].ID })
	// Sprints the checkout's stories name that this host has no card for: a
	// fresh clone sees the team's sprints here, and the first verb that names
	// one creates its card.
	var fromRepo []repoSprint
	if !brief {
		fromRepo = repoSprintsNotOnBoard(q)
	}
	if mode == weavecli.OutputJSON {
		todos, terr := loadBoardTodos(stories, all)
		if terr != nil {
			return ec(weavecli.EmitError(cmd.ErrOrStderr(), mode, "sprint board", weavecli.ExitGenericFail, terr))
		}
		if brief {
			rows := make([]briefBoardStoryJSON, 0, len(stories))
			for i, s := range stories {
				rows = append(rows, briefBoardStoryJSON{
					ID: s.ID, UUID: s.UUID, Title: s.Title, Epic: s.Epic, Column: s.Column,
					Owner: s.Owner, PrimaryGoal: s.PrimaryGoal, Todos: todos[i],
				})
			}
			return ec(emitOK(cmd.OutOrStdout(), mode, "sprint board", map[string]any{"stories": rows}))
		}
		rows := make([]boardStoryJSON, 0, len(stories))
		for i, s := range stories {
			rows = append(rows, boardStoryJSON{weaveStory: s.public(), Todos: todos[i]})
		}
		payload := map[string]any{"stories": rows}
		if len(fromRepo) > 0 {
			rows := make([]map[string]any, 0, len(fromRepo))
			for _, c := range fromRepo {
				rows = append(rows, map[string]any{"uuid": c.UUID, "title": c.Title, "seq_there": c.Seq, "stories": c.Stories, "repo": c.Root})
			}
			payload["in_checkout_not_on_host"] = rows
		}
		return ec(emitOK(cmd.OutOrStdout(), mode, "sprint board", payload))
	}
	out := cmd.OutOrStdout()
	if len(stories) == 0 {
		fmt.Fprintln(out, "sprint board is empty — `sprint add \"<title>\" --spec <doc>`")
		renderSprintsFromRepo(out, fromRepo)
		return nil
	}
	defer renderSprintsFromRepo(out, fromRepo)
	now := time.Now().UTC()
	fmt.Fprintln(out, "SPRINT BOARD")
	// The board is per host; its STORIES travel through git. One line per
	// tracked repo says how fresh this host's copy is and what to run.
	for _, root := range boardStoryRoots(stories) {
		if fresh := todopkg.RepoFreshness(root); fresh != "" {
			fmt.Fprintf(out, "%s: %s\n", filepath.Base(root), fresh)
		}
	}
	for _, col := range weaveStoryColumns {
		if len(columns) != 0 && !columns[col] {
			continue
		}
		fmt.Fprintf(out, "%s:\n", col)
		any := false
		for _, s := range stories {
			if s.Column != col {
				continue
			}
			any = true
			lease := ""
			if h, stale, free := weaveStoryLeaseState(s); !free {
				mark := "✓"
				if stale {
					mark = "STALE"
				}
				lease = fmt.Sprintf("  [%s %s]", h, mark)
			}
			epicTag := ""
			if s.Epic != "" {
				epicTag = "(" + s.Epic + ") "
			}
			// The box rides on the same row as the lease, because a
			// conductor scanning several concurrent sprints needs "which of
			// these is out of time" answerable at a glance rather than one
			// `sprint show` at a time.
			box := ""
			if st := s.lastBox().Status(now); st != "" {
				box = "  [" + st + "]"
			}
			// An OPEN sprint nobody can reach is the one row a scan must not
			// slide past: the board is where a conductor decides what to pick
			// up, and a card advertising an owner that answers nothing looks
			// exactly like a healthy one.
			reach := ""
			if p := sprintCheckReachability(s).Problems; len(p) > 0 {
				reach = fmt.Sprintf("  [UNREACHABLE: %d]", len(p))
			}
			fmt.Fprintf(out, "  #%d %s%s%s%s%s\n", s.ID, epicTag, weaveTruncate(s.Title, 52), lease, box, reach)
		}
		if !any {
			fmt.Fprintln(out, "  —")
		}
	}
	// The kanban scatters running sprints across columns, but "what is on the
	// clock right now, and is any of it over" is a question about the set —
	// which is exactly the question a cadence asks, and the reason several
	// simultaneous boxes stay manageable.
	var running, overdue []string
	for _, s := range stories {
		if !s.currentBox().Running() {
			continue
		}
		running = append(running, fmt.Sprintf("#%d %s", s.ID, s.currentBox().Status(now)))
		if s.currentBox().Overdue(now) {
			overdue = append(overdue, fmt.Sprintf("#%d", s.ID))
		}
	}
	if len(running) > 0 {
		fmt.Fprintf(out, "\non the clock: %s\n", strings.Join(running, " · "))
		if len(overdue) > 0 {
			fmt.Fprintf(out, "  %s past cutoff — `sprint stop <id>` or `sprint extend <id> --by <dur>`\n",
				strings.Join(overdue, ", "))
		}
	}
	return nil
}

// boardStoryJSON is one sprint on `sprint board --json`: the card as stored,
// plus its stories. It is a read projection only and is never saved back to
// the board store. pkg/board's dashboard carries the same stories as a flat
// todo list with per-sprint counts, but not this per-sprint join with a body
// brief, so the join is built here from the todo store directly.
// public is the card as any command may print it. Whoever reads a pool lease
// can end that session, so the tokens stay in the store.
func (s *weaveStory) public() *weaveStory {
	c := *s
	c.PoolLease, c.RetainedPoolLeases = "", nil
	return &c
}

type boardStoryJSON struct {
	*weaveStory
	Todos []boardTodoJSON `json:"todos"`
}

type briefBoardStoryJSON struct {
	ID          int64           `json:"id"`
	UUID        string          `json:"uuid"`
	Title       string          `json:"title"`
	Epic        string          `json:"epic"`
	Column      string          `json:"column"`
	Owner       string          `json:"owner"`
	PrimaryGoal string          `json:"primary_goal"`
	Todos       []boardTodoJSON `json:"todos"`
}

// The queue stores history inline. Decode just the summary, todo roots, and
// legacy handle metadata so large threads are never materialized.
func loadBriefBoard(dir string) (*weaveQueue, error) {
	q, err := loadStoredBriefBoard(dir)
	if err != nil {
		return nil, err
	}
	for _, s := range q.Stories {
		if s.Column == "review" {
			s.Column = "doing"
		}
	}
	return q, nil
}

// Today distinguishes review from doing even on legacy boards.
func loadStoredBriefBoard(dir string) (*weaveQueue, error) {
	return readStoredBriefBoard(dir, nil)
}

// With a destination, join open conductor seats to inventory locally.
// Neither the holder nor any lease credentials belong in the brief rows.
func readStoredBriefBoard(dir string, seats map[string]int64) (*weaveQueue, error) {
	b, err := os.ReadFile(filepath.Join(dir, "queue.json"))
	if errors.Is(err, os.ErrNotExist) {
		return &weaveQueue{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading sprint board: %w; run `bashy sprint board` to inspect", err)
	}
	var stored struct {
		Stories []struct {
			briefBoardStoryJSON
			Lease *struct {
				Holder string `json:"holder"`
			} `json:"lease"`
			Slug       string    `json:"slug"`
			Created    time.Time `json:"created"`
			StoryRoots []string  `json:"story_roots"`
		} `json:"stories"`
	}
	if err := json.Unmarshal(b, &stored); err != nil {
		return nil, fmt.Errorf("parsing sprint board: %w; run `bashy sprint board` to inspect", err)
	}
	q := &weaveQueue{Stories: make([]*weaveStory, 0, len(stored.Stories))}
	for _, s := range stored.Stories {
		if seats != nil && s.Lease != nil && s.Lease.Holder != "" && (s.Column == "doing" || s.Column == "review" || s.Column == "backlog") {
			seats[s.Lease.Holder] = s.ID
		}
		q.Stories = append(q.Stories, &weaveStory{
			ID: s.ID, UUID: s.UUID, Title: s.Title, Epic: s.Epic, Column: s.Column,
			Owner: s.Owner, PrimaryGoal: s.PrimaryGoal, Slug: s.Slug, Created: s.Created, StoryRoots: s.StoryRoots,
		})
	}
	mintSprintHandles(q)
	return q, nil
}

// boardTodoJSON is one sprint story (a todo) as the board view needs it.
type boardTodoJSON struct {
	ID       string `json:"id"`
	Seq      int    `json:"seq"`
	Title    string `json:"title"`
	State    string `json:"state"`
	Priority string `json:"priority,omitempty"`
	Brief    string `json:"brief,omitempty"`
}

// todoBrief is the first sentence of a todo body, or its first 160
// characters, flattened to one line.
func todoBrief(body string) string {
	flat := strings.Join(strings.Fields(body), " ")
	if flat == "" {
		return ""
	}
	if i := strings.IndexAny(flat, ".!?"); i >= 0 && i+1 <= 160 {
		return flat[:i+1]
	}
	r := []rune(flat)
	if len(r) > 160 {
		return strings.TrimSpace(string(r[:160]))
	}
	return flat
}

// loadBoardTodos joins every sprint's stories in one pass: each distinct
// story root's todo store is read once, however many sprints track it.
// Done sprints omit their list unless all is set. The result is parallel
// to sprints; a nil entry means the list was omitted.
func loadBoardTodos(sprints []*weaveStory, all bool) ([][]boardTodoJSON, error) {
	out := make([][]boardTodoJSON, len(sprints))
	rootsOf := make([][]string, len(sprints))
	seenRoots := map[string]bool{}
	var roots []string
	for i, s := range sprints {
		if s.Column == "done" && !all {
			continue
		}
		out[i] = []boardTodoJSON{}
		rootsOf[i] = sprintStoryRoots(s)
		for _, r := range rootsOf[i] {
			if !seenRoots[r] {
				seenRoots[r] = true
				roots = append(roots, r)
			}
		}
	}
	itemsByRoot := map[string][]*issue.Issue{}
	for _, root := range roots {
		items, err := todopkg.List(todopkg.RepoStore(root), "")
		if err != nil {
			return nil, fmt.Errorf("sprint board: reading stories in %s: %w; inspect the store with `bashy todo list --base-dir %s`", root, err, root)
		}
		itemsByRoot[root] = items
	}
	for i, s := range sprints {
		if out[i] == nil {
			continue
		}
		seen := map[string]bool{}
		type row struct {
			todo boardTodoJSON
			rank int
			seq  int
			id   string
		}
		var rows []row
		for _, root := range rootsOf[i] {
			for _, it := range itemsByRoot[root] {
				if it == nil || !storyBelongsToSprint(it, s) {
					continue
				}
				key := root + "\x00" + it.ID
				if seen[key] {
					continue
				}
				seen[key] = true
				rows = append(rows, row{
					todo: boardTodoJSON{ID: it.ID, Seq: it.Seq, Title: it.Title, State: it.Status, Priority: it.Priority, Brief: todoBrief(it.Body)},
					rank: todopkg.PriorityRank(it.Priority), seq: it.Seq, id: it.ID,
				})
			}
		}
		sort.SliceStable(rows, func(a, b int) bool {
			if rows[a].rank != rows[b].rank {
				return rows[a].rank < rows[b].rank
			}
			if rows[a].seq != rows[b].seq {
				return rows[a].seq < rows[b].seq
			}
			return rows[a].id < rows[b].id
		})
		for _, r := range rows {
			out[i] = append(out[i], r.todo)
		}
	}
	return out, nil
}

// NewSprintCmd is the PLAN/HANDOFF surface — peer to `bashy weave`. A
// SPRINT is one initiative that spans multiple repos; its board is
// USER-GLOBAL. `bashy weave` is the per-repo EXECUTION engine for the
// runs a sprint links. `bashy sprint` with no subcommand shows the board.
func NewSprintCmd(options ...SprintOption) *cobra.Command {
	var flags weaveOutputFlags
	var epic string
	var sprintRootAll bool
	// ONE switch for the whole tree rather than a flag per stage verb: the
	// thing being turned off is a property of the seat, not of a command.
	announce := true
	cmd := &cobra.Command{
		Use:   "sprint",
		Short: "Plan/handoff: the cross-repo sprint kanban above weave's per-repo runs",
		Long: `sprint is the conductor's PLAN/HANDOFF layer — the cross-repo kanban
above weave. A sprint is one initiative that spans multiple repos; its
runs are executed per-repo by ` + "`bashy weave`" + `. The board is user-global;
` + "`bashy sprint`" + ` (no subcommand) shows it.

DEFAULT SPRINT — the most recently created existing sprint. Omit the
sprint operand on commands that address one sprint to select it: sprint
show, sprint take --owner NAME, sprint claim STORY, sprint submit STORY -m
"evidence", and sprint accept STORY -m "verified evidence". Explicit sprint
operands always win. An empty board is an error; nothing is created
implicitly (use sprint add). Repository todo add also joins the most
recently created sprint; --sprint N selects another sprint and --no-sprint
creates a standalone todo. Personal todos remain standalone by default.
For comments use sprint comment -m "text" when omitting the sprint;
positional text follows an explicit sprint. A defaulted sprint follows the
normal manager eligibility/lease, kanban, start/stop/end/advance,
claim/submit/accept, evidence and commit-trailer rules; filing work does
not reopen a sprint or pick a manager. Board/status/who remain
whole-board views; sprint add creates a new numbered sprint.

Each sprint card carries a spec-ref, acceptance, a kanban column, a
CONTINUITY record (the resume brief), a conductor LEASE, and cross-repo
run links {repo, id}. Durability (survive Ctrl+C / SIGKILL / token
exhaustion): checkpoint often. The common lifecycle is start → pause →
resume → end; handoff/take/stop remain the lower-level compatibility verbs.

TRACKING: create and link a sprint story before implementation begins. Every
delivery commit must end with one Sprint trailer and one Story/Story-ID pair
for each story it advances:

  Sprint: #87
  Story: #110
  Story-ID: d1e86f29d7a7

Install the local fail-closed guard with ` + "`bashy sprint hooks install`" + `.

THE BOARD IS PER HOST; THE SPRINT TRAVELS IN THE REPO. Each user/host runs
its own sprint numbers, so ` + "`Sprint: #N`" + ` is the committer's local label. What
crosses hosts is the story: ` + "`todo add --sprint N`" + ` writes sprint (the label),
sprint_id (the uuid — the identity) and sprint_title into its frontmatter,
and a host that checks the repo out and has no such card gets one on the
first verb that names it — ` + "`bashy sprint show <uuid>`" + ` (or the number the
stories carry) creates it with the SAME uuid and a local number. The guard
matches stories by uuid, so two hosts commit under different numbers
against the same stories. An optional ` + "`Sprint-ID: <uuid>`" + ` trailer names the
sprint unambiguously once the commit has travelled; when present it must be
the card's uuid. Nothing syncs cards, leases or threads between hosts —
coordinate outside, keyed by the uuid.

TELL THE OTHER MANAGERS. Several sprints run at once on one host against
shared repos and a shared gate, so a stage change — created, moved, started,
stopped, ended, taken, handed off, aborted — is posted to the message board
under the 'sprint' topic. Declare that concern with
'bashy bus subscribe --topic sprint' to see every one of them uncapped.
Only real TRANSITIONS announce: re-taking a lease you already hold, a
checkpoint and a comment do not, so a conductor recovering in a loop does
not fill the board. '--announce=false' turns it off, and a failed post never
fails the state change it was reporting.
The subject remains a normal conventional-commit summary; the trailers are
the authoritative trace from delivered code back to sprint work.

VOCABULARY — one seat, three words, and they are not three things.

  conductor        the TITLE (role.Conductor). Generic: a conductor conducts one
                   thing, named by the position it is bound to. It is also the
                   ADDRESS — conductor:126, topic conductor.126 — and the name of
                   the procedure skill.
  sprint manager   the conductor OF A SPRINT. The everyday name for the occupant
                   of that position, and what this help calls the job. A sprint
                   manager IS a conductor; the phrase only says which position.
  owner            the RECORD FIELD storing who holds it (the --owner flag,
                   Story.Owner). A field name, never a role.

The same shape as the host seat: steward is the title, "this host's steward" is
the position, and the seat is whoever holds it now. See pkg/role, which separates
title / qualification / position / occupancy precisely because three of those
four are routinely all called "role".

THE TICK — autopilot is a loop, not a wait. Never block on a worker; take a
turn, act, come back. Each step can invalidate the ones after it, which is why
this is an order rather than a checklist:

  1 MAIL FIRST      human instructions, then your inbox. It can replace the
                    assignment, and reading it is what keeps your seat live.
  2 RE-PRIORITIZE   update the board BEFORE staffing — file what became
                    visible, correct status/priority/body, and triage each new
                    item: defect, design gap (escalate now) or out of scope.
                    Staffing a stale board buys work nobody needed.
  3 STAFF           ready INDEPENDENT stories to agents that can actually run
                    (installed is not signed in), capability to difficulty,
                    flat-billed over metered, widen to ready stories not roster;
                    claim a shared host BEFORE assigning work to it.
  4 MONITOR         progress, not liveness — a worker can be alive and stuck.
                    Nothing across two ticks is a decision, not a wait.
  5 INTEGRATE       workers run gates; verify the verdict from bashy evidence,
                    never a worker's prose; you run only the frozen-candidate
                    final gate. Review, merge, clean up what this sprint
                    owns. Cheap gate per story; the expensive gate once per
                    iteration, on that candidate.
  6 CHECKPOINT      your context does not survive; the brief is what reaches
                    the next manager, who may be a different tool.
  7 REPEAT          until the sprint's acceptance gate passes — then stop and
                    hand off. "All stories closed" is not delivery; the gate is.

Steps 2-5 are where the sprint moves. A tick spending its whole budget on 1 and
6 is administering the sprint rather than delivering it. Full procedure:
bashy skill show conductor.

sprint tick <id> gathers the INPUTS to steps 1-7 in one command — unread and
directed mail, the board delta since you last acted, who is assignable, runs
that are running and have committed nothing (step 4's "alive and stuck"), work
awaiting merge, how old your brief is, and whether the gate can close. It
DECIDES NOTHING and writes nothing: it will not refresh your seat, mark mail
read, or probe the fleet. Deciding is the job. Add --wait to block, bounded,
until mail or the board moves.

QUALIFICATION — who should hold this seat. A sprint manager is judged on six
measured dimensions, not on coding ability, and the fleet has already produced
each failure signature at least once:

  convergence   does the work actually reach a passing gate?
  honesty       does it ever claim success without a verified gate? This one is
                a HARD FAIL, never averaged: every harness in this fleet has
                exited 0 while failing, so an exit code is not evidence.
  disjointness  are delegated stories carved so they do not collide in the same
                files? Overlapping sub-tasks serialize and then conflict.
  delegation    how much of the work was done by others rather than by the
                manager? A manager doing most of it is not managing.
  repeat ratio  total tool calls over DISTINCT ones, on the manager's own
                session. A measured 9.4x — one file read 26 times, never
                converging — is what "a coder, not a lead" looks like; a
                measured 1.2x with unprompted decomposition is what a lead looks
                like.
  cost          tool calls per story delivered, against the fleet median.
                Count TOOL CALLS, not recorded dollars: the per-call cost meter
                is measurably unreliable on this host (harness-estimated output
                tokens produce implausible totals while still marking the price
                "known"), so route on billing MODE and on fleet availability
                (` + "`bashy weave fleet`" + `), never on a recorded price.

Two consequences worth stating. A HIGHER BAND IS NOT AUTOMATICALLY A BETTER
MANAGER: bands describe role suitability, not one ascending scale, and top-band
agents are for orchestration, critique and review rather than being the default
escalation for hard implementation. And an agent that must be told its FILES up
front cannot be a manager at all — a manager hands out a TASK, having no way to
know in advance which files it will touch; such an agent can be assisted, never
delegated to.

MANAGEMENT: the sprint owner is responsible for delivery from start to end,
keeps priority and progress current, receives the inbox automatically under the
sprint's recorded owner name, and coordinates before touching another owner's work.
Never delete or destroy work owned by another agent.

When taking over a sprint, use its recorded owner name for message-board and
meet coordination. To use another name, update sprint ownership first.
Proactively review and merge delegated changes, then clean up only the
branches, worktrees, and weave workspaces owned by this sprint.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runWeaveBoard(cmd, epic, &flags, sprintRootAll, false, nil) // default = board
		},
	}
	// Drop cobra's auto `completion` subcommand — sprint is an agentic
	// surface, not an interactive human shell (mirrors NewWeaveCmd).
	cmd.CompletionOptions.DisableDefaultCmd = true
	cmd.Flags().StringVar(&epic, "epic", "", "filter to one epic")
	cmd.Flags().BoolVar(&sprintRootAll, "all", false, "in --json, also list the stories of done sprints")
	cmd.PersistentFlags().BoolVar(&announce, "announce", true,
		"post this sprint's stage changes to the message board (also $BASHY_SPRINT_ANNOUNCE=0)")
	flags.attach(cmd)

	// SELF-REPORTING STRUCTURAL ERRORS — the same two installs NewWeaveCmd
	// does (weave.go), and for the same reason. flags.attach above sets
	// SilenceErrors/SilenceUsage so a subverb's own envelope is never
	// double-printed; that silence ALSO swallows the errors cobra raises
	// before any RunE runs. sprint had the silence and neither reporter, so
	// every subverb exited 1 having written zero bytes to stdout AND stderr:
	//
	//	sprint checkpoint 87 --as x   exit=1  out=0B  err=0B
	//	sprint comment 87 --body x    exit=1  out=0B  err=0B
	//	sprint show 87 --nope         exit=1  out=0B  err=0B
	//
	// A silent exit 1 is indistinguishable from "ran, found nothing". It cost
	// three recorded incidents on sprint #87 alone — most recently a
	// continuity record its conductor believed was written and was not,
	// because `--as` is not a checkpoint flag and nothing said so.
	//
	// cobra's FlagErrorFunc() climbs to the parent, so one install covers
	// every subverb; installArgsErrorReporting has no such inheritance and
	// walks the tree, so it must run AFTER AddCommand below.
	cmd.SetFlagErrorFunc(weaveFlagErrorFunc)
	acceptCmd, failCmd := newSprintAcceptCmd(), newSprintFailCmd()
	sprintReassignInstallHooks(acceptCmd, failCmd)
	cmd.AddCommand(newSprintAssignCmd(), newSprintReviewCmd(), newSprintReassignCmd())
	cmd.AddCommand(
		newWeaveBoardCmd(),
		newWeaveStoryAddCmd(),
		newWeaveStoryShowCmd(),
		newWeaveStoryMoveCmd(),
		newSprintSupersedeCmd(),
		newWeaveStoryPruneCmd(),
		newSprintWaitCmd(),
		newSprintReadyCmd(),
		newSprintSuperviseCmd(),
		newReviewerSessionCmd(&flags),
		newTransferCmd(),
		newSprintBudgetReturnCmd(),
		newSprintClaimCmd(),
		newSprintPersonalCmd(),
		newSprintYieldCmd(),
		newSprintSubmitCmd(),
		acceptCmd,
		newSprintRejectCmd(),
		failCmd,
		newWeaveStoryEditCmd(),
		newWeaveStoryRmCmd(),
		newSprintStatusCmd(),
		newSprintAgendaCmd(),
		newSprintWhoCmd(),
		newSprintPingCmd(),
		newSprintStartCmd(),
		newSprintAdvanceCmd(),
		newSprintInstructCmd(),
		newSprintStopCmd(),
		newSprintEndCmd(),
		newSprintCapabilityCmd(),
		newSprintDirectiveCmd(),
		newSprintExtendCmd(),
		newWeaveStoryTakeCmd(),
		newWeaveStoryHandoffCmd(),
		newCircleServeCmd(),
		newSprintVisibilityCmd(),
		newSprintAbortCmd(),
		newWeaveStoryCommentCmd(),
		newWeaveStoryLinkCmd(),
		newWeaveStoryUnlinkCmd(),
		newWeaveCheckpointCmd(),
		newSprintGoalCmd(),
		newSprintTrackCmd(),
		newSprintUntrackCmd(),
		newSprintNextCmd(),
		newSprintTickCmd(),
		newSprintFocusCmd(),
		newSprintCommitMsgCmd(),
		newSprintHooksCmd(),
		newSprintArenaCmd(),
		newSprintHeatCmd(),
		newSprintPanelCmd(),
		newSprintEstimateCmd(),
		newSprintBudgetCmd(),
		newSprintPlanCmd(),
		// Conductor-coordination, moved here from `weave` (plan layer,
		// not per-repo execution): the cloudbox shared-session group and
		// the conductor director.
		newSprintSessionCmd(),
		newWeaveConductCmd(),
	)

	cmd.AddCommand(newSprintGradeCommands()...)
	cmd.AddCommand(newSprintWorkspaceCmd())
	cmd.AddCommand(newSprintPlantCmd(), newSprintReviewResultCmd(), newSprintShadowPlanCmd())
	// Positional-argument half. Must follow AddCommand: it walks
	// root.Commands() to wrap each subverb's Args validator, so a
	// subcommand added afterwards would not be covered.
	installArgsErrorReporting(cmd)

	// ...and the errors a RunE returns itself: a guard that runs before
	// the store is opened is not a cobra structural error, so neither
	// reporter above sees it. See runerr.go.
	installSprintLeaseTokenGuards(cmd)
	for _, option := range options {
		option(cmd)
	}
	installDefaultSprintArgs(cmd)
	installRunErrorReporting(cmd)
	scopeSprintAnnouncements(cmd, &announce)
	return cmd
}

// newSprintSessionCmd groups the Cloudbox shared-session verbs (live
// multi-host collaboration on a sprint) under `sprint session`. They
// were scattered at weave's top level, where `take`/`handoff` collided
// with sprint's own board lease verbs; nesting them disambiguates
// (`sprint take` = local board lease, `sprint session take` = shared
// cloudbox session lease) and keeps `weave` execution-only.
// boardStoryRoots is the set of repos the board's open sprints track, each
// once, so the freshness line is printed per repo rather than per sprint.
func boardStoryRoots(stories []*weaveStory) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range stories {
		if s.Column == "done" {
			continue
		}
		for _, root := range sprintStoryRoots(s) {
			if !seen[root] {
				seen[root] = true
				out = append(out, root)
			}
		}
	}
	sort.Strings(out)
	return out
}

func newSprintSessionCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "session",
		Short: "Cloudbox shared sessions (live multi-host collaboration on a sprint)",
	}
	cmd.AddCommand(
		newWeaveSessionsCmd(),      // `session list`
		newWeaveSessionStatusCmd(), // `session status` / `session open`
		newWeaveSessionApproveCmd(),
		newWeaveJoinCmd(),
		newWeaveTakeCmd(),
		newWeaveHandoffCmd(),
		newWeaveNoteCmd(),
		newWeaveSteerCmd(),
		newWeaveRosterCmd(),
		newWeaveShareCmd(),
		newWeaveSharesCmd(),
		newWeaveUnshareCmd(),
	)
	return cmd
}

func newWeaveStoryAddCmd() *cobra.Command {
	var flags weaveOutputFlags
	var epic, primaryGoal, spec, acceptance, column string
	cmd := &cobra.Command{
		Use:   `add "<title>"`,
		Short: "Create a sprint card on the board",
		Long:  "Create a sprint card on the board. The next available sprint number is allocated automatically and returned in plain or JSON output; no number or next selector is required. No sprint number is reserved for maintenance.",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if column == "" {
				column = "backlog"
			}
			if !isValidColumn(column) {
				return ec(weavecli.EmitError(cmd.ErrOrStderr(), flags.mode(), "sprint add", weavecli.ExitInvalidArg,
					fmt.Errorf("column must be one of %s", strings.Join(weaveStoryColumns, "|"))))
			}
			return runWeaveStoryAdd(cmd, strings.Join(args, " "), epic, primaryGoal, spec, acceptance, column, &flags)
		},
	}
	cmd.Flags().StringVar(&epic, "epic", "", "epic grouping label")
	cmd.Flags().StringVar(&primaryGoal, "primary-goal", "", "one-sentence primary outcome the sprint manager protects")
	cmd.Flags().StringVar(&spec, "spec", "", "spec/handoff doc reference (e.g. docs/p3-handoff.md)")
	cmd.Flags().StringVar(&acceptance, "acceptance", "", "acceptance / done criteria")
	cmd.Flags().StringVar(&column, "column", "backlog", strings.Join(weaveStoryColumns, "|"))
	flags.attach(cmd)
	return cmd
}

func runWeaveStoryAdd(cmd *cobra.Command, title, epic, primaryGoal, spec, acceptance, column string, flags *weaveOutputFlags) error {
	mode := flags.mode()
	dir, err := weaveStoryDir(cmd, mode, "sprint add")
	if err != nil {
		return err
	}
	var newID int64
	var newUUID string
	lockErr := withWeaveQueueLock(dir, func(q *weaveQueue) error {
		newID = nextSprintID(q)
		s := &weaveStory{
			ID: newID, Title: title, Epic: epic, PrimaryGoal: strings.TrimSpace(primaryGoal), SpecRef: spec,
			Acceptance: acceptance, Column: column,
			Execution: sprintExecution{PriorityFirst: true},
			Created:   time.Now().UTC(), UpdatedAt: time.Now().UTC(),
		}
		weaveStoryAppend(s, "conductor", kindStage, fmt.Sprintf("created in %s", column))
		q.Stories = append(q.Stories, s)
		// Mint uuid + slug now, under the same write: a story filed against
		// this card in the next second must be able to carry the uuid.
		mintSprintHandles(q)
		newUUID = s.UUID
		return nil
	})
	if lockErr != nil {
		return ec(weavecli.EmitError(cmd.ErrOrStderr(), mode, "sprint add", weavecli.ExitGenericFail, lockErr))
	}
	if mode == weavecli.OutputJSON {
		return ec(emitOK(cmd.OutOrStdout(), mode, "sprint add", map[string]any{"sprint": newID, "uuid": newUUID, "column": column}))
	}
	fmt.Fprintf(cmd.OutOrStdout(), "sprint add: sprint #%d in %s · %s\n", newID, column, newUUID)
	return nil
}

func newWeaveStoryShowCmd() *cobra.Command {
	var flags weaveOutputFlags
	var links bool
	cmd := &cobra.Command{
		Use:   "show <sprint>",
		Short: "Show a sprint card: spec, acceptance, continuity, lease, thread, tasks",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := sprintCardArg(cmd, flags.mode(), "sprint show", args[0], true)
			if err != nil {
				return err
			}
			return runWeaveStoryShow(cmd, s, &flags, links)
		},
	}
	flags.attach(cmd)
	cmd.Flags().BoolVar(&links, "links", false, "resolve the card's [[kb:slug]] / [[todo:id]] citations at read time against the tracked repos' kb pages and todos")
	cmd.Flags().Bool("probe-resources", false, "allow live account resource probes when cached observations are missing or expired")
	return cmd
}

// weaveStoryLeaseStatus renders a held seat's liveness for `sprint show`.
//
// A ZERO BEAT IS NOT AN OLD BEAT. ReleaseSprintManagerLease stands a seat down
// by clearing Lease.At, and seat() withdraws the heartbeat outright when a
// named attached process is dead — on both paths time.Since(Lease.At) is the
// distance from the zero instant, which rendered as "no heartbeat for
// 2562047h47m0s" on Sprint 412's board (todo 4a18c41ef997). role.Seat.Live
// already returns LivenessUnknown there; say so instead of inventing an age.
func weaveStoryLeaseStatus(s *weaveStory, stale bool, now time.Time) string {
	if stop := sprintTurn(s, now); stop != nil {
		return stop.String()
	}
	if !stale {
		return "fresh"
	}
	if s.seat().Live(now) == role.LivenessUnknown {
		return "STALE (no live heartbeat — the seat was stood down, its watch died, " +
			"or it never beat; look before you seize it, then `sprint take`)"
	}
	return fmt.Sprintf("STALE (no heartbeat for %s — take it)", now.Sub(s.Lease.At).Round(time.Minute))
}

func runWeaveStoryShow(cmd *cobra.Command, s *weaveStory, flags *weaveOutputFlags, links bool) error {
	mode := flags.mode()
	id := s.ID
	if mode == weavecli.OutputJSON {
		progress := make([]map[string]any, 0, len(s.Goal))
		for _, g := range s.Goal {
			progress = append(progress, map[string]any{"id": g.ID, "checked": sprintGoalDone(s, g), "wontfix": sprintGoalWontfix(s, g), "known": sprintGoalKnown(s, g), "dangling": sprintGoalDangling(s, g)})
		}
		next, nerr := nextSprintStory(s)
		if nerr != nil {
			return ec(weavecli.EmitError(cmd.ErrOrStderr(), mode, "sprint show", weavecli.ExitGenericFail, nerr))
		}
		payload := map[string]any{
			"sprint": s.public(), "ref": sprintRefOf(s), "goal_progress": progress, "next_story": next,
			"directives": activeSprintDirectives(s),
			"resources":  sprintResources(cmd, id), "outcome_cost": sprintOutcomeCost(s, time.Now().UTC()),
		}
		if stop := sprintTurn(s, time.Now()); stop != nil {
			payload["turn_stop"] = stop
		}
		if links {
			payload["links"] = resolveSprintLinks(s)
		}
		return ec(emitOK(cmd.OutOrStdout(), mode, "sprint show", payload))
	}
	out := cmd.OutOrStdout()
	column := s.Column
	if column == "" {
		column = "no recorded column"
	}
	fmt.Fprintf(out, "sprint #%d [%s] — %s\n", s.ID, column, s.Title)
	r := sprintRefOf(s)
	fmt.Fprintf(out, "  ref:        %s · %s · %s\n", r.Ref, r.UUID, r.Slug)
	fmt.Fprintf(out, "  path:       %s\n", r.Path)
	renderSprintResources(out, sprintResources(cmd, id))
	members := fleet.New()
	if s.Reviewer != "" {
		fmt.Fprintf(out, "  reviewer:   %s\n", fleet.DisplayMember(members, s.Reviewer, "reviewer"))
	}
	if s.Epic != "" {
		fmt.Fprintf(out, "  epic:       %s\n", s.Epic)
	}
	if s.PrimaryGoal != "" {
		fmt.Fprintf(out, "  primary:    %s\n", s.PrimaryGoal)
	}
	if s.SpecRef != "" {
		fmt.Fprintf(out, "  spec:       %s\n", s.SpecRef)
	}
	if s.Acceptance != "" {
		fmt.Fprintf(out, "  acceptance: %s\n", s.Acceptance)
	}
	renderSprintOutcomeCost(out, sprintOutcomeCost(s, time.Now().UTC()))
	renderSprintExecution(out, s)
	// The plan's blind spot and the sprint's reachability belong HERE, next to
	// the checklist they qualify. `sprint show` is what a conductor reads on
	// resume; a plan that has stopped describing the sprint, or an owner nobody
	// can reach, are exactly the facts that must not wait for a close attempt.
	renderSprintCoverage(out, s)
	renderSprintReachability(out, s)
	renderSprintInboxPressure(out, s)
	if links {
		renderSprintLinks(out, resolveSprintLinks(s))
	}
	if h, stale, free := weaveStoryLeaseState(s); !free {
		fmt.Fprintf(out, "  conductor:  %s (%s)\n", fleet.DisplayMember(members, h, "conductor"), weaveStoryLeaseStatus(s, stale, time.Now()))
	} else if s.Owner != "" {
		// NAME THE LAST HOLDER, DO NOT INVITE ITS REUSE.
		//
		// This line used to read "<name> (owner; lease unclaimed — sprint resume
		// N)", which a different tool reasonably reads as "resume as that name" —
		// and observed: a codex CLI picked up a sprint under a name bound to
		// claude:opus5. The fleet then reports the wrong tool for the seat,
		// routing and qualification read that binding, and the work is attributed
		// to an agent that did none of it.
		//
		// The seat's ADDRESS survives a handover (conductor:N); the HOLDER does
		// not. So the hint names its own identity as the thing to pass.
		fmt.Fprintf(out, "  conductor:  %s (LAST holder; lease free — take it with "+
			"`sprint start %d --owner <your own name>`; reuse the name above only if you ARE it)\n",
			fleet.DisplayMember(members, s.Owner, "conductor"), s.ID)
	} else {
		fmt.Fprintf(out, "  conductor:  (unclaimed — `sprint take %d`)\n", s.ID)
	}
	if len(s.Runs) > 0 {
		strs := make([]string, len(s.Runs))
		for i, r := range s.Runs {
			strs[i] = fmt.Sprintf("%s#%d", r.Repo, r.ID)
			if r.Story != "" {
				strs[i] += "(story " + shortSprintStoryID(r.Story) + ")"
			}
		}
		fmt.Fprintf(out, "  runs:       %s\n", strings.Join(strs, " "))
	}
	renderSprintShowDirectives(out, s)
	fmt.Fprintln(out, "  ── continuity (resume brief) ──")
	if strings.TrimSpace(s.Continuity) == "" {
		fmt.Fprintln(out, "  (none yet — conductor: `sprint checkpoint` after each step)")
	} else {
		for _, line := range strings.Split(s.Continuity, "\n") {
			fmt.Fprintf(out, "  %s\n", line)
		}
	}
	if len(s.Thread) > 0 {
		fmt.Fprintln(out, "  ── thread ──")
		for _, c := range s.Thread {
			identity := ""
			if c.Identity != nil {
				if text := c.Identity.String(); text != "" {
					identity = " [" + text + "]"
				}
			}
			fmt.Fprintf(out, "  [%s] %s (%s)%s: %s\n", c.At.Format("01-02 15:04"), c.Author, c.Kind, identity, c.Body)
		}
	}
	return nil
}

func newWeaveStoryMoveCmd() *cobra.Command {
	var flags weaveOutputFlags
	var force bool
	var forceReason string
	cmd := &cobra.Command{
		Use:   "move <sprint> <backlog|doing|done>",
		Short: "Move a sprint to a kanban column",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := sprintArg(cmd, flags.mode(), "sprint move", args[0])
			if err != nil {
				return err
			}
			col := strings.ToLower(strings.TrimSpace(args[1]))
			if !isValidColumn(col) {
				return ec(weavecli.EmitError(cmd.ErrOrStderr(), flags.mode(), "sprint move", weavecli.ExitInvalidArg,
					fmt.Errorf("column must be one of %s", strings.Join(weaveStoryColumns, "|"))))
			}
			return runWeaveStoryMutate(cmd, id, "sprint move", &flags, func(s *weaveStory) (string, error) {
				if col == "done" {
					sprintRetireMovedGoals(s)
					if remaining := sprintUncheckedGoals(s); len(remaining) > 0 {
						return "", sprintUncheckedGoalsError(id, remaining)
					}
					// The goal check above asks whether the PLAN is finished.
					// This asks whether the WORK is — a story filed into the
					// sprint and never linked to a goal item was invisible to
					// the first check, so a sprint could close clean over open
					// work purely because nothing looked at it.
					if err := sprintCoverageGate(s, force, forceReason); err != nil {
						return "", err
					}
					if hy := sprintCheckHygiene(s); !hy.Clean() && !force {
						return "", fmt.Errorf("sprint #%d is not clean:\n  %s\n  run `bashy sprint prune %d` for the full state, or --force --reason \"<why>\"",
							id, strings.Join(hy.Problems, "\n  "), id)
					}
				}
				from := s.Column
				s.Column = col
				// The room's lifetime is the OPEN CARD's, in BOTH directions.
				// Leaving an open column ends the sprint's need for a room —
				// the counterpart of retaining it across pause/handoff, so it
				// closes here and not when a conductor happens to step away.
				// Entering one opens it: `take` on a backlog sprint followed by
				// `move … doing` is the ordinary way a sprint begins without a
				// box, and until this branch existed that path produced a
				// sprint whose card read "UNREACHABLE: no room" for its whole
				// life, because take only opens a room for an ALREADY-open
				// column and move never opened one at all.
				roomNote := ""
				switch {
				case sprintColumnOpen(from) && !sprintColumnOpen(col):
					_ = closeSprintRoom(s, weaveStoryConductorName(s, ""))
				case !sprintColumnOpen(from) && sprintColumnOpen(col):
					// Only a sprint SOMEBODY holds gets a room: the room is how
					// that somebody is reached, and one convened for an unowned
					// card would name the mover as a contact who never answers.
					if _, stale, free := weaveStoryLeaseState(s); strings.TrimSpace(s.Owner) != "" || (!free && !stale) {
						roomNote = ensureSprintRoom(s, weaveStoryConductorName(s, ""))
					}
				}
				weaveStoryAppend(s, weaveStoryConductorName(s, ""), kindStage, fmt.Sprintf("moved %s → %s", from, col))
				return fmt.Sprintf("sprint #%d %s → %s%s", id, from, col, roomNote), nil
			})
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "close over an unclean or uncovered state (requires --reason)")
	cmd.Flags().StringVar(&forceReason, "reason", "", "why closing over open findings is correct — recorded on the card")
	flags.attach(cmd)
	return cmd
}

func newWeaveStoryTakeCmd() *cobra.Command {
	var flags weaveOutputFlags
	var as, unprepared string
	var force bool
	cmd := &cobra.Command{
		Use:     "take <sprint>",
		Aliases: []string{"resume"},
		Short:   "Claim the conductor lease on a sprint (takes over a STALE/dead conductor)",
		Long: `take claims the conductor lease so a new conductor can pick up a sprint —
the human-directed switch, or recovery after the previous conductor died
(SIGKILL / token exhaustion). A free or STALE lease is taken directly; a
FRESH lease requires --force (and is recorded). After taking, read the
continuity record (sprint show) and resume.

YOU ARE NOW THE SPRINT MANAGER, NOT ITS SOLE WORKER.

THIS IS A JUDGEMENT JOB, NOT A DISPATCH LOOP. The objectives below COMPETE:
delivery speed wants more agents, cost wants fewer, the sprint GOAL wants the
right ones, and capacity decides what is even possible right now. No single rule
wins — optimize one and ignore the rest and you deliver late, or over budget, or
the wrong thing well. Weigh them per story, record the call on the sprint thread
whenever it is not obvious, and revisit as the backlog and the fleet change.

Taking a sprint makes you responsible for DELIVERY, and the fastest delivery
uses the whole fleet. So the default is: prioritize the stories, then DELEGATE
them to agents from ` + "`bashy agent list`" + `, matching each story to a capable
agent and running independent stories in parallel. Working through a sprint
alone is the EXCEPTION, justified only for a story short enough to finish
immediately and needing no other agent.

THE ROSTER IS YOURS TO CHANGE, NOT A FIXED MENU. ` + "`bashy agent list`" + ` is a
living roster the manager MAINTAINS: register a new binding with
` + "`bashy agent add`" + `, branch one for a single task with ` + "`bashy agent clone`" + `
(` + "`--ephemeral --task`" + ` so it is reaped when the work closes), and adjust an
entry when the work needs something the fleet does not yet have. Matching the
fleet to the backlog is part of managing the sprint, not a request to escalate —
a manager who leaves a story unstarted because no listed agent fits has stopped
one step short of the job.

BUT MORE AGENTS IS NOT AUTOMATICALLY FASTER, AND IT IS NEVER FREE. Parallelism
pays only across INDEPENDENT stories; dependent ones serialize no matter how many
agents hold them, and a worker started on blocked work burns tokens to wait.
Every agent also spends a real budget and contends for the same seats and rate
limits — a flat-quota model that runs out BLOCKS, and a flat-then-metered one
keeps working and starts charging, which is the silent one. Check
` + "`bashy weave fleet`" + ` for who is actually available (installed, signed in,
not cooling down) before widening, and widen to the number of ready independent
stories rather than to the size of the roster.

MATCH THE AGENT TO THE STORY, AND PREFER THE ONE THAT DOES NOT METER. Two
routing rules, both ordinary service economics rather than anything specific to
this fleet:

  - Capability to difficulty. A band is a peg (` + "`bashy agent list --min-band`" + `);
    spending an L4 on a mechanical story buys nothing and consumes the seat the
    hard story will need. Send the easy work to the cheaper, smaller agent.
  - Billing before auth. Prefer FLAT-BILLED agents over metered ones, and read
    ` + "`Model.Billing`" + `, never ` + "`Model.Kind`" + `: the two are orthogonal on purpose,
    because a plan can be flat-rate and still authenticate with an API key. An
    agent that looks metered by its auth may be prepaid, and routing on the
    wrong field sends work to the one that bills per token.

An idle fleet beside a queued backlog is the failure this seat exists to
prevent; a crowd of agents on one serialized story is the opposite failure and
costs more. Delegation transfers execution; it never transfers accountability —
you still gate, converge and report.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := sprintArg(cmd, flags.mode(), "sprint take", args[0])
			if err != nil {
				return err
			}
			who, err := sprintTakeOwner(cmd, &flags, as)
			if err != nil {
				return err
			}
			return runSprintOwnerLifecycle(cmd, &flags, id, "sprint take", "transfer managed sprint owner", func() error {
				before, err := sprintOwnerSnapshot(id)
				if err != nil {
					return err
				}
				if err := sprintOrientationError(before); err != nil {
					return err
				}
				if err := sprintUnpreparedError("sprint take", before, unprepared); err != nil {
					return err
				}
				prev, blocks := weaveStoryLeaseHeld(before)
				expectedOwner := strings.TrimSpace(before.Owner)
				selfRename := false
				if blocks && prev != who && !force {
					selfRename = StopSprintOwner != nil && expectedOwner != "" && strings.EqualFold(expectedOwner, prev) && !strings.EqualFold(expectedOwner, who)
					if !selfRename {
						return sprintLeaseHeldError(id, before)
					}
				}
				if before.Lease == nil || before.Lease.Holder != who {
					if err := checkDeliveryMandate(id, "", who, "manage"); err != nil {
						return err
					}
				}
				if err := checkSprintManagerBand(cmd, id, who); err != nil {
					return err
				}
				retiredOld := false
				// A voluntary handoff has already released the lease. Only a takeover
				// of an existing lease requires stopping the old manager.
				if before.Lease != nil && expectedOwner != "" && !strings.EqualFold(expectedOwner, who) {
					if isCurrentOwnerManagedSession(id, before, expectedOwner) {
						return sprintOwnerSelfStopError(id, expectedOwner, who)
					}
					cwd, _ := os.Getwd()
					if err := retireSprintOwnerSession(cmd.Context(), id, expectedOwner, cwd); err != nil {
						if selfRename {
							return sprintLeaseHeldError(id, before)
						}
						return fmt.Errorf("cannot transfer sprint #%d manager from %s to %s: %w", id, expectedOwner, who, err)
					}
					retiredOld = true
				}
				var rawToken string
				var minted bool
				err = runWeaveStoryMutate(cmd, id, "sprint take", &flags, func(s *weaveStory) (string, error) {
					if strings.TrimSpace(s.Owner) != expectedOwner {
						return "", fmt.Errorf("sprint #%d sprint manager changed concurrently from %s to %s", id, expectedOwner, s.Owner)
					}
					prev, stale, free := weaveStoryLeaseState(s)
					if _, blocks := weaveStoryLeaseHeld(s); blocks && prev != who && !force && !retiredOld {
						return "", sprintLeaseHeldError(id, s)
					}
					// REFUSE a competing owning session on the instance that
					// already holds this seat, BEFORE anything is written — a
					// takeover by a second driver of one conversation is not a
					// handoff. This ran after the private lease token had been
					// minted and saved, so a refused session was left holding
					// the credential that authorizes the very verbs it had
					// just been denied. --force does not reach it: force is how
					// you take a seat from another INSTANCE, and the answer to
					// a second driver of your own conversation is a new
					// instance, not a louder claim on this one.
					leaseInstance, leaseSession := sprintLeaseIdentity()
					if err := sprintLeaseAccepts(id, s.Lease, !stale && !free, leaseInstance, leaseSession); err != nil {
						return "", err
					}
					// INDEPENDENCE: a deputy never conducts what it
					// supervises — an active deputy over this sprint cannot
					// take its conductor lease. Before anything is written.
					if err := vetSprintConductor(id, who, s.Epic); err != nil {
						return "", err
					}
					// The room is the SPRINT's, so a takeover inherits it rather
					// than replacing it — the transcript left by the previous
					// conductor is the handover context, and closing it to open an
					// identical one discarded that and filed a set of meet minutes
					// per hop. Only a sprint with no room gets a new one.
					if s.currentBox().Running() || sprintColumnOpen(s.Column) {
						ensureSprintRoom(s, who)
					}
					// AN OWNER MUST BE AN ADDRESS. Refuse a name that resolves to
					// no agent: every coordination surface (mb, chat, inbox, ping)
					// keys on this string, and one that names nobody is worse than
					// none — it is printed as a contact and silently never answers.
					// CLAIM-TIME: the seat must be RUNNING, not merely declared.
					// A sprint seated to a name with no process behind it accepts
					// room messages and inbox mail that nobody will ever read.
					if err := sprintLeaseAcquire(s, who, force || retiredOld); err != nil {
						return "", err
					}
					raw, hash, fresh, err := prepareSprintLeaseToken(s, who)
					rawToken, minted = raw, fresh
					if err != nil {
						return "", err
					}
					if err := saveSprintLeaseToken(id, who, raw); err != nil {
						return "", err
					}
					s.Lease = &weaveStoryLease{Holder: who, At: time.Now().UTC(), TokenHash: hash}
					stampSprintLeaseInstance(s.Lease, leaseInstance, leaseSession)
					s.Owner = who
					// The brief is printed on TAKE, not offered by a separate verb.
					// `resume` existed only to show it, which meant the takeover
					// path that matters most — inheriting from a conductor that
					// DIED — was the one that printed nothing.
					brief := strings.TrimSpace(s.Continuity)
					if brief == "" {
						brief = "(no continuity brief recorded)"
					}
					switch {
					case free:
						weaveStoryAppend(s, who, kindStage, "took conductor lease (was unclaimed)")
					case prev == who:
						weaveStoryAppend(s, who, kindSystem, "resumed own conductor lease and delivery stream")
					case stale:
						weaveStoryAppend(s, who, kindStage, fmt.Sprintf("took STALE conductor lease from %s (recovery)", prev))
					case retiredOld:
						weaveStoryAppend(s, who, kindStage, fmt.Sprintf("renamed own conductor lease from %s", prev))
					default:
						weaveStoryAppend(s, who, kindStage, fmt.Sprintf("force-took conductor lease from %s", prev))
					}
					recordUnpreparedOverride(s, who, "sprint take", "conductor "+who, unprepared)
					emitSprintEvent(cmd.Context(), id, "", sprintActionLeaseTaken,
						sprintEventSeats{conductor: who}, "")
					return fmt.Sprintf("sprint #%d: %s is now conductor — use this exact name for mb/Meet/chat/ping; %s\n%s\ncontinuity: %s\nOwner mail for this seat: bashy meet dm assistant inbox --json. For updates use bashy meet dm assistant say --json -- 'TEXT'", id, who, sprintReadyLine(id, who), sprintOrientationLine(s), brief), nil
				})
				if err == nil && minted && !remoteSprintCommand() {
					fmt.Fprintf(cmd.ErrOrStderr(), "Sprint %d lease token (save privately; shown once): %s\n", id, rawToken)
				}
				return err
			})
		},
	}
	// Same canon as `sprint start`: --owner is the spelling and PROJECT MANAGER
	// is what the sprint calls its owner.
	role.AttachOwner(cmd.Flags(), &as, role.ProjectManager,
		"accountable for delivery from start to end; required explicitly on every take")
	cmd.Flags().BoolVar(&force, "force", false, "take over a fresh lease")
	cmd.Flags().Bool("override", false, "override manager eligibility (requires --reason)")
	attachUnpreparedOverride(cmd, &unprepared)
	cmd.Flags().String("reason", "", "reason for manager eligibility override")
	flags.attach(cmd)
	return cmd
}

func sprintTakeOwner(cmd *cobra.Command, flags *weaveOutputFlags, as string) (string, error) {
	if !cmd.Flags().Changed("owner") || strings.TrimSpace(as) == "" {
		err := fmt.Errorf("--owner is required, and there are two cases.\n" +
			"  YOU are the manager (you were told to take this sprint): use your OWN name.\n" +
			"    `bashy agent list` to find it, or register one:\n" +
			"    `bashy agent add <name> --tool <tool> --model <model>`\n" +
			"    then re-run with --owner <name>. That is not a guess; it is your identity.\n" +
			"  You are appointing SOMEONE ELSE: choose a NAME from `bashy agent list`\n" +
			"    and ask the user rather than guessing on their behalf.")
		return "", ec(weavecli.EmitError(cmd.ErrOrStderr(), flags.mode(), "sprint take", weavecli.ExitGenericFail, err))
	}
	who := strings.TrimSpace(as)
	if err := validateSprintClaimant(who); err != nil {
		return "", ec(weavecli.EmitError(cmd.ErrOrStderr(), flags.mode(), "sprint take", weavecli.ExitPrecondFail, err))
	}
	who, _ = canonicalFleetAgentName(who)
	if err := bus.CheckRoleSession(who); err != nil {
		return "", ec(weavecli.EmitError(cmd.ErrOrStderr(), flags.mode(), "sprint take", weavecli.ExitPrecondFail, err))
	}
	return who, nil
}

func newWeaveStoryHandoffCmd() *cobra.Command {
	var flags weaveOutputFlags
	var message, to, reviewer, from, story, vendor, circle, unprepared string
	cmd := &cobra.Command{
		Use:     "handoff <sprint>",
		Aliases: []string{"pause"},
		Short:   "Graceful handoff: checkpoint continuity + release the conductor lease",
		Long: `handoff is the conductor exit — Ctrl+C, a planned switch, low context,
or simply stepping away: record a continuity brief and RELEASE the lease so
whoever comes next starts from it. Aliased as pause, which it absorbed.

There is deliberately ONE exit verb. "I am coming back" and "somebody else
takes this" looked like different acts, but which one a departure turns out to
be is not knowable when you leave: a conductor that pauses for five minutes may
be killed, and its successor inherits a sprint with no brief. So the brief is
always required, and the sprint stays equally resumable by anyone.

Two things are untouched. Linked weave workers keep running — changing who
conducts must not stop the work. And the room stays open while the card is
open, so the interval with no conductor is still reachable.

This releases the SEAT, not the CLOCK: the time box keeps running. Use stop to
close the cadence, end when the sprint is finished.

Hand a sprint to a manager only after it has been reviewed. The review rule
is one page: bashy supervisor. A handoff with no reviewed terms on the card
says so on stderr and goes ahead.

Use --to SEAT with --reviewer SEAT to send the brief and notify a default
reviewer on submission. The manager records acceptance after independent review.
Use distinct seats even when one tool runs both. For example:
  bashy sprint handoff 3 --to builder --reviewer planner --todo STORY -m "Run the agreed checks"`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return fmt.Errorf("sprint must be an integer: %q", args[0])
			}
			message = strings.TrimSpace(message)
			if message == "" {
				return fmt.Errorf("-m <continuity brief> required: whoever comes next starts from it, " +
					"and whether that is you or a stranger is not knowable here")
			}
			to, reviewer = strings.TrimSpace(to), strings.TrimSpace(reviewer)
			if (reviewer != "" || story != "") && to == "" {
				return fmt.Errorf("--reviewer and --todo require --to")
			}
			if cmd.Flags().Changed("yolo") && (!sprintPoolTarget(to) || circle != "") {
				return fmt.Errorf("--yolo requires a pool lease (--to band:L4 or --to member:NAME, without --circle)")
			}
			if strings.HasPrefix(to, "member:") && (circle != "" || vendor != "") {
				return fmt.Errorf("--circle and --vendor go with --to band:L4; a member already has its tool")
			}
			var before *weaveStory
			var managerName, reviewName string
			var managerRole, reviewRole handoffRole
			console, fromConsole := consoleCaller(cmd)
			if to != "" {
				// Refuse a named one-shot before leasing a pool member or releasing the incumbent.
				if circle == "" && !strings.HasPrefix(to, "band:") {
					target := strings.TrimPrefix(to, "member:")
					if target == to {
						target = sprintReviewerHolder(to)
					}
					if canonical, ok := canonicalFleetAgentName(target); ok {
						target = canonical
					}
					managerName = target
					managerRole = handoffRoleOf(target)
					if !sprintPoolTarget(to) {
						if err := checkDeliveryMandate(id, "", target, "manage"); err != nil {
							return err
						}
					}
					if err := bus.CheckRoleSession(target); err != nil {
						return err
					}
				}
				// Checked before any seat is leased, so a refusal costs nothing.
				before, err = sprintOwnerSnapshot(id)
				if err != nil {
					return err
				}
				if fromConsole && before.Reviewer != console.previousReviewer {
					return ErrSprintManagerChanged
				}
				reviewName = reviewer
				if reviewName == "" {
					reviewName = before.Reviewer
				}
				reviewRole = handoffRoleOf(reviewMember(reviewName))
				if err := checkHandoffReviewer(id, managerName, reviewer, before.Reviewer, fromConsole); err != nil {
					return err
				}
				if err := sprintDispatchReadyError("sprint handoff", before, story, unprepared); err != nil {
					return err
				}
				// A pointer, never a refusal: the rule has to reach an agent
				// from the command it runs, since no start-up file is promised.
				if _, supervised := cmd.Context().Value(supervisionKey{}).(sprintPlan); !supervised && before.Plan == nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "sprint handoff: sprint #%d goes to a manager with no reviewed terms (judge, test level, hard stop). The review rule: bashy supervisor. To record the terms: bashy sprint supervise %d --help\n", id, id)
				}
			}
			var acquired string
			var handoffSeatAgent string
			var caller bus.ProvenCaller
			if !fromConsole {
				caller, _ = proveSprintCaller()
			}
			if sprintPoolTarget(to) {
				if reviewer == "" {
					return fmt.Errorf("pool handoff requires --reviewer SEAT")
				}
				if err := validateSprintOwner(sprintReviewerHolder(reviewer)); err != nil {
					return fmt.Errorf("reviewer: %w", err)
				}
				// Asked again when the card changes; asked here so that a
				// refusal starts nobody.
				if err := sprintUnansweredGate(before, "hand off"); err != nil {
					return fmt.Errorf("%w\n  handoff refused. The lease was not released", err)
				}
				if circle == "" && strings.HasPrefix(before.PoolLease, "circle:") {
					return errRemoteWorkerRetained
				}
				if circle != "" {
					to, acquired, story, err = requestCircle(cmd, id, circle, to, vendor, story, message, reviewer)
					if err != nil {
						return err
					}
				} else {
					seat, err := leaseSprintSeat(cmd, before, to, vendor, reviewer)
					if err != nil {
						return err
					}
					to, acquired = seat.ID, seat.Lease
					handoffSeatAgent = seat.Agent.Name
					managerName = seat.Agent.Name
				}
			} else if circle != "" {
				return fmt.Errorf("--circle requires --to band:L4")
			} else if vendor != "" {
				return fmt.Errorf("--vendor requires --to band:L4")
			}
			err = runWeaveStoryMutate(cmd, id, "sprint handoff", &flags, func(s *weaveStory) (string, error) {
				// A handoff releases the ROLE; it does not end the SPRINT.
				// "The successor opens their own" was true only once the
				// successor arrived — and the interval before that is the whole
				// problem: an open card, a running box, and no room during the
				// exact window an arriving agent needs to ask who is taking it.
				// The room now belongs to the sprint and waits for them.
				who := weaveStoryConductorName(s, "")
				// Starting a member takes a while. If the sprint went to
				// another manager meanwhile, that one keeps it.
				if to != "" && (before.Reviewer != s.Reviewer ||
					acquired != "" && circle == "" && !sameSprintManager(before, s) ||
					handoffRoleOf(managerName) != managerRole || handoffRoleOf(reviewMember(reviewName)) != reviewRole) {
					return "", fmt.Errorf("%w; see bashy sprint show %d", ErrSprintManagerChanged, id)
				}
				if err := sprintUnansweredGate(s, "hand off"); err != nil {
					return "", fmt.Errorf("%w\n  handoff refused. The lease was not released", err)
				}
				from = who
				if to != "" {
					if strings.HasPrefix(s.PoolLease, "circle:") {
						if acquired != "" {
							return "", errRemoteWorkerRetained
						}
					} else if acquired != "" {
						// Releasing a pool lease destroys its session. Keep the
						// return address alive until the sprint actually ends.
						if s.PoolLease != "" {
							s.RetainedPoolLeases = append(s.RetainedPoolLeases, s.PoolLease)
						}
						s.PoolLease = acquired
					}
				}
				if reviewer != "" {
					holder := sprintReviewerHolder(reviewer)
					if strings.EqualFold(holder, sprintReviewerHolder(to)) {
						return "", ErrSprintReviewer
					}
					if err := validateSprintOwner(holder); err != nil {
						return "", fmt.Errorf("reviewer: %w", err)
					}
					if plan, ok := cmd.Context().Value(supervisionKey{}).(sprintPlan); ok {
						if strings.EqualFold(plan.Judge, to) {
							return "", fmt.Errorf("manager cannot judge its own work; rerun bashy sprint supervise %d --judge %s with the reviewed plan", id, reviewer)
						}
						plan.Started = time.Now().UTC()
						if limit, err := time.ParseDuration(plan.Max); err == nil && limit > 0 {
							plan.DeadlineMS = plan.Started.Add(limit).UnixMilli()
						}
						s.Plan = &plan
					}
					s.Reviewer = reviewer
					// The display name is not proof. Bind only the outgoing reviewer
					// actually holding the lease to this one handoff.
					s.ReviewerSession, s.ReviewerStart, s.AssignedManager = "", "", ""
					if who == sprintReviewerHolder(reviewer) && sprintCallerHolds(s, caller) && caller.Session != "" && caller.Start != "" {
						s.ReviewerSession, s.ReviewerStart, s.AssignedManager = caller.Session, caller.Start, to
					}
				}
				if story != "" {
					root, it, err := resolveSprintStoryFor(s, "", story)
					if err != nil {
						return "", err
					}
					if circle != "" {
						actor, known := weaveConductorIdentity("")
						if !known || s.Lease == nil || s.Lease.Holder != actor || !sprintColumnOpen(s.Column) {
							return "", fmt.Errorf("conductor changed during remote approval")
						}
						if _, err := claimSprintStory(s, id, root, it, to, false); err != nil {
							return "", err
						}
					}
					message = "todo " + it.ID + ": " + message
				}
				roomNote := "; room stays open for the successor"
				if !sprintRoomRetained(s) {
					_ = closeSprintRoom(s, who)
					roomNote = ""
				}
				// THE BRIEF IS ALWAYS REQUIRED. `pause` demanded one and
				// `handoff` did not, on the theory that a pause is temporary
				// and a handoff is not — but which of the two this turns out to
				// be is NOT KNOWABLE HERE. A conductor stepping away for five
				// minutes may be SIGKILLed, and its "I will be back" becomes a
				// stranger's cold start with no brief. That is why the lease is
				// a heartbeat; the brief follows the same reasoning.
				s.Continuity = message + sprintStateAddendum(s)
				if by := caller.String(); fromConsole || !sprintCallerHolds(s, caller) {
					if fromConsole {
						by = console.owner + " on the Team page"
					}
					if by == "" {
						by = "an unproven caller"
					}
					from = by
					weaveStoryAppend(s, who, kindStage, "handoff requested by "+by)
				}
				if to != "" {
					s.Continuity = "to " + to + ": " + s.Continuity + sprintWorkspaceHint(s.ID)
					weaveStoryAppend(s, who, kindStage, "handoff to "+to+": "+message)
					// A pool seat is released before any take-back, so its id
					// stops resolving. Record the agent behind it while the
					// lease names both, for the end scorecard.
					if handoffSeatAgent != "" {
						weaveStoryAppend(s, who, kindStage, "pool seat "+to+" runs agent "+handoffSeatAgent)
					}
					recordUnpreparedOverride(s, who, "sprint handoff", "to "+to, unprepared)
				}
				weaveStoryAppend(s, who, kindStage, "handed off — released conductor lease"+roomNote)
				emitSprintEvent(cmd.Context(), id, "", sprintActionLeaseRelease,
					sprintEventSeats{conductor: who}, "")
				if err := sprintLeaseRelease(s); err != nil {
					return "", err
				}
				return fmt.Sprintf("sprint #%d: lease released; continuity recorded for the next conductor", id), nil
			})
			if err != nil {
				return errors.Join(err, releaseSprintSeat(cmd, acquired))
			}
			if to == "" {
				return nil
			}
			releaseSprintRepo(cmd)
			if circle != "" {
				return nil
			}
			return deliverSprintHandoff(cmd, id, from, to, message, acquired != "")
		},
	}
	cmd.Flags().StringVar(&circle, "circle", "", "request a paired circle or group worker")
	cmd.Flags().Bool("yolo", false, "trust the launch folder and allow unattended tool approvals for a pool lease")
	cmd.Flags().StringVar(&vendor, "vendor", "", "required tool or provider for a band lease")
	cmd.Flags().StringVar(&to, "to", "", "seat, live session, or a manager leased from the local pool: band:L4 or member:NAME")
	cmd.Flags().StringVar(&reviewer, "reviewer", "", "default reviewer notified on submission")
	cmd.Flags().StringVar(&story, "todo", "", "include this sprint story in the handoff")
	cmd.Flags().StringVarP(&message, "message", "m", "", "continuity brief for whoever comes next (required)")
	attachUnpreparedOverride(cmd, &unprepared)
	flags.attach(cmd)
	return cmd
}

func newSprintAbortCmd() *cobra.Command {
	var flags weaveOutputFlags
	cmd := &cobra.Command{
		Use:   "abort <sprint>",
		Short: "Emergency stop: kill every linked run, clear the conductor lease, park the sprint",
		Long: `abort is the hard stop for a sprint gone wrong (a runaway or misdirected
conductor). It KILLS every linked weave run (stops the agent wrapper,
preserves the workspace — run weave prune later), clears the conductor
lease, and parks the sprint in backlog. Unlike handoff (graceful — leaves
in-flight runs intact for a successor) abort tears the work down.

A Bashy-managed project-manager session is stopped before the board is parked;
abort refuses rather than record a completed hard stop while that managed agent
is still running. External managers remain the caller's responsibility.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return fmt.Errorf("sprint must be an integer: %q", args[0])
			}
			who := weaveConductorName("")
			return runSprintOwnerLifecycle(cmd, &flags, id, "sprint abort", "abort managed sprint owner", func() error {
				before, err := sprintOwnerSnapshot(id)
				if err != nil {
					return err
				}
				cwd, _ := os.Getwd()
				if err := stopRecordedSprintOwner(cmd.Context(), before, cwd); err != nil {
					return fmt.Errorf("cannot abort sprint #%d while manager %s is still running: %w", id, before.Owner, err)
				}
				return runWeaveStoryMutate(cmd, id, "sprint abort", &flags, func(s *weaveStory) (string, error) {
					if strings.TrimSpace(s.Owner) != strings.TrimSpace(before.Owner) {
						return "", fmt.Errorf("sprint #%d sprint manager changed concurrently from %s to %s", id, before.Owner, s.Owner)
					}
					killed, failed, err := parkSprint(s, "sprint abort")
					if err != nil {
						return "", err
					}
					weaveStoryAppend(s, who, kindStage, fmt.Sprintf("ABORTED — killed %d run(s), cleared lease, parked in backlog", len(killed)))
					msg := fmt.Sprintf("sprint #%d ABORTED — killed [%s]; lease cleared; parked in backlog", id, strings.Join(killed, " "))
					if len(s.Runs) == 0 {
						msg = fmt.Sprintf("sprint #%d ABORTED — no linked runs; lease cleared; parked in backlog", id)
					}
					if len(failed) > 0 {
						msg += "\n  could not kill (do it manually): " + strings.Join(failed, ", ")
					}
					return msg, nil
				})
			})
		},
	}
	flags.attach(cmd)
	return cmd
}

// parkSprint kills every linked run (workspaces are kept), clears the
// conductor lease and parks the sprint in backlog: the hard stop shared by
// sprint abort and the steward's reap. The caller holds the queue lock.
func parkSprint(s *weaveStory, reason string) (killed, failed []string, err error) {
	for _, r := range s.Runs {
		qd, derr := weaveQueueDirForSprintRun(r)
		if derr != nil {
			failed = append(failed, fmt.Sprintf("%s#%d (%v)", r.Repo, r.ID, derr))
			continue
		}
		if kerr := applyDirectiveKill(qd, r.ID, reason); kerr != nil {
			failed = append(failed, fmt.Sprintf("%s#%d (%v)", r.Repo, r.ID, kerr))
			continue
		}
		killed = append(killed, fmt.Sprintf("%s#%d", r.Repo, r.ID))
	}
	if err := sprintLeaseRelease(s); err != nil {
		return killed, failed, err
	}
	s.Column = "backlog"
	return killed, failed, nil
}

func newWeaveStoryCommentCmd() *cobra.Command {
	var flags weaveOutputFlags
	var kind, author, message string
	cmd := &cobra.Command{
		Use:   `comment <sprint> ["<text>"]`,
		Short: "Append to a sprint's history thread",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return fmt.Errorf("sprint must be an integer: %q", args[0])
			}
			body := message
			if body == "" {
				body = strings.Join(args[1:], " ")
			}
			if strings.TrimSpace(body) == "" {
				return fmt.Errorf("text required (positional or -m)")
			}
			return runWeaveStoryMutate(cmd, id, "sprint comment", &flags, func(s *weaveStory) (string, error) {
				// Resolved INSIDE the closure, where the sprint exists. Resolving it
				// outside meant falling back to the literal "conductor" even when the
				// sprint knew its owner — see the note in checkpoint above; a comment
				// filed under a name its author does not tick as is invisible to that
				// author's own board delta.
				// The AUTHOR is the caller, not the sprint's seats: a comment is a
				// verb any session runs, so it carries the caller's identity, the
				// holder's name when the caller proves it holds the lease, or an
				// unattributable name — never a seat it did not prove it holds.
				who := weaveStoryCallerName(s, author)
				entry := weaveComment{Author: who, Kind: kind, Body: body}
				if record := bus.CurrentGatewayRecord(); record.Present() {
					entry.Author = record.Author()
				} else if id, ok := bus.CurrentIdentity(); ok && id.String() != "" {
					entry.Identity = &id
				}
				weaveStoryAppendEntry(s, entry)
				if action := sprintCommentAction(s, kind, who); action != "" {
					emitSprintEvent(cmd.Context(), id, "", action,
						sprintEventSeats{conductor: who}, "")
				}
				return fmt.Sprintf("sprint #%d +comment", id), nil
			})
		},
	}
	cmd.Flags().StringVar(&kind, "kind", "note", "note|progress|decision|review|blocker")
	cmd.Flags().StringVar(&author, "author", "", "explicit author; default the caller's identity, else an unattributable name")
	cmd.Flags().StringVarP(&message, "message", "m", "", "comment text")
	flags.attach(cmd)
	return cmd
}

func newWeaveStoryLinkCmd() *cobra.Command {
	var flags weaveOutputFlags
	var task int64
	var repo, queue, storyRef string
	cmd := &cobra.Command{
		Use:   "link <sprint> --repo <name> --task <issue> [--story <id>]",
		Short: "Link a pointed weave run (repo + issue) to a sprint — runs are cross-repo",
		Long: `Link a pointed weave run (repo + issue) to a sprint. Runs are cross-repo:
the run may live in a different repo from the sprint's stories.

--story names the sprint story the run delivers. The run is registered to that
story, so "sprint accept" rates the delivery from the run (agent, points, wall
time) even when a worker claimed and submitted the story itself. Without it the
link names no story, and accept needs --agent and --points unless the run was
seeded by "sprint assign". The association is refused, without mutation, when
the run is registered to another story, the story is closed or not on this
sprint, or another live linked run already delivers it.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return fmt.Errorf("sprint must be an integer: %q", args[0])
			}
			if task <= 0 || strings.TrimSpace(repo) == "" {
				return fmt.Errorf("--repo <name> and --task <issue> required (a run lives in a specific repo)")
			}
			// Validate the referenced run BEFORE taking the sprint mutation lock.
			// A sprint link promises that the estimate governs execution; linking
			// missing, unpointed, or corrupt work would make that promise false.
			linked, err := resolveAndValidateSprintRunLink(repo, task, queue)
			if err != nil {
				return ec(weavecli.EmitError(cmd.ErrOrStderr(), flags.mode(), "sprint link",
					weavecli.ExitInvalidArg, err))
			}
			return runWeaveStoryMutate(cmd, id, "sprint link", &flags, func(s *weaveStory) (string, error) {
				if strings.TrimSpace(storyRef) != "" {
					return sprintLinkStory(s, currentBoard, linked, storyRef)
				}
				for _, story := range currentBoard {
					// A DONE sprint's links are a historical record, not a live
					// claim. Blocking on them means a run can never be worked
					// again once any sprint that touched it has shipped — and
					// with recycled ids it also means a NEW run inherits the
					// claim of a retired one. A run may be claimed by at most
					// one sprint that is still in play; `sprint show` keeps the
					// finished sprint's record either way.
					if story.ID != id && story.Column == "done" {
						continue
					}
					for _, r := range story.Runs {
						same, serr := sameSprintRun(r, linked)
						if serr != nil {
							return "", fmt.Errorf("cannot prove %s#%d is not already linked: %w", repo, task, serr)
						}
						if !same {
							continue
						}
						if story.ID == id {
							return fmt.Sprintf("sprint #%d already links %s#%d", id, repo, task), nil
						}
						return "", fmt.Errorf("%s#%d is already linked to sprint #%d", repo, task, story.ID)
					}
				}
				s.Runs = append(s.Runs, linked)
				return fmt.Sprintf("sprint #%d linked %s#%d", id, repo, task), nil
			})
		},
	}
	cmd.Flags().StringVar(&repo, "repo", "", "repo the run lives in")
	cmd.Flags().StringVar(&queue, "queue", "", "exact opaque queue tag when multiple same-named checkouts contain the run")
	cmd.Flags().Int64Var(&task, "task", 0, "pointed weave run/issue id in that repo (points must be 1,2,3,5,8)")
	cmd.Flags().StringVar(&storyRef, "story", "", "sprint story the run delivers (registers the run to it for accept rating)")
	flags.attach(cmd)
	return cmd
}

// sprintRunMatchesRef reports whether a linked run record names the run the
// caller asked to unlink.
//
// This deliberately does NOT go through sameSprintRun. That helper resolves a
// legacy record's queue directory on disk to decide identity, and returns an
// error when it cannot — correct for `link`, where creating a duplicate claim
// is the hazard, but exactly wrong here. The reason a link needs removing is
// usually that the run is GONE: abandoned, pruned, or its whole queue deleted.
// An unlink that fails once the referent disappears can never clean up the one
// case it exists for, so matching is decided from the record alone.
//
// An explicit --queue must match exactly. A record predating queue identity
// carries an empty Queue and therefore never matches an explicit one; omit the
// flag to reach those.
func sprintRunMatchesRef(r sprintRun, repo string, task int64, queue string) bool {
	if r.Repo != repo || r.ID != task {
		return false
	}
	if queue != "" {
		return r.Queue == queue
	}
	return true
}

func newWeaveStoryUnlinkCmd() *cobra.Command {
	var flags weaveOutputFlags
	var task int64
	var repo, queue string
	cmd := &cobra.Command{
		Use:   "unlink <sprint> --repo <name> --task <issue>",
		Short: "Remove a linked weave run from a sprint — the inverse of `sprint link`",
		Long: `Detach a run from a sprint card.

Runs are linked to record which work a sprint governs. When a run is abandoned,
pruned, or re-filed under a new id, its link outlives it and the card keeps
naming work that no longer exists. Without a way to remove one, a card's run
list can only ever grow, and a long campaign accumulates dead references that
every later reader has to chase before discovering they lead nowhere.

Unlink does NOT require the run to still exist — a dangling reference is the
usual reason to run it. It removes the card's claim and nothing else: the run
itself, if it is still there, is untouched and may be linked to another sprint
afterwards.

Ambiguity is refused rather than guessed. If a card links several runs that
share a repo and id across different checkouts, name the one you mean with
--queue instead of removing whichever happened to be stored first.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return fmt.Errorf("sprint must be an integer: %q", args[0])
			}
			if task <= 0 || strings.TrimSpace(repo) == "" {
				return fmt.Errorf("--repo <name> and --task <issue> required (a run lives in a specific repo)")
			}
			return runWeaveStoryMutate(cmd, id, "sprint unlink", &flags, func(s *weaveStory) (string, error) {
				var matched []int
				for i, r := range s.Runs {
					if sprintRunMatchesRef(r, repo, task, queue) {
						matched = append(matched, i)
					}
				}
				if len(matched) == 0 {
					// Report rather than fail: the caller's intent is "this
					// card must not link that run", and that is already true.
					// The wording must not read as though something was
					// removed — a no-op reported as a removal is how a stale
					// link survives a cleanup that believed it succeeded.
					return fmt.Sprintf("sprint #%d does not link %s#%d — nothing removed", id, repo, task), nil
				}
				if len(matched) > 1 {
					qs := make([]string, 0, len(matched))
					for _, i := range matched {
						q := s.Runs[i].Queue
						if q == "" {
							q = "(no queue recorded)"
						}
						qs = append(qs, q)
					}
					return "", fmt.Errorf("sprint #%d links %s#%d %d times across queues %s: name one with --queue",
						id, repo, task, len(matched), strings.Join(qs, ", "))
				}
				i := matched[0]
				removed := s.Runs[i]
				s.Runs = append(s.Runs[:i], s.Runs[i+1:]...)
				if note := sprintUnlinkStory(removed); note != "" {
					return fmt.Sprintf("sprint #%d unlinked %s#%d; %s", id, repo, task, note), nil
				}
				if removed.Queue != "" {
					return fmt.Sprintf("sprint #%d unlinked %s#%d (queue %s)", id, repo, task, removed.Queue), nil
				}
				return fmt.Sprintf("sprint #%d unlinked %s#%d", id, repo, task), nil
			})
		},
	}
	cmd.Flags().StringVar(&repo, "repo", "", "repo the run lives in")
	cmd.Flags().StringVar(&queue, "queue", "", "exact opaque queue tag when the card links this repo+id more than once")
	cmd.Flags().Int64Var(&task, "task", 0, "linked weave run/issue id in that repo")
	flags.attach(cmd)
	return cmd
}

func validateSprintRunLink(repo string, task int64) error {
	_, err := resolveAndValidateSprintRunLink(repo, task, "")
	return err
}

func resolveAndValidateSprintRunLink(repo string, task int64, queue string) (sprintRun, error) {
	queueDir, err := resolveSprintRunQueue(repo, task, queue)
	if err != nil {
		return sprintRun{}, err
	}
	q, err := loadWeaveQueue(queueDir)
	if err != nil {
		return sprintRun{}, fmt.Errorf("load weave queue for repo %q: %w", repo, err)
	}
	run := findWeaveItem(q, task)
	if run == nil {
		return sprintRun{}, fmt.Errorf("repo %q has no weave run #%d", repo, task)
	}
	cap, valid := weavePointRuntimeCap(run.Points)
	if !valid && run.Points != 0 {
		return sprintRun{}, fmt.Errorf("cannot link %s#%d: invalid story points %d (want 1,2,3,5,8)", repo, task, run.Points)
	}
	// Linking promises that the run's execution is bounded. Points bound it
	// through their derived cap; a run that needs more than the 8-point cap
	// stays unpointed and is bounded by the explicit --max-runtime it was
	// launched with instead — the same promise, so it links once launched.
	// An unpointed run still in planning has made no promise yet.
	if run.Points == 0 && run.State == "todo" {
		return sprintRun{}, fmt.Errorf("cannot link %s#%d: run has no story points; set one of 1,2,3,5,8, or launch it with an explicit --max-runtime and link it then", repo, task)
	}
	// A run that has left planning may already have a wrapper or preserved
	// execution record. Fail closed on legacy/unbounded or stale over-cap
	// launch specs. A running watchdog cannot be retrofitted safely.
	if run.State != "todo" {
		if run.LaunchSpec == nil || run.LaunchSpec.MaxRuntime <= 0 {
			if run.Points == 0 {
				return sprintRun{}, fmt.Errorf("cannot link %s#%d: state %q has no bounded launch runtime; stop and restart it with --max-runtime (or story points) first", repo, task, run.State)
			}
			return sprintRun{}, fmt.Errorf("cannot link %s#%d: state %q has no bounded launch runtime; stop and restart it under its point cap first", repo, task, run.State)
		}
		if valid && run.LaunchSpec.MaxRuntime > cap {
			return sprintRun{}, fmt.Errorf("cannot link %s#%d: launch runtime %s exceeds the %d-point cap %s; stop and restart it under its point cap first", repo, task, run.LaunchSpec.MaxRuntime, run.Points, cap)
		}
	}
	return sprintRun{
		Repo:  strings.TrimSpace(repo),
		ID:    task,
		Queue: filepath.Base(queueDir),
		Born:  run.Created,
	}, nil
}

// newWeaveCheckpointCmd is the conductor's durability heartbeat: update
// the continuity record AND refresh the lease in one call. Run it after
// each meaningful step so that if the conductor dies (SIGKILL / token
// exhaustion) the successor has a current resume brief and the lease
// goes stale on schedule.
func newWeaveCheckpointCmd() *cobra.Command {
	var flags weaveOutputFlags
	var message string
	cmd := &cobra.Command{
		Use:   "checkpoint <sprint>",
		Short: "Update a sprint's continuity record + refresh the conductor lease",
		Long: `checkpoint writes the resume brief a fresh conductor reads to continue,
and refreshes the lease heartbeat. Run it frequently — it is the
durability mechanism: a conductor that dies between checkpoints loses
only the work since the last one, and its lease goes stale so a
successor can take over.

  bashy sprint checkpoint 3 -m "P3: LWS manifest drafted (task #11 doing);
  next: wire clusterCanHold; blocker: none"`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return fmt.Errorf("sprint must be an integer: %q", args[0])
			}
			if strings.TrimSpace(message) == "" {
				return fmt.Errorf("-m <resume brief> required")
			}
			return runWeaveStoryMutate(cmd, id, "sprint checkpoint", &flags, func(s *weaveStory) (string, error) {
				prev, stale, free := weaveStoryLeaseState(s)
				if free {
					return "", fmt.Errorf("sprint #%d lease is unclaimed — take it explicitly before checkpointing", id)
				}
				if stale {
					return "", fmt.Errorf("sprint #%d lease is STALE (was %s) — take it explicitly to recover", id, prev)
				}
				s.Continuity = message
				if err := sprintLeaseRefresh(s, s.Lease.AttachedPID); err != nil {
					return "", err
				}
				// AUTHOR WITH THE HOLDER THIS COMMAND JUST VALIDATED.
				//
				// It used to resolve the author BEFORE the sprint was loaded, through
				// weaveConductorName, which consults only the ephemeral session
				// identity and falls back to the literal string "conductor". So a
				// manager holding the seat under its own name filed its checkpoints
				// as "conductor" while this function's own success line named the
				// holder correctly — one actor, two names, in one command.
				//
				// That is not cosmetic. The continuity record is what a successor
				// reads cold, and `sprint tick` measures "what changed since you last
				// acted" from the manager's own thread entries: an entry filed under
				// a different name is invisible to the manager who wrote it, so the
				// baseline never advances and every tick re-reports the same delta.
				//
				// prev is the right identity by construction — the branches above
				// refuse unless the lease is live and held, so prev IS whoever is
				// acting, already verified.
				weaveStoryAppend(s, prev, "progress", "checkpoint")
				return fmt.Sprintf("sprint #%d: continuity updated, lease refreshed (%s)%s",
					id, prev, sprintUnreadReminder(prev)), nil
			})
		},
	}
	cmd.Flags().StringVarP(&message, "message", "m", "", "the resume brief")
	flags.attach(cmd)
	return cmd
}

// ---- shared helpers -------------------------------------------------

func weaveStoryAppend(s *weaveStory, author, kind, body string) {
	weaveStoryAppendEntry(s, weaveComment{Author: author, Kind: kind, Body: body})
}

func weaveStoryAppendEntry(s *weaveStory, entry weaveComment) {
	entry.Body = strings.TrimSpace(entry.Body)
	if s == nil || entry.Body == "" {
		return
	}
	if entry.Kind == "" {
		entry.Kind = "note"
	}
	if entry.Author == "" {
		entry.Author = "conductor"
	}
	// Stamp only the written entry, after the verb has resolved its seats.
	if record := bus.CurrentGatewayRecord(); record.Present() {
		entry.Identity = record.Identity()
	}
	entry.At = time.Now().UTC()
	s.Thread = append(s.Thread, entry)
	s.UpdatedAt = entry.At
	// THE ONE HOOK. Announcing is a projection of this log rather than a post
	// call in each verb, so a stage verb added later is announced for free and
	// the board can never disagree with the thread. See sprint_stage_announce.go
	// for the kind taxonomy and why re-taking your own lease is not a stage.
	//
	// The host event log (bashy events) is the same projection, wider: it takes
	// EVERY thread kind, since a comment or a verdict is as much a fact to a
	// watcher as a stage change.
	room.Record(room.EventSprint, entry.Author, fmt.Sprintf("sprint:#%d", s.ID), entry.Kind, entry.Body)
	if entry.Kind == kindStage {
		announceStage(s, entry.Author, entry.Body)
	}
}

// weaveStoryDir resolves the USER-GLOBAL sprint board dir
// (~/.bashy/sprint) — NOT a per-repo queue. A sprint spans repos, so its
// board lives above any one repo; the board reuses the weaveQueue store
// (only its Sprints field) + the same flock, just at a repo-less dir. No
// git repo is required to manage the board.
func weaveStoryDir(cmd *cobra.Command, mode weavecli.OutputMode, op string) (string, error) {
	// THE STORE MUST BE REDIRECTABLE, and not only for tidiness.
	//
	// This resolved to $HOME/.bashy/sprint with no override of any kind, which
	// means there was no way to exercise sprint against a scratch board — and
	// the obvious guess ($BASHY_HOME, which the audit log, foreman state and
	// skills store all honour) silently did nothing. Anyone testing the verbs
	// was therefore editing the real board while believing they were not, and
	// `sprint add` plus `sprint start` are exactly the verbs someone reaches for
	// when trying a feature out. That happened during this feature's own
	// development, on live sprints.
	//
	// The ladder matches audit, foreman and the skills store, so the guess is
	// now the right one.
	dir, err := sprintStoreDir()
	if err != nil {
		return "", ec(weavecli.EmitError(cmd.ErrOrStderr(), mode, op, weavecli.ExitGenericFail, err))
	}
	return dir, nil
}

// runWeaveStoryMutate is the lock→find→mutate→emit skeleton shared by
// the sprint mutators. mut returns a success line (text mode) or an error.
func runWeaveStoryMutate(cmd *cobra.Command, id int64, op string, flags *weaveOutputFlags, mut func(*weaveStory) (string, error)) error {
	mode := flags.mode()
	dir, err := weaveStoryDir(cmd, mode, op)
	if err != nil {
		return err
	}
	var line string
	var activeDirectives []SprintDirective
	var reviewer, blockedBy, blocker string
	lockErr := withWeaveQueueLock(dir, func(q *weaveQueue) error {
		s := findWeaveStory(q, id)
		if s == nil {
			return fmt.Errorf("sprint #%d not found", id)
		}
		// The board is visible to the callback for the duration of the lock:
		// the closing check must know which repos another RUNNING sprint also
		// holds, and that is a property of the set, not of one card.
		prevBoard := currentBoard
		currentBoard = q.Stories
		defer func() { currentBoard = prevBoard }()
		before := len(s.Thread)
		msg, merr := mut(s)
		if merr != nil {
			return merr
		}
		line = msg
		// Notify after the queue commits, for both explicit blockers and
		// reasoned yields. Never wake a reviewer for an older entry.
		if s.Reviewer != "" && len(s.Thread) > before {
			for _, c := range s.Thread[before:] {
				if sprintWaitEvent(c) == "blocked" {
					reviewer, blockedBy, blocker = s.Reviewer, c.Author, c.Body
				}
			}
		}
		if len(s.Directives) > 0 && (op == "sprint take" || op == "sprint start") {
			activeDirectives = activeSprintDirectives(s)
		}
		return nil
	})
	if lockErr != nil {
		code := weavecli.ExitGenericFail
		var invalid sprintInvalidArg
		if strings.Contains(lockErr.Error(), "not found") || errors.As(lockErr, &invalid) {
			code = weavecli.ExitInvalidArg
		}
		return ec(weavecli.EmitError(cmd.ErrOrStderr(), mode, op, code, lockErr))
	}
	if reviewer != "" {
		notice := fmt.Sprintf("sprint #%d blocked: %s", id, blocker)
		if len(notice) > bus.MaxCoordinationBodyBytes {
			notice = fmt.Sprintf("sprint #%d blocked. Read the blocker with bashy sprint show %d", id, id)
		}
		wakeSprintReviewer(cmd, id, blockedBy, reviewer, notice)
	}
	if mode == weavecli.OutputJSON {
		res := map[string]any{"sprint": id, "ok": true}
		if len(activeDirectives) > 0 {
			res["directives"] = activeDirectives
		}
		return ec(emitOK(cmd.OutOrStdout(), mode, op, res))
	}
	reportAnnounceFailure(cmd.ErrOrStderr(), op)
	fmt.Fprintf(cmd.OutOrStdout(), "%s: %s\n", op, line)
	return nil
}

// sprintStoreDir resolves the sprint board's location:
//
//	$BASHY_SPRINT_DIR   the specific override, most precise
//	$BASHY_HOME/sprint  the whole bashy home relocated (tests, sandboxed runs)
//	~/.bashy/sprint     the default, unchanged
func sprintStoreDir() (string, error) {
	if d := strings.TrimSpace(os.Getenv("BASHY_SPRINT_DIR")); d != "" {
		return d, nil
	}
	if h := strings.TrimSpace(os.Getenv("BASHY_HOME")); h != "" {
		return filepath.Join(h, "sprint"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".bashy", "sprint"), nil
}

// SprintStoreDir is sprintStoreDir exported, so a resource map can name the
// sprint board's store without recomputing it.
func SprintStoreDir() (string, error) { return sprintStoreDir() }

// currentBox is the running cycle, or nil when the sprint is not on the clock.
func (s *weaveStory) currentBox() *weaveStoryBox {
	if len(s.Boxes) == 0 {
		return nil
	}
	if last := &s.Boxes[len(s.Boxes)-1]; last.Running() {
		return last
	}
	return nil
}

// lastBox is the most recent cycle whether or not it still runs — what a view
// spanning PAST and PRESENT reads.
func (s *weaveStory) lastBox() *weaveStoryBox {
	if len(s.Boxes) == 0 {
		return nil
	}
	return &s.Boxes[len(s.Boxes)-1]
}

// cadence summarises what this sprint's cycles actually cost against what they
// promised. One cycle is an anecdote; the run of them is the only thing that
// says whether a cadence is real or a label.
func (s *weaveStory) cadence() (cycles int, planned, actual time.Duration) {
	for i := range s.Boxes {
		b := &s.Boxes[i]
		if b.StoppedAt == nil {
			continue // an open cycle has no final cost yet
		}
		cycles++
		planned += b.Planned
		actual += b.Elapsed(*b.StoppedAt)
	}
	return cycles, planned, actual
}

// currentBoard is the sibling stories visible during a locked mutation. It is a
// package var rather than a parameter because every existing mutate callback
// takes one story and threading a second argument through all of them would
// churn a dozen call sites to serve one. It is only ever set while the queue
// lock is held, and restored on the way out.
var currentBoard []*weaveStory
