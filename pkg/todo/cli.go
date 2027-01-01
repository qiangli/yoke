// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

package todo

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	corefleet "github.com/qiangli/yoke/pkg/core/fleet"
	"github.com/qiangli/yoke/pkg/ladder"
	"github.com/qiangli/yoke/pkg/policy/coord"
	"github.com/qiangli/yoke/pkg/role"

	"github.com/qiangli/coreutils/pkg/weavecli"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/issue"
	"github.com/qiangli/yoke/pkg/kb"
	"github.com/qiangli/yoke/pkg/ref"
)

// storeFunc resolves the store for the current scope, returning it and a short scope
// label so every command can print WHICH list it is acting on.
type storeFunc func() (*issue.Store, string, error)

// itemJSON wraps an issue for JSON output, computing the overdue and expired flags.
type itemJSON struct {
	*issue.Issue
	Ref     string `json:"ref"` // todo:<full id> — the canonical address (pkg/ref)
	Overdue bool   `json:"overdue"`
	Expired bool   `json:"expired,omitempty"`
}

// refOf is the item's canonical ref, full id.
func refOf(it *issue.Issue) string { return ref.Format(ref.Todo, it.ID) }

// shortRef is the ref at the listing's id width: `todo:<8-hex>`, which resolves
// git-style by prefix. The full id is in --json and in `todo show`.
func shortRef(id string) string {
	if id == "" || len(id) < 8 {
		return shortID(id) // "(no-id)" or the short id itself, unprefixed
	}
	return ref.Format(ref.Todo, shortID(id))
}

// listItem is one row of the `todo list` result envelope — a projection of an
// issue into the fields a list consumer needs, rather than the full issue
// record (which drags in register-only fields like kind/stage/refs/weave).
//
//	state    — the lifecycle vocabulary (todo|ready|assigned|doing|submitted|blocked|known|done|wontfix);
//	           this is the issue's Status under the name a list consumer reads.
//	scope    — the resolved scope label, repeated per row so an item stays
//	           self-describing once rows from several lists are merged.
//	age      — the human-readable duration the text view shows (3d, 5h, 12m);
//	created  — the machine timestamp behind it.
type listItem struct {
	FindingInfo
	ID         string     `json:"id"`
	Seq        int        `json:"seq,omitempty"`
	Title      string     `json:"title"`
	State      string     `json:"state"`
	Priority   string     `json:"priority,omitempty"`
	Kind       string     `json:"kind,omitempty"`
	Labels     []string   `json:"labels,omitempty"`
	Depends    []string   `json:"depends,omitempty"`
	Resources  []string   `json:"resources,omitempty"`
	Points     int        `json:"points,omitempty"`
	Scope      string     `json:"scope"`
	Created    time.Time  `json:"created"`
	Age        string     `json:"age"`
	Due        *time.Time `json:"due,omitempty"`
	Overdue    bool       `json:"overdue,omitempty"`
	Recurring  string     `json:"recurring,omitempty"`
	Assignee   string     `json:"assignee,omitempty"`
	Workaround string     `json:"workaround,omitempty"`
	Expires    string     `json:"expires,omitempty"`
	Expired    bool       `json:"expired,omitempty"`
	Closed     *time.Time `json:"closed,omitempty"`
	// The two Sprint 908 records: who prepared the story (ready) and who
	// handed it in for review (submitted), with when.
	PreparedBy  string     `json:"prepared_by,omitempty"`
	Prepared    *time.Time `json:"prepared,omitempty"`
	SubmittedBy string     `json:"submitted_by,omitempty"`
	Submitted   *time.Time `json:"submitted,omitempty"`

	// Sprint is the sprint card this item is a story of, or 0 when it is a
	// free-standing item. Emitted so a reader (the steward board, the web
	// console) can group stories under their card without re-reading every
	// item file — and never required, because todo does not depend on sprint.
	Sprint int64 `json:"sprint,omitempty"`
	// SprintID is the sprint's uuid — the identity that holds across hosts,
	// where Sprint is only the filer's local number.
	SprintID string `json:"sprint_id,omitempty"`
}

// FindingInfo carries the stop-rule inputs through todo list to the steward.
type FindingInfo struct {
	Feedback bool `json:"feedback,omitempty"`
	// Origin is how the item entered the tracker (for example feedback:SOURCE).
	Origin      string `json:"origin,omitempty"`
	Parent      string `json:"parent,omitempty"`
	Depth       int    `json:"depth,omitempty"`
	Triage      string `json:"triage,omitempty"`
	FixFailures int    `json:"fix_failures,omitempty"`
}

// listResult is the result object of the `todo list --json` envelope: the
// resolved scope/folder (which list this is — the same context the text header
// prints) and the projected rows. Wrapping items under result keeps the shape
// aligned with the other bashy verbs (weave list --json -> result.items).
type listResult struct {
	Scope  string     `json:"scope"`
	Folder string     `json:"folder"`
	Count  int        `json:"count"`
	Items  []listItem `json:"items"`
}

// toListItems projects the store's issues into list-envelope rows, stamping each
// with the resolved scope so a row is self-describing out of context. age is
// computed here (not stored) so it stays consistent with the text view.
func toListItems(items []*issue.Issue, scope string) []listItem {
	out := make([]listItem, 0, len(items))
	for _, it := range items {
		out = append(out, listItem{
			FindingInfo: FindingInfo{Feedback: strings.HasPrefix(it.Origin, "feedback:"), Origin: it.Origin, Parent: it.Parent, Depth: it.Depth, Triage: it.Triage, FixFailures: it.FixFailures},

			ID:          it.ID,
			Seq:         it.Seq,
			Title:       it.Title,
			State:       it.Status,
			Priority:    it.Priority,
			Kind:        it.Kind,
			Labels:      it.Labels,
			Depends:     it.Depends,
			Resources:   it.Resources,
			Points:      it.Points,
			Scope:       scope,
			Created:     it.Created,
			Age:         age(it.Created),
			PreparedBy:  it.PreparedBy,
			Prepared:    it.Prepared,
			SubmittedBy: it.SubmittedBy,
			Submitted:   it.Submitted,
			Due:         it.Due,
			Overdue:     IsOverdue(it),
			Recurring:   it.Recurring,
			Assignee:    it.Assignee,
			Workaround:  it.Workaround,
			Expires:     it.Expires,
			Expired:     IsExpired(it),
			Closed:      it.Closed,
			Sprint:      it.Sprint,
			SprintID:    it.SprintID,
		})
	}
	return out
}

