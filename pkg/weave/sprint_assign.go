package weave

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/qiangli/yoke/pkg/issue"
	"github.com/qiangli/yoke/pkg/ladder"
	"github.com/qiangli/yoke/pkg/lens"
	todopkg "github.com/qiangli/yoke/pkg/todo"
	"github.com/spf13/cobra"
)

const sprintAssignDefaultIdleTimeout = 10 * time.Minute

type sprintAssignGuardKey struct{}

// WithSprintAssignGuard lets a local service recheck its grant after the
// run is linked, immediately before the selected worker starts.
func WithSprintAssignGuard(cmd *cobra.Command, guard func(int64, time.Time, string, string) error) {
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	cmd.SetContext(context.WithValue(ctx, sprintAssignGuardKey{}, guard))
}

// The story and run identify the exact assignment and its evidence thread.
// Keep the checkpoint in both the board record and the worker's brief.
type deliveryRoute struct {
	Scope      string    `json:"scope"`
	ReportTo   string    `json:"report_to"`
	Checkpoint time.Time `json:"checkpoint"`
	Evidence   string    `json:"evidence"`
}
type deliveryRouteKey struct{}

func (r *deliveryRoute) brief() string {
	if r == nil {
		return ""
	}
	return fmt.Sprintf("\nWork only on %q. Report to %s by %s on the story with %s. Report blockers promptly. Leave other managers' workers alone.\n", r.Scope, r.ReportTo, r.Checkpoint.Format(time.RFC3339), r.Evidence)
}

type sprintAssignEvent struct {
	Route       *deliveryRoute `json:"delegation,omitempty"`
	Instance    string         `json:"instance,omitempty"`
	Story       string         `json:"story"`
	Agent       string         `json:"agent"`
	Seat        string         `json:"seat,omitempty"`
	WantedBand  int            `json:"wanted_band,omitempty"`
	Band        int            `json:"band,omitempty"`
	ChosenAgent string         `json:"chosen_agent,omitempty"`
	Expected    float64        `json:"expected"`
	Reason      string         `json:"reason"`
	Run         int64          `json:"run"`
	Manual      bool           `json:"manual,omitempty"`
}

type sprintAssignLaunch struct {
	beforeLaunch func(*weaveItem) error
	Repo, Agent  string
	Run          int64
	Env          map[string]string
	Argv         []string
	PTY          string
	MaxRuntime   time.Duration
	IdleTimeout  time.Duration
}
type sprintAssignDeps struct {
	seed      func() (int64, error)
	preflight func(string) error
	launch    func(*cobra.Command, sprintAssignLaunch) error
	record    func(string, sprintAssignEvent) error
}

func sprintAssignDispatch(cmd *cobra.Command, task ladder.StoryTask, pool []ladder.Entrant, lines ladder.Lines, manual string, dry bool, repo string, deps sprintAssignDeps, idleTimeout ...time.Duration) error {
	var pick, runner ladder.Pick
	if manual != "" {
		found := false
		for _, e := range pool {
			if e.Agent == manual {
				found = true
				if !e.Free {
					return fmt.Errorf("agent %s is busy; refusing to double-book", manual)
				}
				standing, ok := e.Standings[task.Duty]
				if !ok {
					return fmt.Errorf("agent %s has no duty standing", manual)
				}
				pick = ladder.Pick{Agent: manual, Reason: "manual override", Expected: ladder.Expected(ladder.Rating{R: standing.R, RD: standing.RD}, ladder.Rating{R: task.Rating, RD: 50})}
				break
			}
		}
		if !found {
			return fmt.Errorf("agent %q is not an eligible fleet binding", manual)
		}
		remaining := make([]ladder.Entrant, 0, len(pool))
		for _, e := range pool {
			if role, _ := deliverySeat(e.Agent); role == "" && e.Agent != pick.Agent {
				remaining = append(remaining, e)
			}
		}
		runner = ladder.ScheduleStory(task, remaining, lines)
	} else {
		premium, _ := cmd.Flags().GetBool("allow-premium")
		var err error
		pick, runner, err = scoredWorkers(cmd.Context(), task, repo, pool, premium)
		if err != nil {
			if dry {
				fmt.Fprintln(cmd.OutOrStdout(), err)
				return nil
			}
			return err
		}
	}
	fmt.Fprintf(cmd.OutOrStdout(), "pick=%s expected=%.3f reason=%s runner-up=%s (%.3f, %s)\n", pick.Agent, pick.Expected, pick.Reason, runner.Agent, runner.Expected, runner.Reason)
	if dry {
		return nil
	}
	if deps.preflight != nil {
		if err := deps.preflight(pick.Agent); err != nil {
			return err
		}
	}
	run, err := deps.seed()
	if err != nil {
		return err
	}
	// Persist attribution before the worker can produce a commit. A failed launch
	// leaves a linked, attributed queued run for explicit recovery.
	if err = deps.record("assign", sprintAssignEvent{Story: task.ID, Agent: pick.Agent, Expected: pick.Expected, Reason: pick.Reason, Run: run, Manual: manual != ""}); err != nil {
		return err
	}
	for _, e := range pool {
		if e.Agent == pick.Agent && e.Band < task.Band {
			if err = deps.record("fallback", sprintAssignEvent{Story: task.ID, Agent: pick.Agent, ChosenAgent: pick.Agent, Seat: "worker", WantedBand: task.Band, Band: e.Band}); err != nil {
				return err
			}
			break
		}
	}
	launchIdle := sprintAssignDefaultIdleTimeout
	if len(idleTimeout) > 0 && idleTimeout[0] > 0 {
		launchIdle = idleTimeout[0]
	}
	return deps.launch(cmd, sprintAssignLaunch{Repo: repo, Agent: pick.Agent, Run: run, Env: map[string]string{"BASHY_AGENT": pick.Agent}, IdleTimeout: launchIdle})
}