// NewTodoCmd builds `bashy todo` — the task list over one item model. The scope is
// AUTO-DETECTED so an agent can just `bashy todo add …` and it lands correctly:
//
//	default   inside a git repo → THAT repo's docs/todo/ (committed); otherwise your
//	          personal host list (~/.bashy/todo/<owner>/)
//	--user    force the personal list even inside a repo
//	--repo    force the repo list (error if not in a git repo)
//	--dir P   point the list at any base directory P
//
// Every command prints a one-line header with the resolved folder, so there is never
// any doubt about which list you are on.
func NewTodoCmd() *cobra.Command {
	var baseDir, appName string
	var forceRepo, forceUser bool
	root := &cobra.Command{
		Use:   "todo",
		Short: "the task list — auto: repo docs/todo/ if in a git repo, else your host list",
		Long: "todo tracks work as simple items (todo -> doing -> done, or blocked). The SCOPE is\n" +
			"auto-detected from where you are, so no flag is needed for the common case:\n\n" +
			"  in a git repo    → THAT repo's docs/todo/ (committed, travels with the clone) —\n" +
			"                     the structured replacement for an ad-hoc TODO.md.\n" +
			"  not in a repo    → your personal host list (~/.bashy/todo/<owner>/, not committed).\n\n" +
			"Overrides: --base-dir <root> shows ANOTHER project's list (<root>/docs/todo/) —\n" +
			"so one agent can travel between repos in a single session; --user forces the\n" +
			"personal list even inside a repo; --repo forces the repo list. Every command prints\n" +
			"a header showing the resolved folder, so which list you are on is never in doubt.\n\n" +
			"Relation to the other trackers: `bashy sprint` is a TIME-BOX (a window grouping\n" +
			"items); a sprint story is a repo todo filed with `todo add --sprint N`;\n" +
			"`bashy weave` is the execution queue (`weave add --from-todo` seeds a run).",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	// Mounted under `bashy`, so cobra's generated `completion` verb documents a
	// `todo` binary that does not exist.
	root.CompletionOptions.DisableDefaultCmd = true
	root.PersistentFlags().BoolVar(&forceRepo, "repo", false, "force THIS repo's committed list (docs/todo/); error if not in a git repo")
	root.PersistentFlags().BoolVar(&forceUser, "user", false, "force your personal host list (~/.bashy/todo/<owner>/), even inside a repo")
	root.PersistentFlags().StringVar(&baseDir, "base-dir", "", "show the list of ANOTHER project root (<root>/docs/todo/) — travel repos without cd")
	root.PersistentFlags().StringVar(&appName, "app", "", "the issue list of a shaped app (<bashy home>/shape/APP/docs/todo/): where its issue detectors file and its triage seat reads")

	sf := func() (*issue.Store, string, error) {
		dir := baseDir
		if appName != "" {
			if baseDir != "" || forceRepo || forceUser {
				return nil, "", fmt.Errorf("todo: --app selects one app's issue list; drop --base-dir, --repo and --user, or drop --app")
			}
			if strings.ContainsAny(appName, `/\`) || appName == "." || appName == ".." {
				return nil, "", fmt.Errorf("todo: --app must be one app name, got %q", appName)
			}
			dir = AppRoot("", appName)
		}
		st, label, err := ResolveStore(DefaultOwner, forceRepo, forceUser, dir)
		if err != nil {
			return nil, "", err
		}
		// Assign stable running numbers to any legacy items, once, so every command
		// (list, show 3, done 3, …) sees consistent handles. Best-effort.
		_ = EnsureSeq(st)
		return st, label, nil
	}

	root.AddCommand(
		newAddCmd(sf),
		newListCmd(sf),
		newShowCmd(sf),
		newStatusCmd(sf),
		newWaitCmd(sf),
		newDoneCmd(sf),
		newStartCmd(sf),
		newPrepareCmd(sf),
		newEditCmd(sf),
		newRmCmd(sf),
		newWordsCmd(sf, "kinds", "the kind words in use, most used first — read this before inventing a new one", issue.KindsInUse),
		newWordsCmd(sf, "labels", "the label words in use, most used first — read this before inventing a new one", issue.LabelsInUse),
	)
	return root
}

// filterClassified keeps the items matching a kind word and/or carrying EVERY
// given label. Words are normalised the same way they were filed, so
// `--kind Bug` finds `bug`.
func filterClassified(items []*issue.Issue, kind string, labels []string) ([]*issue.Issue, error) {
	if kind == "" && len(labels) == 0 {
		return items, nil
	}
	var err error
	if kind != "" {
		if kind, err = issue.NormalizeWord(kind); err != nil {
			return nil, fmt.Errorf("--kind: %w", err)
		}
	}
	want, err := issue.NormalizeWords(labels)
	if err != nil {
		return nil, fmt.Errorf("--label: %w", err)
	}
	var out []*issue.Issue
	for _, it := range items {
		if kind != "" && it.Kind != kind {
			continue
		}
		ok := true
		for _, l := range want {
			if !slices.Contains(it.Labels, l) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, it)
		}
	}
	return out, nil
}

// newWordsCmd is `todo kinds` / `todo labels`: the discovery half of an open
// vocabulary. There is no whitelist to consult, so this is what a writer
// reads to pick the spelling already in use — and where a lone typo shows
// up as a 1-count word beside the real one, to be fixed with `todo edit`.
func newWordsCmd(sf storeFunc, name, short string, pick func([]*issue.Issue) []issue.WordCount) *cobra.Command {
	var jsonOut, all bool
	cmd := &cobra.Command{
		Use:   name,
		Short: short,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			st, scope, err := sf()
			if err != nil {
				return err
			}
			items, err := List(st, "")
			if err != nil {
				return err
			}
			if !all {
				items = slices.DeleteFunc(items, func(it *issue.Issue) bool { return IsClosed(it.Status) })
			}
			words := pick(items)
			if jsonOut {
				return emitJSON(cmd, map[string]any{"scope": scope, "folder": folder(st), name: words})
			}
			fmt.Fprintln(cmd.OutOrStdout(), header(scope, st))
			if len(words) == 0 {
				fmt.Fprintf(cmd.OutOrStdout(), "no %s in use\n", name)
				return nil
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			for _, wc := range words {
				fmt.Fprintf(w, "%d\t%s\n", wc.Count, wc.Word)
			}
			return w.Flush()
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "count done items too")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "machine-readable output")
	return cmd
}

// folder is the resolved on-disk directory of a store (where the item files live).
func folder(st *issue.Store) string { return filepath.Join(st.Root, st.Sub) }

// header is the "which list am I on" line printed before command output. scope is the
// label ResolveStore returns ("repo <root>" | "user <owner>" | "dir <path>"); the
// folder makes the exact location unambiguous.
func header(scope string, st *issue.Store) string {
	word := scope
	if i := strings.IndexByte(scope, ' '); i > 0 {
		word = scope[:i]
	}
	return fmt.Sprintf("todo [%s] %s", word, folder(st))
}

func emitJSON(cmd *cobra.Command, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	fmt.Fprintln(cmd.OutOrStdout(), string(b))
	return nil
}

// noteArg resolves --note the way `skill add -` and `agent add -` resolve a
// source: "-" is stdin, anything else is the literal body. Sprint 178 filed a
// story whose body was the single character "-".
func noteArg(cmd *cobra.Command, note string) (string, error) {
	if note != "-" {
		return note, nil
	}
	data, err := io.ReadAll(cmd.InOrStdin())
	if err != nil {
		return "", fmt.Errorf("--note -: %w", err)
	}
	return string(data), nil
}

// parseSprintSelector resolves explicit selection without creating a sprint.
func parseSprintSelector(selector string, allowUnlink bool) (int64, error) {
	if selector == "last" {
		if DefaultSprint == nil {
			return 0, fmt.Errorf("--sprint last requires a sprint-aware host such as bashy")
		}
		return DefaultSprint()
	}
	n, err := strconv.ParseInt(selector, 10, 64)
	if err != nil || n < 0 || (n == 0 && !allowUnlink) {
		if allowUnlink {
			return 0, fmt.Errorf("--sprint must be zero (unlink), a positive sprint number, or last")
		}
		return 0, fmt.Errorf("--sprint must be a positive sprint number or last")
	}
	return n, nil
}

// PriorityHelp defines the priority levels for todo flags and triage.
const PriorityHelp = "p0 interrupt current work; p1 next, in this or the next sprint; p2 scheduled backlog; p3 parked until it recurs"

func newAddCmd(sf storeFunc) *cobra.Command {
	var priority, note, kind, status, reporter, origin, customID, parent string
	var workaround, expiresStr string
	var labels []string
	var dueStr, recurring, assignee string
	var sprintSelector string
	var jsonOut bool
	var noSprint bool
	cmd := &cobra.Command{
		Use:   "add <title>",
		Short: "add a task to the list",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, storeScope, err := sf()
			if err != nil {
				return err
			}
			if noSprint && cmd.Flags().Changed("sprint") {
				return fmt.Errorf("--no-sprint and --sprint cannot be combined")
			}
			due, err := parseDue(dueStr)
			if err != nil {
				return err
			}
			expires, err := ParseExpires(expiresStr)
			if err != nil {
				return err
			}
			if status != "" {
				if !ValidStatus(status) {
					return fmt.Errorf("unknown status %q (want one of: %s)", status, strings.Join(statuses, ", "))
				}
				if status == StatusReady || status == StatusSubmitted {
					return fmt.Errorf("a new story starts as todo; %s has its own verb — file it, then `bashy todo prepare <id>` (ready) or `bashy sprint submit <sprint> <id> -m \"<evidence>\"` (submitted)", status)
				}
				if status == StatusAssigned && strings.TrimSpace(assignee) == "" {
					return fmt.Errorf("todo: assigned status requires an owner (assignee) — pass --owner NAME from `bashy agent list`")
				}
			}
			if note, err = noteArg(cmd, note); err != nil {
				return err
			}
			// Classify BEFORE filing so a malformed word is refused with nothing
			// written; Add itself files `task`, the default kind.
			kind, err = issue.NormalizeWord(kind)
			if err != nil {
				return fmt.Errorf("--kind: %w", err)
			}
			labels, err = issue.NormalizeWords(labels)
			if err != nil {
				return fmt.Errorf("--label: %w", err)
			}
			reporter = strings.TrimSpace(reporter)
			if origin != "" {
				origin, err = issue.NormalizeWord(origin)
				if err != nil {
					return fmt.Errorf("--origin: %w", err)
				}
			}
			if customID != "" {
				customID, err = issue.NormalizeWord(customID)
				if err != nil {
					return fmt.Errorf("--id: %w", err)
				}
				existing, err := st.List()
				if err != nil {
					return err
				}
				for _, it := range existing {
					if it.ID == customID {
						return fmt.Errorf("todo %s already exists", customID)
					}
				}
			}
			selected := int64(0)
			if cmd.Flags().Changed("sprint") {
				selected, err = parseSprintSelector(sprintSelector, false)
				if err != nil {
					return err
				}
			}
			if err := ValidateCadence(recurring); err != nil {
				return err
			}
			canonical, err := canonicalAssignee(assignee)
			if err != nil {
				return err
			}
			if !cmd.Flags().Changed("sprint") && !noSprint && strings.HasPrefix(storeScope, "repo ") && DefaultSprint != nil {
				if selected, err = DefaultSprint(); err != nil {
					return err
				}
			}
			if status == StatusDone && selected != 0 {
				return fmt.Errorf("sprint story cannot be created as done through generic todo; accept via `bashy sprint accept %d <id>`", selected)
			}
			var skippedSprint int64
			if selected != 0 && PrepareSprint != nil {
				if err := PrepareSprint(st, selected); err != nil {
					if cmd.Flags().Changed("sprint") || !errors.Is(err, ErrSupervisedSprintRunning) {
						return err
					}
					skippedSprint, selected = selected, 0
				}
			}
			depth := 0
			if parent != "" {
				p, err := ResolveRef(st, strings.TrimPrefix(parent, "todo:"))
				if err != nil {
					return fmt.Errorf("parent: %w; choose a parent from bashy todo list", err)
				}
				parent = p.ID
				reporter, err = bus.ResolveAuthoredActor(reporter)
				if err != nil {
					return err
				}
				// A person may link a backlog item too. Only an agent's finding enters triage.
				if _, kind, _ := bus.ResolveSendTarget(reporter); kind == bus.TargetAgent || kind == bus.TargetInstance {
					depth = p.Depth + 1
				}
			}
			if selected != 0 && canonical != "" && CheckSprintAssignment != nil {
				if err := CheckSprintAssignment(selected, "", canonical); err != nil {
					return err
				}
			}
			it, err := addPrepared(st, strings.Join(args, " "), note, priority, due, recurring, assignee, func(it *issue.Issue) {
				if customID != "" {
					it.ID = customID
				}
				if selected != 0 {
					LinkSprint(it, selected)
				}
				if status != "" {
					it.Status = status
					if IsClosed(status) {
						now := time.Now().UTC()
						it.Closed = &now
					}
				}
				it.Workaround = workaround
				it.Expires = expires
				it.Kind = kind
				it.Labels = labels
				it.Parent, it.Depth = parent, depth
				it.Reporter = reporter
				if by := bus.CurrentGatewayRecord().String(); by != "" {
					it.Reporter = by
				}
				it.Origin = origin
			})
			if err != nil {
				return err
			}
			if skippedSprint != 0 {
				fmt.Fprintf(cmd.ErrOrStderr(), "Filed without a sprint because supervised sprint #%d is running.\n", skippedSprint)
			}
			if parent != "" {
				app, _ := cmd.Flags().GetString("app")
				if err := issue.RouteFinding(cmd.Context(), st, it, app); err != nil {
					return fmt.Errorf("saved todo %s but triage failed: %w; inspect bashy todo show %s", it.ID, err, it.ID)
				}
			}
			var notice AssignmentNotice
			if it.Assignee != "" {
				notice = notifyAssignee("todo", it)
			}
			if jsonOut {
				out := map[string]any{"id": it.ID, "status": it.Status, "title": it.Title, "sprint": it.Sprint, "kind": it.Kind}
				if it.SprintID != "" {
					out["sprint_id"] = it.SprintID
				}
				if len(it.Labels) > 0 {
					out["labels"] = it.Labels
				}
				if it.Reporter != "" {
					out["reporter"] = it.Reporter
				}
				if it.Origin != "" {
					out["origin"] = it.Origin
				}
				if it.Workaround != "" {
					out["workaround"] = it.Workaround
				}
				if it.Expires != "" {
					out["expires"] = it.Expires
				}
				if notice.Assignee != "" {
					out["assignee_notified"] = notice.Notified
					if !notice.Notified {
						out["assignee_reason"] = notice.Reason
					}
				}
				return emitJSON(cmd, out)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "added %s [%s] — %s\n", it.ID[:8], it.Status, it.Title)
			if it.Sprint != 0 {
				fmt.Fprintf(cmd.OutOrStdout(), "sprint: #%d %s\n", it.Sprint, it.SprintTitle)
			}
			printAssignmentNotice(cmd, notice)
			return nil
		},
	}
	cmd.Flags().StringVar(&priority, "priority", "", PriorityHelp)
	cmd.Flags().StringVar(&status, "status", "", "initial status (default todo, or assigned with --owner; e.g. known)")
	cmd.Flags().StringVar(&workaround, "workaround", "", "bounded workaround for a known issue")
	cmd.Flags().StringVar(&expiresStr, "expires", "", "expiry for a known issue (YYYY-MM-DD, RFC3339, or +Nd/+Nh)")
	cmd.Flags().StringVar(&kind, "kind", issue.KindTask, issue.KindHelp)
	cmd.Flags().StringArrayVar(&labels, "label", nil, issue.LabelHelp)
	cmd.Flags().StringVar(&parent, "parent", "", "parent todo ID in this list (agent findings use --no-sprint for triage)")
	cmd.Flags().StringVar(&reporter, "reporter", "", "who filed the item")
	cmd.Flags().StringVar(&origin, "origin", "", "`word` — how the item entered the tracker (e.g. feed)")
	cmd.Flags().StringVar(&customID, "id", "", "optional stable item id (default: random 12-hex id)")
	cmd.Flags().StringVar(&note, "note", "", "task body/details (- reads stdin); this item's own facts — a reusable procedure belongs in a kb runbook, cited as [[kb:<slug>]]")
	cmd.Flags().StringVar(&dueStr, "due", "", "deadline (e.g. 2026-07-20, +3d)")
	cmd.Flags().StringVar(&recurring, "recurring", "", "cadence (default=driven by `sprint advance`; or daily, weekly, 24h, cron)")
	// ONE FLAG, DOMAIN TITLES: an item's --owner is its ASSIGNEE.
	role.AttachOwner(cmd.Flags(), &assignee, role.Assignee,
		"who is working the item (notified over bashy notify; see bashy inbox)")
	cmd.Flags().StringVar(&sprintSelector, "sprint", "", "sprint number or last (repository default: most recently created sprint)")
	cmd.Flags().BoolVar(&noSprint, "no-sprint", false, "create a standalone todo instead of a sprint story")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "machine-readable output")
	return cmd
}