func sprintReviewDispatch(cmd *cobra.Command, story string, author ladder.DutyStanding, band int, vendor string, pool []ladder.Entrant, dry bool, record func(string, sprintAssignEvent) error, preflight ...func(string) error) error {
	_ = author
	// An unavailable reviewer means waiting or escalating. Capacity
	// pressure cannot waive the author's band or the vendor boundary.
	eligible := make([]ladder.Entrant, 0, len(pool))
	for _, e := range pool {
		if e.Band >= band && vendor != "" && e.Vendor != "" && !strings.EqualFold(e.Vendor, vendor) {
			eligible = append(eligible, e)
		}
	}
	choices := seatPanel(eligible, 1, vendor)
	pick := ladder.Pick{Reason: "wait"}
	if len(choices) > 0 {
		pick = ladder.Pick{Agent: choices[0].Agent, Reason: fmt.Sprintf("cascade:L%d", choices[0].Band)}
	}
	if pick.Agent == "" {
		fmt.Fprintf(cmd.OutOrStdout(), "capacity wait: no agent available for independent review at band %d or above; arrange a different vendor or escalate\n", band)
		return nil
	}
	fmt.Fprintf(cmd.OutOrStdout(), "reviewer=%s reason=%s\n", pick.Agent, pick.Reason)
	if dry {
		return nil
	}
	if len(preflight) > 0 && preflight[0] != nil {
		if err := preflight[0](pick.Agent); err != nil {
			return err
		}
	}
	return record("review-assign", sprintAssignEvent{Story: story, Agent: pick.Agent, Expected: pick.Expected, Reason: pick.Reason})
}

func sprintAssignBusy(queues []*weaveQueue, names []string) bool {
	for _, q := range queues {
		for _, name := range names {
			if weaveAgentWorkingOn(q, name, 0) != nil {
				return true
			}
		}
	}
	return false
}

// Sprint cards do not expose dispatch exclusions. Environment defaults are
// additive with command flags, so a manual pick cannot bypass host policy.
type sprintAssignExclusions struct {
	tools, agents []string
	report        func(agent, reason string)
}

func sprintAssignExcludeOptions(tools, agents []string) (sprintAssignExclusions, error) {
	x := sprintAssignExclusions{tools: append([]string(nil), tools...), agents: append([]string(nil), agents...)}
	for _, entry := range strings.Split(os.Getenv("BASHY_SPRINT_DISPATCH_EXCLUDE"), ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		kind, name, ok := strings.Cut(entry, ":")
		name = strings.TrimSpace(name)
		if !ok || name == "" {
			return x, fmt.Errorf("invalid dispatch exclusion %q: want tool:TOOL or agent:NAME", entry)
		}
		switch strings.TrimSpace(kind) {
		case "tool":
			x.tools = append(x.tools, name)
		case "agent":
			x.agents = append(x.agents, name)
		default:
			return x, fmt.Errorf("invalid dispatch exclusion %q: want tool:TOOL or agent:NAME", entry)
		}
	}
	return x, nil
}

// Only cached probe evidence is consulted: dispatch never invokes a probe.
func sprintAssignPool(root string, events []ladder.Event, now time.Time, exclusions ...sprintAssignExclusions) ([]ladder.Entrant, ladder.Lines, error) {
	return seatPool(root, events, now, exclusions...)
}

func sprintAssignReadEvents() ([]ladder.Event, error) {
	path := ladder.DefaultStorePath()
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	store, err := ladder.OpenStore(path)
	if err != nil {
		return nil, err
	}
	return store.Read()
}