func newListCmd(sf storeFunc) *cobra.Command {
	var status, kind string
	var labels []string
	var jsonOut, all, knownOnly, reverse bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "list tasks (priority first — p0 before p1 …; ties by number #1 first; --reverse flips; open by default, --known lists known issues, --all includes all)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			st, scope, err := sf()
			if err != nil {
				return err
			}
			if knownOnly {
				if all {
					return fmt.Errorf("--known and --all cannot be combined")
				}
				if status != "" && status != StatusKnown {
					return fmt.Errorf("--known and --status cannot be combined")
				}
				status = StatusKnown
			}
			items, err := List(st, status)
			if err != nil {
				return err
			}
			if status == "" && !all {
				var open []*issue.Issue
				for _, it := range items {
					if IsOpen(it.Status) {
						open = append(open, it)
					}
				}
				items = open
			}
			if items, err = filterClassified(items, kind, labels); err != nil {
				return err
			}
			if reverse {
				slices.Reverse(items)
			}
			if jsonOut {
				// Machine-readable envelope — same versioned shape the other bashy
				// verbs use (schema_version + command + status + result.items), via
				// the shared weavecli emitter so schema_version stays pinned to the
				// one constant every verb agrees on. Text output below is unchanged.
				res := listResult{
					Scope:  scope,
					Folder: folder(st),
					Count:  len(items),
					Items:  toListItems(items, scope),
				}
				weavecli.EmitOK(cmd.OutOrStdout(), weavecli.OutputJSON, "todo list", res)
				return nil
			}
			// The header names WHICH list — auto-detected scope + exact folder — so
			// there is never confusion about where these tasks live.
			fmt.Fprintln(cmd.OutOrStdout(), header(scope, st))
			// A committed list is shared through git; say how fresh this
			// host's copy is, and what to run when it is behind.
			if strings.HasPrefix(scope, "repo") {
				if fresh := RepoFreshness(st.Root); fresh != "" {
					fmt.Fprintln(cmd.OutOrStdout(), fresh)
				}
			}
			if len(items) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "no tasks (bashy todo add \"...\")")
				return nil
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			// #  is the stable running number — the short handle for `todo show 3`,
			// `todo done 3`, etc. ID stays for scripts / cross-tool references.
			hasAssignee, hasKind, hasExpires := false, false, false
			for _, it := range items {
				if it.Assignee != "" {
					hasAssignee = true
				}
				// The KIND column appears once any item is classified beyond the
				// default, so an all-`task` list stays as narrow as before.
				if it.Kind != "" && it.Kind != issue.KindTask {
					hasKind = true
				}
				if it.Expires != "" || it.Status == StatusKnown {
					hasExpires = true
				}
			}
			headerStr := "#\tREF\tSTATUS\tPRIO"
			if hasKind {
				headerStr += "\tKIND"
			}
			headerStr += "\tAGE\tDUE"
			if hasExpires {
				headerStr += "\tEXPIRES"
			}
			if hasAssignee {
				headerStr += "\tASSIGNEE"
			}
			headerStr += "\tTITLE"
			fmt.Fprintln(w, headerStr)
			for _, it := range items {
				dueStr := "-"
				if it.Due != nil {
					dueStr = it.Due.Format("2006-01-02")
					if IsOverdue(it) {
						dueStr += " (OVERDUE)"
					}
				}
				row := fmt.Sprintf("%d\t%s\t%s\t%s", it.Seq, shortRef(it.ID), it.Status, dash(it.Priority))
				if hasKind {
					row += fmt.Sprintf("\t%s", dash(it.Kind))
				}
				row += fmt.Sprintf("\t%s\t%s", age(it.Created), dueStr)
				if hasExpires {
					expStr := dash(it.Expires)
					if IsExpired(it) {
						expStr += " (EXPIRED)"
					}
					row += fmt.Sprintf("\t%s", expStr)
				}
				if hasAssignee {
					row += fmt.Sprintf("\t%s", dash(it.Assignee))
				}
				row += fmt.Sprintf("\t%s\n", trunc(it.Title, 60))
				fmt.Fprint(w, row)
			}
			return w.Flush()
		},
	}
	cmd.Flags().StringVar(&status, "status", "", "filter by status (todo|assigned|doing|blocked|known|done|wontfix)")
	cmd.Flags().BoolVar(&knownOnly, "known", false, "list known issues (shorthand for --status known)")
	cmd.Flags().StringVar(&kind, "kind", "", "`word` — only items of this kind (todo kinds lists the words in use)")
	cmd.Flags().StringArrayVar(&labels, "label", nil, "`word` — only items carrying every given label; repeatable or comma-separated (todo labels lists the words in use)")
	cmd.Flags().BoolVar(&all, "all", false, "include known and closed tasks")
	cmd.Flags().BoolVar(&reverse, "reverse", false, "reverse the order (default is priority first, then #1 first)")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "machine-readable output")
	return cmd
}

func newShowCmd(sf storeFunc) *cobra.Command {
	var jsonOut, links bool
	cmd := &cobra.Command{
		Use:   "show <id|prefix>",
		Short: "show one task",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, _, err := sf()
			if err != nil {
				return err
			}
			it, err := ResolveRef(st, args[0])
			if err != nil {
				return err
			}
			if jsonOut {
				if links {
					out, in := resolveLinks(st, it)
					return emitJSON(cmd, struct {
						*issue.Issue
						Ref      string    `json:"ref"`
						Overdue  bool      `json:"overdue"`
						Expired  bool      `json:"expired,omitempty"`
						Outbound []linkRef `json:"outbound"`
						Inbound  []linkRef `json:"inbound"`
					}{Issue: it, Ref: refOf(it), Overdue: IsOverdue(it), Expired: IsExpired(it), Outbound: out, Inbound: in})
				}
				return emitJSON(cmd, itemJSON{Issue: it, Ref: refOf(it), Overdue: IsOverdue(it), Expired: IsExpired(it)})
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "#%d  %s  %s\n\n", it.Seq, refOf(it), it.Title)
			fmt.Fprintf(w, "  status    %s\n", it.Status)
			if it.Prepared != nil {
				stale := ""
				if ReadyStale(it) {
					stale = " — text changed since; needs another look"
				}
				fmt.Fprintf(w, "  prepared  %s by %s%s\n", it.Prepared.Format(time.RFC3339), it.PreparedBy, stale)
			}
			if it.Submitted != nil {
				fmt.Fprintf(w, "  submitted %s by %s\n", it.Submitted.Format(time.RFC3339), it.SubmittedBy)
			}
			if it.Priority != "" {
				fmt.Fprintf(w, "  priority  %s\n", it.Priority)
			}
			fmt.Fprintf(w, "  created   %s\n", it.Created.Format(time.RFC3339))
			if it.Closed != nil {
				fmt.Fprintf(w, "  done      %s\n", it.Closed.Format(time.RFC3339))
			}
			if it.Due != nil {
				dueLine := it.Due.Format(time.RFC3339)
				if IsOverdue(it) {
					dueLine += " (OVERDUE)"
				}
				fmt.Fprintf(w, "  due       %s\n", dueLine)
			}
			if it.Workaround != "" {
				fmt.Fprintf(w, "  workaround %s\n", it.Workaround)
			}
			if it.Expires != "" {
				expLine := it.Expires
				if IsExpired(it) {
					expLine += " (EXPIRED)"
				}
				fmt.Fprintf(w, "  expires   %s\n", expLine)
			}
			if len(it.Depends) > 0 {
				fmt.Fprintf(w, "  depends   %s\n", strings.Join(it.Depends, ", "))
			}
			if len(it.Resources) > 0 {
				fmt.Fprintf(w, "  resources %s\n", strings.Join(it.Resources, ", "))
			}
			if it.Points != 0 {
				fmt.Fprintf(w, "  points    %d\n", it.Points)
			}
			if it.Recurring != "" {
				fmt.Fprintf(w, "  recurring %s\n", it.Recurring)
			}
			if it.Assignee != "" {
				fmt.Fprintf(w, "  assignee  %s\n", it.Assignee)
			}
			if it.Parent != "" {
				fmt.Fprintf(w, "  parent    todo:%s (depth %d)\n", it.Parent, it.Depth)
			}
			if it.Reporter != "" {
				fmt.Fprintf(w, "  reporter  %s\n", it.Reporter)
			}
			if it.Origin != "" {
				fmt.Fprintf(w, "  origin    %s\n", it.Origin)
			}
			if it.Sprint != 0 {
				if it.SprintID != "" {
					fmt.Fprintf(w, "  sprint    #%d · %s\n", it.Sprint, it.SprintID)
				} else {
					fmt.Fprintf(w, "  sprint    #%d\n", it.Sprint)
				}
			}
			if it.Weave != 0 {
				if IsClosed(it.Status) {
					fmt.Fprintf(w, "  weave     #%d\n", it.Weave)
				} else {
					fmt.Fprintf(w, "  weave     #%d (in flight)\n", it.Weave)
				}
			}
			if body := strings.TrimSpace(it.Body); body != "" {
				fmt.Fprintf(w, "\n%s\n", body)
			}
			if links {
				out, in := resolveLinks(st, it)
				printLinks(w, out, in)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&jsonOut, "json", false, "machine-readable output")
	cmd.Flags().BoolVar(&links, "links", false, "resolve the body's links at read time: outbound citations + inbound backlinks (kb pages and todos)")
	return cmd
}

// linkRef is one resolved (or dangling) link on the todo show --links surface.
type linkRef struct {
	Ref    string `json:"ref"`              // <kind>:<id> — any ref vocabulary kind (pkg/ref)
	Seq    int    `json:"seq,omitempty"`    // a kb target's ring-local seq (kb:<seq>), when resolved and minted
	Title  string `json:"title,omitempty"`  // the target's title, when resolved
	Type   string `json:"type,omitempty"`   // a kb target's page type (runbook, lesson, …); empty for todos
	Status string `json:"status,omitempty"` // "resolved" | "dangling" | "external" | "unknown"
}

// resolveLinks computes an item's outbound links and inbound backlinks through
// the SAME resolver kb uses (pkg/kb is the one home of the parser; todo calls it
// read-only). The graph is this repo's kb pages plus its todo/issue records.
func resolveLinks(st *issue.Store, it *issue.Issue) (outbound, inbound []linkRef) {
	var nodes []kb.LinkNode
	if pages, err := kb.Open(filepath.Join(st.Root, kb.RepoSub)).List(); err == nil {
		nodes = append(nodes, kb.KBNodes(pages)...)
	}
	if items, err := st.List(); err == nil {
		for _, x := range items {
			nodes = append(nodes, kb.TodoNode(x.ID, x.Title, x.Body))
		}
	}
	self := kb.TodoNode(it.ID, it.Title, it.Body)

	for _, l := range kb.ParseLinks(self.Body) {
		if n, ok := kb.ResolveLink(l, nodes); ok && n.Ref() != self.Ref() {
			outbound = append(outbound, linkRef{Ref: n.Ref(), Seq: n.Seq, Title: n.Title, Type: n.Type, Status: "resolved"})
		} else {
			// external (a kind another store owns), unknown (a scheme outside
			// the vocabulary), or dangling (a kb/todo target that is not here).
			outbound = append(outbound, linkRef{Ref: l.Ref(), Status: l.Status()})
		}
	}
	for _, n := range kb.Backlinks(self, nodes) {
		inbound = append(inbound, linkRef{Ref: n.Ref(), Title: n.Title, Type: n.Type, Status: "resolved"})
	}
	return outbound, inbound
}

func printLinks(w io.Writer, outbound, inbound []linkRef) {
	fmt.Fprintf(w, "\n  outbound (%d)\n", len(outbound))
	for _, l := range outbound {
		fmt.Fprintf(w, "    -> %s  %s  %s\n", l.Ref, dash(l.Title), l.Status)
	}
	fmt.Fprintf(w, "  inbound (%d)\n", len(inbound))
	for _, l := range inbound {
		fmt.Fprintf(w, "    <- %s  %s\n", l.Ref, dash(l.Title))
	}
}

func newStatusCmd(sf storeFunc) *cobra.Command {
	var workaround, expiresStr, reason string
	cmd := &cobra.Command{
		Use:   "status <id|prefix> <todo|assigned|doing|blocked|known|done|wontfix>",
		Long:  "update a task's status. ready is set by `todo prepare` and submitted by `sprint submit`, each with its record.",
		Short: "update a task's status",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			// A won't-fix is a decision, and a decision without its reason reads
			// the same as an item nobody explained. The reason is what tells a
			// deferral from a refusal, and what a later reader needs before
			// reopening it. It goes in the item's notes: no new field.
			reason = strings.Join(strings.Fields(reason), " ")
			if args[1] == StatusWontfix && reason == "" {
				return fmt.Errorf("todo: wontfix needs a reason; fix: bashy todo status %s wontfix --reason \"why it will not be done, or until when it is deferred\"", args[0])
			}
			if args[1] != StatusWontfix && cmd.Flags().Changed("reason") {
				return fmt.Errorf("todo: --reason is for wontfix; fix: bashy todo status %s %s", args[0], args[1])
			}
			st, _, err := sf()
			if err != nil {
				return err
			}
			var expires string
			if cmd.Flags().Changed("expires") {
				expires, err = ParseExpires(expiresStr)
				if err != nil {
					return err
				}
			}
			it, err := SetStatusWith(st, args[0], args[1], func(it *issue.Issue) {
				if cmd.Flags().Changed("workaround") {
					it.Workaround = workaround
				}
				if cmd.Flags().Changed("expires") {
					it.Expires = expires
				}
				if reason != "" {
					it.Body = strings.TrimRight(it.Body, "\n")
					if it.Body != "" {
						it.Body += "\n\n"
					}
					it.Body += fmt.Sprintf("Won't fix (%s, %s): %s\n", coord.Self().Name, time.Now().UTC().Format("2006-01-02"), reason)
				}
			})
			if err != nil {
				return err
			}
			recordStatusEvent(it)
			fmt.Fprintf(cmd.OutOrStdout(), "%s -> %s — %s\n", it.ID[:8], it.Status, it.Title)
			if it.Status == StatusDone {
				offerKBConfirmForStory(cmd, st.Root, it)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&workaround, "workaround", "", "bounded workaround for a known issue")
	cmd.Flags().StringVar(&expiresStr, "expires", "", "expiry for a known issue (YYYY-MM-DD, RFC3339, or +Nd/+Nh)")
	cmd.Flags().StringVar(&reason, "reason", "", "why a wontfix item will not be done, or until when it is deferred (required for wontfix; kept in the item's notes)")
	return cmd
}

func newDoneCmd(sf storeFunc) *cobra.Command {
	return &cobra.Command{
		Use:   "done <id|prefix>",
		Short: "mark a task done (alias for status done)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, _, err := sf()
			if err != nil {
				return err
			}
			it, err := SetStatus(st, args[0], StatusDone)
			if err != nil {
				return err
			}
			recordStatusEvent(it)
			fmt.Fprintf(cmd.OutOrStdout(), "done %s — %s\n", it.ID[:8], it.Title)
			if it.Status == StatusDone {
				offerKBConfirmForStory(cmd, st.Root, it)
			}
			return nil
		},
	}
}

func offerKBConfirmForStory(cmd *cobra.Command, repoRoot string, it *issue.Issue) {
	if it == nil {
		return
	}
	in := cmd.InOrStdin()
	kb.OfferStoryConfirm(kb.StoryConfirmOptions{
		StoryID:     it.ID,
		Since:       it.Created,
		RepoDir:     repoRoot,
		Interactive: kb.IsInteractiveInput(in),
		In:          in,
		Out:         cmd.OutOrStdout(),
		Err:         cmd.ErrOrStderr(),
	})
}

func newStartCmd(sf storeFunc) *cobra.Command {
	return &cobra.Command{
		Use:   "start <id|prefix>",
		Short: "mark a task in progress (alias for status doing)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, _, err := sf()
			if err != nil {
				return err
			}
			it, err := SetStatus(st, args[0], StatusDoing)
			if err != nil {
				return err
			}
			recordStatusEvent(it)
			fmt.Fprintf(cmd.OutOrStdout(), "doing %s — %s\n", it.ID[:8], it.Title)
			return nil
		},
	}
}