func sprintAssignRecord(cmd *cobra.Command, id int64, kind string, event sprintAssignEvent) error {
	dir, err := sprintStoreDir()
	if err != nil {
		return err
	}
	return withWeaveQueueLock(dir, func(q *weaveQueue) error {
		s := findWeaveStory(q, id)
		if s == nil {
			return fmt.Errorf("sprint #%d not found", id)
		}
		if err := authorizeSprintLeaseToken(cmd, s, kind); err != nil {
			return err
		}
		b, err := json.Marshal(event)
		if err != nil {
			return err
		}
		entry := weaveComment{Author: weaveConductorName(""), Kind: kind, Body: string(b)}
		if kind == "review-assign" {
			entry.StoryID = event.Story
			entry.ReviewRun = &sprintReviewAssignment{Agent: event.Agent, Instance: event.Instance, Run: event.Run}
		}
		weaveStoryAppendEntry(s, entry)
		emitSprintAssignEvent(cmd.Context(), s, kind, event)
		return nil
	})
}

// sprintAssignCollaborationPreamble is appended to every fleet worker brief.
// Workers share the host with other lanes; before this, only managers and
// conductors ever saw the collaboration rules, so a worker that met a diff it
// did not make could only guess. The full procedure lives in the collaborate
// skill; this is the pointer plus the rules that must hold without reading it.
const sprintAssignCollaborationPreamble = `
Collaboration (other agents share this host; ` + "`bashy skill show collaborate`" + ` is the procedure):
- Watch your mail: ` + "`bashy inbox`" + ` every few minutes; answer blocking requests first.
- A change you did not make is someone's work: never stash, revert, reset, ` + "`git add -A`" + ` or commit it.
  Find the owner with ` + "`bashy claim who [PATH]`" + ` and ask with ` + "`bashy mb send <holder> \"...\"`" + `.
- Claim before exclusive use (host, ollama, podman, GPU, account): ` + "`bashy claim NAME --intent TEXT`" + `;
  on refusal ` + "`bashy claim request NAME -m TEXT`" + ` or wait — never --force without contact.
- Announce a freeze, a build cut or a pin bump: ` + "`bashy mb post --topic announce \"...\"`" + `.
`

func sprintAssignSeed(cmd *cobra.Command, sprint int64, root string, story *issue.Issue, points, band int, scriptBody ...*weaveScriptAssignment) (int64, error) {
	return sprintAssignSeedIn(cmd, sprint, root, root, story, points, band, scriptBody...)
}

func sprintAssignSeedIn(cmd *cobra.Command, sprint int64, root, storyRoot string, story *issue.Issue, points, band int, scriptBody ...*weaveScriptAssignment) (int64, error) {
	if todopkg.IsClosed(story.Status) || story.Weave != 0 {
		return 0, fmt.Errorf("story %s is closed or already linked to run #%d", story.ID, story.Weave)
	}
	dir, err := weaveQueueDir(root)
	if err != nil {
		return 0, err
	}
	body := story.Body
	if len(story.Refs) > 0 {
		body += fmt.Sprintf("\n\nThis issue also touches: %v\n", story.Refs)
	}
	body += fmt.Sprintf("\n\nDelivery commit trailers:\nSprint: #%d\nStory: #%d\nStory-ID: %s\n", sprint, story.Seq, story.ID)
	body += sprintAssignCollaborationPreamble
	if cmd != nil && cmd.Context() != nil {
		route, _ := cmd.Context().Value(deliveryRouteKey{}).(*deliveryRoute)
		body += route.brief()
	}
	body = applySprintDirectivesForID(body, sprint)
	if len(scriptBody) > 0 {
		body = scriptBody[0].Body
	}
	var run *weaveItem
	err = withWeaveQueueLock(dir, func(q *weaveQueue) error {
		for _, it := range q.Items {
			if it.Register == story.ID && !isTerminalState(it.State) {
				return fmt.Errorf("story already has run #%d", it.ID)
			}
		}
		run = &weaveItem{ID: q.NextID, Title: story.Title, Body: body, Priority: story.Priority, Stage: story.Stage, Register: story.ID, State: "todo", Created: time.Now().UTC(), Points: points, Band: band, Judge: weaveJudgeNone}
		if len(scriptBody) > 0 {
			run.ScriptAssignment = scriptBody[0]
		}
		q.NextID++
		q.Root = root
		q.Items = append(q.Items, run)
		return nil
	})
	if err != nil {
		return 0, err
	}
	story.Weave = run.ID
	story.Status = todopkg.StatusAssigned
	if _, err = todopkg.RepoStore(storyRoot).Save(story); err != nil {
		return 0, err
	}
	board, err := sprintStoreDir()
	if err != nil {
		return 0, err
	}
	err = withWeaveQueueLock(board, func(q *weaveQueue) error {
		s := findWeaveStory(q, sprint)
		if s == nil {
			return fmt.Errorf("sprint not found")
		}
		s.Runs = append(s.Runs, sprintRun{Repo: filepath.Base(root), Queue: filepath.Base(dir), ID: run.ID, Born: run.Created})
		return nil
	})
	return run.ID, err
}

// The legacy in-process start API reads cwd and environment. Serialize and
// restore that adapter's process state; the scheduling layer passes explicit
// requests, allowing tests to replace launch without executing any binary.
var sprintAssignLaunchMu sync.Mutex
var sprintAssignLaunchWorker = func(cmd *cobra.Command, r sprintAssignLaunch) error {
	sprintAssignLaunchMu.Lock()
	defer sprintAssignLaunchMu.Unlock()
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	if err = os.Chdir(r.Repo); err != nil {
		return err
	}
	defer os.Chdir(cwd)
	for key, value := range r.Env {
		old, had := os.LookupEnv(key)
		if err = os.Setenv(key, value); err != nil {
			return err
		}
		defer func(k, v string, exists bool) {
			if exists {
				_ = os.Setenv(k, v)
			} else {
				_ = os.Unsetenv(k)
			}
		}(key, old, had)
	}
	argv, pty := r.Argv, r.PTY
	if len(argv) == 0 {
		argv = []string{r.Agent}
	}
	if pty == "" {
		pty = "never"
	}
	idle := r.IdleTimeout
	if idle <= 0 {
		idle = sprintAssignDefaultIdleTimeout
	}
	return runWeaveStart(cmd, r.Run, "", argv, weaveStartOptions{beforeLaunch: r.beforeLaunch, pty: pty, maxRuntime: r.MaxRuntime, idleTimeout: idle}, &weaveOutputFlags{})
}

func newSprintAssignCmd() *cobra.Command { return sprintAssignCommand(false) }
func newSprintReviewCmd() *cobra.Command { return sprintAssignCommand(true) }