// Resolve dependencies to stable IDs. Only a path back to this item can
// introduce a cycle, so unrelated stories never block an edit.
func storyDependencies(st *issue.Store, id string, refs []string) ([]string, error) {
	var deps []string
	var pending []string
	for _, ref := range refs {
		dep, err := ResolveRef(st, strings.TrimPrefix(strings.TrimSpace(ref), "todo:"))
		if err != nil {
			return nil, fmt.Errorf("--depends: %w", err)
		}
		if !slices.Contains(deps, dep.ID) {
			deps = append(deps, dep.ID)
			pending = append(pending, dep.Depends...)
		}
	}
	cycle := fmt.Errorf("dependency cycle at %s: remove the circular reference from --depends", id)
	if slices.Contains(deps, id) {
		return nil, cycle
	}
	if len(pending) == 0 {
		return deps, nil
	}
	items, err := st.List()
	if err != nil {
		return nil, err
	}
	edges := map[string][]string{}
	for _, it := range items {
		edges[it.ID] = it.Depends
	}
	for len(pending) > 0 {
		next := pending[0]
		if next == id {
			return nil, cycle
		}
		pending = append(pending[1:], edges[next]...)
		delete(edges, next)
	}
	return deps, nil
}

func newEditCmd(sf storeFunc) *cobra.Command {
	var depends, resources []string
	var points int
	var title, priority, note, kind string
	var workaround, expiresStr string
	var labels, unlabels []string
	var dueStr, recurring, assignee string
	var sprintSelector string
	cmd := &cobra.Command{
		Use:   "edit <id|prefix>",
		Short: "modify a task or its scheduling constraints",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, _, err := sf()
			if err != nil {
				return err
			}
			it, err := ResolveRef(st, args[0])
			if err != nil {
				return err
			}
			previous := *it
			if cmd.Flags().Changed("depends") {
				if it.Depends, err = storyDependencies(st, it.ID, depends); err != nil {
					return err
				}
			}
			if cmd.Flags().Changed("resources") {
				it.Resources = nil
				for _, raw := range resources {
					name := strings.TrimSpace(raw)
					if corefleet.ValidName(name) != nil || strings.ContainsAny(name, " \t\r\n") {
						return fmt.Errorf("--resources: invalid resource name %q", name)
					}
					if !slices.Contains(it.Resources, name) {
						it.Resources = append(it.Resources, name)
					}
				}
			}
			if cmd.Flags().Changed("points") {
				if IsClosed(it.Status) || it.Closed != nil {
					return fmt.Errorf("--points: cannot resize a closed story")
				}
				if points != 0 && !ladder.ValidPoints(ladder.Points(points)) {
					return fmt.Errorf("--points: want 1,2,3,5,8 or 0 to clear")
				}
				it.Points = points
			}
			if title != "" {
				it.Title = title
			}
			if cmd.Flags().Changed("priority") {
				it.Priority = priority
			}
			if cmd.Flags().Changed("kind") {
				if it.Kind, err = issue.NormalizeWord(kind); err != nil {
					return fmt.Errorf("--kind: %w", err)
				}
			}
			if len(labels) > 0 {
				add, err := issue.NormalizeWords(labels)
				if err != nil {
					return fmt.Errorf("--label: %w", err)
				}
				issue.AddLabels(it, add)
			}
			if len(unlabels) > 0 {
				rm, err := issue.NormalizeWords(unlabels)
				if err != nil {
					return fmt.Errorf("--unlabel: %w", err)
				}
				issue.RemoveLabels(it, rm)
			}
			if cmd.Flags().Changed("note") {
				if it.Body, err = noteArg(cmd, note); err != nil {
					return err
				}
			}
			if cmd.Flags().Changed("due") {
				due, err := parseDue(dueStr)
				if err != nil {
					return err
				}
				it.Due = due
			}
			if cmd.Flags().Changed("workaround") {
				it.Workaround = workaround
			}
			if cmd.Flags().Changed("expires") {
				expires, err := ParseExpires(expiresStr)
				if err != nil {
					return err
				}
				it.Expires = expires
			}
			if cmd.Flags().Changed("recurring") {
				if err := ValidateCadence(recurring); err != nil {
					return err
				}
				it.Recurring = recurring
			}
			ownerChanged := cmd.Flags().Changed("owner")
			reassigned := ownerChanged && assignee != ""
			if ownerChanged {
				if it.Sprint != 0 && (IsClosed(it.Status) || it.Closed != nil) {
					return fmt.Errorf("done sprint story %s cannot retroactively assign or reopen; acceptance provenance must be recorded by `bashy sprint accept %d %s`", it.ID, it.Sprint, it.ID)
				}
				canonical, err := canonicalAssignee(assignee)
				if err != nil {
					return err
				}
				it.Assignee = canonical
				if canonical != "" {
					it.Status = StatusAssigned
				} else if it.Status == StatusAssigned {
					it.Status = StatusTodo
				}
			}
			if cmd.Flags().Changed("sprint") {
				selected, err := parseSprintSelector(sprintSelector, true)
				if err != nil {
					return err
				}
				if selected != 0 && PrepareSprint != nil {
					// A story already in the sprint joins nothing by being
					// linked to it again, so the running-sprint refusal is
					// for newcomers only.
					if err := PrepareSprint(st, selected); err != nil && !(it.Sprint == selected && errors.Is(err, ErrSupervisedSprintRunning)) {
						return err
					}
				}
				LinkSprint(it, selected)
			}
			if cmd.Flags().Changed("sprint") && (SprintChanged != nil || SprintPreflight != nil) {
				// The board reconcile below runs AFTER the story save, so a
				// denied board would leave a half-moved story. Prove the board
				// writable first: a confined session fails here with the story
				// untouched.
				if SprintPreflight != nil {
					if err := SprintPreflight(); err != nil {
						return fmt.Errorf("sprint board is not writable, story left unchanged: %w", err)
					}
				}
			}
			movingOffSprint := cmd.Flags().Changed("sprint") &&
				(previous.Sprint != 0 || previous.SprintID != "") &&
				(previous.Sprint != it.Sprint || previous.SprintID != it.SprintID)
			if movingOffSprint && StorySprintMovePreflight != nil {
				if err := StorySprintMovePreflight(st, &previous, it); err != nil {
					return err
				}
			}
			if it.Sprint != 0 && it.Assignee != "" && (ownerChanged || previous.Sprint != it.Sprint || previous.SprintID != it.SprintID) && CheckSprintAssignment != nil {
				if err := CheckSprintAssignment(it.Sprint, it.ID, it.Assignee); err != nil {
					return err
				}
			}
			unready := staleOnEdit(it)
			if _, err := st.Save(it); err != nil {
				return err
			}
			if cmd.Flags().Changed("sprint") && SprintChanged != nil {
				if err := SprintChanged(&previous); err != nil {
					// The story is already saved but the board missed it: roll
					// the story back rather than leave repo cards moved while
					// the host index still says missing.
					if _, rerr := st.Save(&previous); rerr != nil {
						return fmt.Errorf("story saved, but retiring its former sprint goals failed: %v; rolling the story back failed too: %v", err, rerr)
					}
					return fmt.Errorf("story left unchanged: retiring its former sprint goals failed: %w", err)
				}
			}
			if movingOffSprint && StorySprintMoved != nil {
				if err := StorySprintMoved(st, &previous, it); err != nil {
					return err
				}
			}
			if it.Status != previous.Status {
				recordStatusEvent(it)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "edited %s — %s\n", it.ID[:8], it.Title)
			if unready != "" {
				fmt.Fprintln(cmd.OutOrStdout(), unready)
			}
			if reassigned {
				printAssignmentNotice(cmd, notifyAssignee("todo", it))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&title, "title", "", "new title")
	cmd.Flags().StringSliceVar(&depends, "depends", nil, "replace prerequisite stories (comma-separated IDs in this store, empty clears)")
	cmd.Flags().StringSliceVar(&resources, "resources", nil, "replace resources held for the whole story (comma-separated names, one unit each, empty clears)")
	cmd.Flags().IntVar(&points, "points", 0, "story size for planning ("+ladder.PointScaleText()+" or 0 to clear)")
	cmd.Flags().StringVar(&priority, "priority", "", PriorityHelp)
	cmd.Flags().StringVar(&kind, "kind", "", issue.KindHelp)
	cmd.Flags().StringArrayVar(&labels, "label", nil, "add a label: "+issue.LabelHelp)
	cmd.Flags().StringArrayVar(&unlabels, "unlabel", nil, "`word` — remove a label; repeatable or comma-separated")
	cmd.Flags().StringVar(&note, "note", "", "replace the task body/details (- reads stdin) — the whole body, so re-supply what should stay; a reusable procedure belongs in a kb runbook, cited as [[kb:<slug>]]")
	cmd.Flags().StringVar(&dueStr, "due", "", "deadline (e.g. 2026-07-20, +3d)")
	cmd.Flags().StringVar(&workaround, "workaround", "", "bounded workaround for a known issue")
	cmd.Flags().StringVar(&expiresStr, "expires", "", "expiry for a known issue (YYYY-MM-DD, RFC3339, or +Nd/+Nh; empty clears)")
	cmd.Flags().StringVar(&recurring, "recurring", "", "cadence (default=driven by `sprint advance`; or daily, weekly, 24h, cron)")
	// ONE FLAG, DOMAIN TITLES: an item's --owner is its ASSIGNEE.
	role.AttachOwner(cmd.Flags(), &assignee, role.Assignee,
		"who is working the item (notified over bashy notify; see bashy inbox)")
	cmd.Flags().StringVar(&sprintSelector, "sprint", "", "sprint number or last (0 unlinks)")
	return cmd
}

func newRmCmd(sf storeFunc) *cobra.Command {
	return &cobra.Command{
		Use:   "rm <id|prefix>",
		Short: "remove a task",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, _, err := sf()
			if err != nil {
				return err
			}
			it, err := Remove(st, args[0])
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "removed %s — %s\n", it.ID[:8], it.Title)
			return nil
		},
	}
}