func sprintAssignCommand(review bool) *cobra.Command {
	var repo, manual, author string
	var scriptFile, scriptRunner string
	var excludeTools, excludeAgents []string
	var requiredCaps []string
	var points, band, authorBand int
	var dry bool
	var idleTimeout, maxRuntime time.Duration
	var verify, unprepared string
	name := "assign"
	short := "Schedule a fleet worker through the band ladder"
	if review {
		name = "review"
		short = "Schedule a fleet reviewer for a story, band-selected against the attempt's author"
	}
	cmd := &cobra.Command{Use: name + " <sprint> <story>", Short: short, Args: cobra.ExactArgs(2)}
	if review {
		cmd.Long = "review schedules a fleet reviewer for a story; the reviewer records its verdict with\n" +
			"`bashy sprint review-result <sprint> --story <story> --verdict approve|request-changes`.\n\n" +
			"A review is a tool, not a gate: accept needs one only on a sprint that turned it on with\n" +
			"`bashy sprint directive add <sprint> \"reviews on this sprint\" --by operator --preapprove require:review`\n" +
			"(off again with `bashy sprint directive rm <sprint> <directive>`)."
	}
	cmd.Flags().StringVar(&repo, "repo", "", "repository holding the story")
	cmd.Flags().BoolVar(&dry, "dry-run", false, "print selection without mutation or launch")
	cmd.Flags().StringArrayVar(&excludeTools, "exclude-tool", nil, "exclude tool (repeatable; adds to BASHY_SPRINT_DISPATCH_EXCLUDE tool:TOOL,agent:NAME)")
	cmd.Flags().StringArrayVar(&excludeAgents, "exclude-agent", nil, "exclude agent binding (repeatable; adds to environment exclusions)")
	cmd.Flags().StringArrayVar(&requiredCaps, "require-capability", nil, "require a declared model capability (repeatable)")
	if review {
		cmd.Flags().StringVar(&author, "author", "", "author tool:model")
		cmd.Flags().IntVar(&authorBand, "author-band", 0, "author band (3, 4 or 5)")
	} else {
		cmd.Flags().StringVar(&scriptFile, "script-task", "", "validated JSON task file; exact body, local execution, no fleet/model selection")
		cmd.Flags().StringVar(&scriptRunner, "script-runner", "", "absolute trusted Yoke binary for --script-task")
		cmd.Flags().IntVar(&points, "points", 3, "story points (1, 2, 3, 5 or 8; defaults to 3)")
		cmd.Flags().IntVar(&band, "band", 3, "owning band (3, 4 or 5)")
		cmd.Flags().Bool("allow-premium", false, "allow metered accounts for unnamed assignment")
		cmd.Flags().StringVar(&manual, "agent", "", "manual assignment override, recorded in the thread")
		attachUnpreparedOverride(cmd, &unprepared)
		cmd.Flags().DurationVar(&idleTimeout, "idle-timeout", 0, "output-idle watchdog threshold; 0 keeps default (10m)")
		cmd.Flags().StringVar(&verify, "verify", "", "verify command the run records at terminal time (`bash -c` in the workspace); without one the worker cannot submit its own story")
		cmd.Flags().DurationVar(&maxRuntime, "max-runtime", 0, "run wall-time cap; 0 keeps the points-derived default")
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		exclusions, err := sprintAssignExcludeOptions(excludeTools, excludeAgents)
		if err != nil {
			return err
		}
		exclusions.report = func(agent, reason string) {
			fmt.Fprintf(cmd.OutOrStdout(), "excluded=%s reason=%s\n", agent, reason)
		}
		if !review && (strings.TrimSpace(repo) == "" || band < 3 || band > 5) {
			return fmt.Errorf("--repo PATH and --band 3|4|5 required")
		}
		if review && (authorBand < 3 || authorBand > 5 || !strings.Contains(author, ":")) {
			return fmt.Errorf("--author tool:model and --author-band 3|4|5 required")
		}
		flags := weaveOutputFlags{}
		id, err := sprintArg(cmd, flags.mode(), "sprint "+name, args[0])
		if err != nil {
			return err
		}
		dir, err := sprintStoreDir()
		if err != nil {
			return err
		}
		q, err := loadWeaveQueue(dir)
		if err != nil {
			return err
		}
		s := findWeaveStory(q, id)
		if s == nil {
			return fmt.Errorf("sprint #%d not found", id)
		}
		root, story, err := resolveSprintStoryFor(s, repo, args[1])
		if err != nil {
			return err
		}
		if !review {
			if err := sprintStoryReadyError("sprint assign", s, root, story, unprepared); err != nil {
				return err
			}
			if !dry && todopkg.Unprepared(story) {
				if err := recordUnpreparedOverrideOn(id, weaveConductorName(""), "sprint assign", "story "+shortSprintStoryID(story.ID), unprepared); err != nil {
					return err
				}
			}
		}
		effIdleTimeout := sprintAssignDefaultIdleTimeout
		if idleTimeout > 0 {
			effIdleTimeout = idleTimeout
		}
		if scriptFile != "" || scriptRunner != "" {
			if premium, _ := cmd.Flags().GetBool("allow-premium"); premium || manual != "" || len(excludeTools) > 0 || len(excludeAgents) > 0 || len(requiredCaps) > 0 {
				return fmt.Errorf("script assignment cannot combine fleet selection flags")
			}
			return sprintAssignScript(cmd, id, root, story, points, band, scriptFile, scriptRunner, dry, effIdleTimeout)
		}
		events, err := sprintAssignReadEvents()
		if err != nil {
			return err
		}
		pool, lines, err := sprintAssignPool(root, events, time.Now(), exclusions)
		if err != nil {
			return err
		}
		if len(requiredCaps) > 0 {
			eligible := pool[:0]
			for _, entrant := range pool {
				_, _, model, bindErr := fleetCatalog().Binding(entrant.Agent)
				missing := ""
				if bindErr != nil {
					missing = bindErr.Error()
				}
				for _, required := range requiredCaps {
					found := false
					for _, declared := range model.Capabilities {
						if declared == required {
							found = true
							break
						}
					}
					if !found {
						missing = required
						break
					}
				}
				if missing != "" {
					fmt.Fprintf(cmd.OutOrStdout(), "excluded=%s reason=missing declared capability %s (catalog checked %s)\n", entrant.Agent, missing, time.Now().Format(time.RFC3339))
					continue
				}
				eligible = append(eligible, entrant)
			}
			pool = eligible
		}
		route := &deliveryRoute{Scope: story.ID + " " + story.Title, ReportTo: weaveStoryConductorName(s, ""), Checkpoint: time.Now().UTC().Add(30 * time.Minute).Truncate(time.Second), Evidence: "the result, commit if applicable and check results or a blocker"}
		if review {
			route.Evidence = "the independent verdict with findings and checks or a blocker"
		}
		cmd.SetContext(context.WithValue(cmd.Context(), deliveryRouteKey{}, route))
		record := func(kind string, e sprintAssignEvent) error {
			e.Route = route
			if kind == "review-assign" {
				return launchSprintReview(cmd, id, root, e)
			}
			return sprintAssignRecord(cmd, id, kind, e)
		}
		if !dry {
			if err = withWeaveQueueLock(dir, func(q *weaveQueue) error {
				current := findWeaveStory(q, id)
				if current == nil {
					return fmt.Errorf("sprint #%d not found", id)
				}
				if !review && current.budgetSpent(time.Now()) {
					return fmt.Errorf("sprint #%d reached its hard stop; run bashy sprint drive %d with the original gate runner to close", id, id)
				}
				return authorizeSprintLeaseToken(cmd, current, name)
			}); err != nil {
				return err
			}
		}
		if review {
			authorKey := strings.TrimSpace(author)
			vendor := strings.SplitN(authorKey, ":", 2)[0]
			// A caller cannot evade the review boundary by lowering the band
			// or naming another vendor when the story already identifies its author.
			if a, _, _, err := fleetCatalog().Binding(story.Assignee); story.Assignee != "" && err == nil && !strings.EqualFold(authorKey, a.MatrixKey()) {
				return fmt.Errorf("review author does not match the story assignee; use %s", sprintReviewCommand(id, story.ID, story.Assignee))
			}
			if a, tool, model, bindErr := fleetCatalog().Binding(authorKey); bindErr == nil {
				authorBand = max(authorBand, seatBand(model.Band, events, a.MatrixKey()).Band)
				for _, e := range pool {
					if e.Agent == a.Name {
						authorBand = max(authorBand, e.Band)
						break
					}
				}
				authorKey, vendor = a.MatrixKey(), tool.Name
			}
			rep := ladder.Replay(events, ladder.SeasonOf(time.Now()))
			rec := rep.Agents[authorKey]
			standing := ladder.DutyStanding{}
			if rec != nil {
				standing = rec.Standings[ladder.DutyCode]
			}
			filtered := pool[:0]
			for _, e := range pool {
				b, _, _, bindErr := fleetCatalog().Binding(e.Agent)
				if bindErr == nil && b.MatrixKey() != authorKey && !deliveryManager(s, e.Agent) {
					filtered = append(filtered, e)
				}
			}
			return sprintReviewDispatch(cmd, story.ID, standing, authorBand, vendor, filtered, dry, record, func(selected string) error {
				queueDir, err := weaveQueueDir(root)
				if err != nil {
					return err
				}
				if err := cachedBindingReady(queueDir, selected, time.Now()); err != nil {
					return fmt.Errorf("review assignment refused: %w", err)
				}
				fresh, _, err := sprintAssignPool(root, events, time.Now(), exclusions)
				if err != nil {
					return err
				}
				free := false
				for _, e := range fresh {
					if e.Agent == selected {
						free = e.Free
						break
					}
				}
				if !free {
					return fmt.Errorf("review assignment refused: %s became busy or ineligible", selected)
				}
				binding, _, model, _ := fleetCatalog().Binding(selected)
				for _, required := range requiredCaps {
					found := false
					for _, declared := range model.Capabilities {
						if declared == required {
							found = true
							break
						}
					}
					if !found {
						return fmt.Errorf("review assignment refused: %s lost required capability %s", selected, required)
					}
				}
				probeAt := loadFleetProbeCache(queueDir)["agent:"+binding.MatrixKey()].ProbedAt
				fmt.Fprintf(cmd.OutOrStdout(), "readiness=%s binding=%s venue=local-host required_capabilities=%v capacity=local-queue-free evidence=bound-model-smoke+catalog+local-queue probe_at=%s checked_at=%s\n", selected, binding.MatrixKey(), requiredCaps, probeAt.Format(time.RFC3339), time.Now().Format(time.RFC3339))
				return nil
			})
		}
		rating, err := ladder.StoryInitialRating(ladder.Points(points))
		if err != nil {
			return err
		}
		var approved personalDispatch
		if manual != "" {
			a, _, _, err := fleetCatalog().Binding(manual)
			if err != nil {
				return err
			}
			// A binding can be shared by several agents. Do not redirect
			// a named worker or a personal request to a sibling.
			manual = a.Name
		}
		task := ladder.StoryTask{ID: story.ID, Duty: ladder.DutyCode, Band: band, Points: ladder.Points(points), Rating: rating}
		preflight := func(selected string) error {
			if err := checkAssignmentOwner(story.Assignee, selected); err != nil {
				return err
			}
			found := false
			for _, entrant := range pool {
				if entrant.Agent == selected {
					found = true
					if !entrant.Free {
						return fmt.Errorf("assignment refused before launch: %s is busy in the local queue (checked %s)", selected, time.Now().Format(time.RFC3339))
					}
					break
				}
			}
			if !found {
				return fmt.Errorf("assignment refused before launch: %s lacks a required capability or is ineligible; inspect the exclusion reasons above", selected)
			}
			queueDir, err := weaveQueueDir(root)
			if err != nil {
				return err
			}
			if err := cachedBindingReady(queueDir, selected, time.Now()); err != nil {
				return fmt.Errorf("assignment refused before launch: %w", err)
			}
			if role, holder := deliverySeat(selected); role != "" {
				if manual == "" {
					return fmt.Errorf("choose an independent worker instead of the %s", role)
				}
				if err := checkDeliveryMandate(id, story.ID, selected, "assign"); err != nil {
					return err
				}
				approved = personalDispatch{id, story.ID, selected, role, holder}
			}
			binding, _, selectedModel, _ := fleetCatalog().Binding(selected)
			probeAt := loadFleetProbeCache(queueDir)["agent:"+binding.MatrixKey()].ProbedAt
			fmt.Fprintf(cmd.OutOrStdout(), "readiness=%s binding=%s venue=local-host required_capabilities=%v capability_band=%d band_source=%s band_season=%d capacity=local-queue-free evidence=bound-model-smoke+catalog+local-queue probe_at=%s checked_at=%s\n", selected, binding.MatrixKey(), requiredCaps, selectedModel.Band, selectedModel.BandSource, selectedModel.BandSeason, probeAt.Format(time.RFC3339), time.Now().Format(time.RFC3339))
			return nil
		}
		return sprintAssignDispatch(cmd, task, pool, lines, manual, dry, root, sprintAssignDeps{seed: func() (int64, error) {
			run, err := sprintAssignSeed(cmd, id, root, story, points, band)
			if err == nil && verify != "" {
				err = sprintAssignSetVerify(root, run, verify)
			}
			return run, err
		}, preflight: preflight, record: record, launch: func(cmd *cobra.Command, r sprintAssignLaunch) error {
			// Re-read availability after seeding: do not use clones to bypass a busy base.
			fresh, _, err := sprintAssignPool(root, events, time.Now(), exclusions)
			if err != nil {
				return err
			}
			free := false
			for _, e := range fresh {
				if e.Agent == r.Agent {
					free = e.Free
				}
			}
			if !free {
				return fmt.Errorf("agent %s became busy or ineligible; run #%d remains queued", r.Agent, r.Run)
			}
			_, _, currentModel, err := fleetCatalog().Binding(r.Agent)
			if err != nil {
				return fmt.Errorf("run #%d remains queued: %w", r.Run, err)
			}
			for _, required := range requiredCaps {
				found := false
				for _, declared := range currentModel.Capabilities {
					if declared == required {
						found = true
						break
					}
				}
				if !found {
					return fmt.Errorf("run #%d remains queued: %s lost required capability %s", r.Run, r.Agent, required)
				}
			}
			queueDir, err := weaveQueueDir(root)
			if err != nil {
				return err
			}
			if err := cachedBindingReady(queueDir, r.Agent, time.Now()); err != nil {
				return fmt.Errorf("run #%d remains queued: %w", r.Run, err)
			}
			if role, _ := deliverySeat(r.Agent); role != "" || approved.role != "" {
				if !approved.matches(id, story.ID, r.Agent) {
					return fmt.Errorf("the selected worker's role changed; run #%d remains queued", r.Run)
				}
				defer approved.attach(cmd)()
			}
			store := todopkg.RepoStore(root)
			current, err := todopkg.ResolveRef(store, story.ID)
			if err != nil {
				return err
			}
			if !storyBelongsToSprint(current, s) || todopkg.IsClosed(current.Status) {
				return fmt.Errorf("story changed; run #%d remains queued", r.Run)
			}
			if err := checkAssignmentOwner(current.Assignee, r.Agent); err != nil {
				return err
			}
			current.Assignee = r.Agent
			if _, err = store.Save(current); err != nil {
				return err
			}
			if maxRuntime > 0 {
				r.MaxRuntime = maxRuntime
			}
			if guard, ok := cmd.Context().Value(sprintAssignGuardKey{}).(func(int64, time.Time, string, string) error); ok {
				r.beforeLaunch = func(it *weaveItem) error {
					if it.ID != r.Run || it.Register != story.ID || it.LaunchSpec == nil || it.LaunchSpec.Agent != r.Agent {
						return fmt.Errorf("worker assignment changed. Check bashy weave list --all")
					}
					return guard(it.ID, it.Created, it.Register, r.Agent)
				}
			}
			return sprintAssignLaunchWorker(cmd, r)
		}}, effIdleTimeout)
	}
	return cmd
}

// sprintAssignScript uses the normal seed/link and owned process lifecycle. It
// does not impersonate a model agent or rewrite a queue after dispatch.
func sprintAssignScript(cmd *cobra.Command, id int64, root string, story *issue.Issue, points, band int, file, runner string, dry bool, idleTimeout ...time.Duration) error {
	if file == "" || !filepath.IsAbs(runner) {
		return fmt.Errorf("--script-task FILE and --script-runner ABSOLUTE_YOKE required")
	}
	info, err := os.Stat(runner)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return fmt.Errorf("script runner must be executable")
	}
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	body, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil {
		return err
	}
	task, err := lens.DecodeScriptTask(body)
	if err != nil {
		return err
	}
	if _, err = ladder.StoryInitialRating(ladder.Points(points)); err != nil {
		return err
	}
	if todopkg.IsClosed(story.Status) || story.Weave != 0 {
		return fmt.Errorf("story is closed or already linked")
	}
	fmt.Fprintf(cmd.OutOrStdout(), "script=%s help=script no_input=true runner=%s\n", task.Artifact.Digest, runner)
	if dry {
		return nil
	}
	// Authorize before seeding; recording below rechecks the lease.
	dir, err := sprintStoreDir()
	if err != nil {
		return err
	}
	if err = withWeaveQueueLock(dir, func(q *weaveQueue) error {
		s := findWeaveStory(q, id)
		if s == nil {
			return fmt.Errorf("sprint not found")
		}
		return authorizeSprintLeaseToken(cmd, s, "assign")
	}); err != nil {
		return err
	}
	run, err := sprintAssignSeed(cmd, id, root, story, points, band, &weaveScriptAssignment{Body: string(body), Runner: runner, Digest: task.Artifact.Digest})
	if err != nil {
		return err
	}
	if err = sprintAssignRecord(cmd, id, "assign-script", sprintAssignEvent{Story: story.ID, Seat: "script", Run: run, Reason: task.Artifact.Digest}); err != nil {
		return err
	}
	launchIdle := sprintAssignDefaultIdleTimeout
	if len(idleTimeout) > 0 && idleTimeout[0] > 0 {
		launchIdle = idleTimeout[0]
	}
	return sprintAssignLaunchWorker(cmd, sprintAssignLaunch{Repo: root, Run: run, Argv: append([]string{runner}, task.WorkerArgs()...), PTY: "always", MaxRuntime: time.Minute, IdleTimeout: launchIdle})
}