// printAssignmentNotice reports whether an assignment actually reached the
// assignee, so `todo add`/`todo edit --owner` are never silent about it.
// A blank Assignee means the caller has nothing to report (no assignment
// made) and prints nothing.
//
// A notify failure is a warning about delivery, never about the write: the
// item is already saved by the time this prints (stdout already reported
// `added <id>`), so the warning states that plainly and tells the operator
// not to re-add. The raw multiline bus reason stays in full in the --json
// envelope (assignee_reason); the human line folds it to one bounded line so
// it cannot read as a failed creation.
func printAssignmentNotice(cmd *cobra.Command, notice AssignmentNotice) {
	if notice.Assignee == "" {
		return
	}
	if notice.Notified {
		fmt.Fprintf(cmd.OutOrStdout(), "  notified %s (bashy inbox --as %s)\n", notice.Assignee, notice.Assignee)
		return
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "  warning: todo saved but %s not notified (do not re-add; item already created): %s\n", notice.Assignee, singleLineReason(notice.Reason))
}

// singleLineReason folds a possibly multiline notify reason into one bounded
// line for the human warning. Empty stays empty; overlong reasons truncate.
func singleLineReason(reason string) string {
	s := strings.Join(strings.Fields(reason), " ")
	const max = 200
	if len(s) <= max {
		return s
	}
	b := []byte(s)[:max]
	for len(b) > 0 && !utf8.Valid(b) {
		b = b[:len(b)-1]
	}
	return string(b) + "…"
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

func age(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

func parseDue(s string) (*time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	if strings.HasPrefix(s, "+") {
		s = s[1:]
		if strings.HasSuffix(s, "d") {
			days, err := strconv.Atoi(s[:len(s)-1])
			if err != nil {
				return nil, fmt.Errorf("invalid relative days: %s", s)
			}
			t := time.Now().UTC().AddDate(0, 0, days)
			return &t, nil
		}
		if strings.HasSuffix(s, "h") {
			hours, err := strconv.Atoi(s[:len(s)-1])
			if err != nil {
				return nil, fmt.Errorf("invalid relative hours: %s", s)
			}
			t := time.Now().UTC().Add(time.Duration(hours) * time.Hour)
			return &t, nil
		}
		if d, err := time.ParseDuration(s); err == nil {
			t := time.Now().UTC().Add(d)
			return &t, nil
		}
		return nil, fmt.Errorf("invalid relative due: +%s", s)
	}
	if t, err := time.Parse("2006-01-02T15:04", s); err == nil {
		return &t, nil
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return &t, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return &t, nil
	}
	return nil, fmt.Errorf("invalid due date format: %s", s)
}

// shortID renders an item's id for a table, and survives one that has none.
//
// `it.ID[:8]` panicked the whole command on the first record with an empty id,
// which is reachable from ordinary data: the loader skips malformed files with a
// warning and keeps going, so a partially-parsed item reaches the renderer with
// nothing in its id. Crashing `todo list` because ONE record is malformed loses
// every other item on the list — the failure is total where the fault was local.
//
// A missing id is shown rather than hidden. It means a record nothing can
// address — `todo show`, `done` and `rm` all take an id — so silently printing a
// blank column would leave someone wondering why the row will not respond.
func shortID(id string) string {
	switch {
	case id == "":
		return "(no-id)"
	case len(id) < 8:
		return id
	default:
		return id[:8]
	}
}