// weaveScriptAssignment freezes the trusted local process contract separately
// from story ownership. Such a process supplies evidence, never claims/submits.
type weaveScriptAssignment struct {
	Body   string `json:"body"`
	Runner string `json:"runner"`
	Digest string `json:"digest"`
}

// sprintAssignSetVerify records the conductor's verify command on a seeded
// run, so the worker's terminal state carries a verify result and the run can
// submit its own story (weaveSubmitWorkerStories refuses without one).
func sprintAssignSetVerify(root string, run int64, verify string) error {
	dir, err := weaveQueueDir(root)
	if err != nil {
		return err
	}
	return withWeaveQueueLock(dir, func(q *weaveQueue) error {
		for _, it := range q.Items {
			if it.ID == run {
				it.VerifyCommand = verify
				return nil
			}
		}
		return fmt.Errorf("run #%d not found", run)
	})
}

// Reviews run separately from delivery. They never register as the story's
// worker, and only the launcher can associate a fresh instance with the pick.
func launchSprintReview(cmd *cobra.Command, id int64, root string, event sprintAssignEvent) error {
	if role, _ := deliverySeat(event.Agent); role != "" {
		return fmt.Errorf("choose an independent reviewer instead of the %s", role)
	}
	dir, err := weaveQueueDir(root)
	if err != nil {
		return err
	}
	if err = withWeaveQueueLock(dir, func(q *weaveQueue) error {
		event.Run = q.NextID
		q.NextID++
		q.Root = root
		body := fmt.Sprintf("Independently review the latest submission for story %[1]s in bashy sprint show %[2]d. Report findings on the sprint. Run bashy sprint review-result %[2]d --story %[1]s --verdict approve or use --verdict request-changes. Do not edit the delivery.", event.Story, id) + event.Route.brief()
		q.Items = append(q.Items, &weaveItem{ID: event.Run, Title: "Review story " + event.Story, Body: body, State: "todo", Created: time.Now().UTC(), Judge: weaveJudgeNone})
		return nil
	}); err != nil {
		return err
	}
	return sprintAssignLaunchWorker(cmd, sprintAssignLaunch{Repo: root, Agent: event.Agent, Run: event.Run,
		beforeLaunch: func(it *weaveItem) error {
			if role, _ := deliverySeat(event.Agent); role != "" {
				return fmt.Errorf("the selected reviewer is now the %s; choose another reviewer", role)
			}
			if it.ID != event.Run || it.Instance == "" || it.LaunchSpec == nil || it.LaunchSpec.Agent != event.Agent {
				return fmt.Errorf("cannot verify review launch for %s", event.Agent)
			}
			event.Instance = it.Instance
			return sprintAssignRecord(cmd, id, "review-assign", event)
		},
	})
}
