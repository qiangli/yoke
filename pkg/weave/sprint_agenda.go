// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

package weave

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/qiangli/coreutils/pkg/weavecli"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/issue"
	"github.com/qiangli/yoke/pkg/src/home"
	todopkg "github.com/qiangli/yoke/pkg/todo"
	"github.com/spf13/cobra"
)

// sprintAgendaSchema names the record `sprint agenda --json` emits.
const sprintAgendaSchema = "bashy-sprint-agenda-v1"

// agendaTitleMax bounds one item's title: the board shows one short line.
const agendaTitleMax = 100

// sprintAgenda is the ONE read-only record the planning session and the
// board's Needs-you box both draw: what waits on the person (needs), the open
// sprints, and the backlog grouped and counted. Every string in it is data —
// plain text, no markup — and no request's argv or working directory is
// carried (the same rule as the board's needView).
type sprintAgenda struct {
	Schema  string         `json:"schema"`
	Now     time.Time      `json:"now"`
	Needs   agendaNeeds    `json:"needs"`
	Sprints []agendaSprint `json:"sprints"`
	Backlog agendaBacklog  `json:"backlog"`
}

type agendaNeeds struct {
	Count      int              `json:"count"`
	Severity   string           `json:"severity"` // red | amber | grey | none
	Line       string           `json:"line"`
	BySeverity agendaSeverities `json:"by_severity"`
	// Approvals is how many requests wait on the person's decision (the set
	// `bashy approve list` shows as needing the person), and NewestApproval
	// the newest of them. Count and Line keep their meaning: every item,
	// requests included. Severity and BySeverity take the items that wait on
	// a decision, like Approvals: a report needs none, so it is counted and
	// listed, and raises nothing. Today and the board's box both draw these.
	Approvals      int                `json:"approvals"`
	NewestApproval *agendaApprovalRef `json:"newest_approval,omitempty"`
	Items          []agendaItem       `json:"items"`
}

// agendaApprovalRef names one request: its id and its title, as plain text.
type agendaApprovalRef struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type agendaSeverities struct {
	Red   int `json:"red"`
	Amber int `json:"amber"`
	Grey  int `json:"grey"`
}

type agendaItem struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Title      string `json:"title"`
	Severity   string `json:"severity"`
	AgeSeconds int64  `json:"age_seconds"`
	Source     string `json:"source"` // request | intake | sprint | proposal
	// Report marks a request that needs no decision (ask.Request.ClearableReport).
	Report bool `json:"report,omitempty"`
}

type agendaSprint struct {
	Number     int64          `json:"number"`
	Title      string         `json:"title"`
	State      string         `json:"state"` // running | overdue | stopped | idle
	Stories    map[string]int `json:"stories"`
	AgeSeconds int64          `json:"age_seconds"`
	Overdue    bool           `json:"overdue"`
	Blocked    bool           `json:"blocked"`
}

type agendaBacklog struct {
	Count      int            `json:"count"`
	BySource   map[string]int `json:"by_source"`
	ByAge      agendaAges     `json:"by_age"`
	ByPriority map[string]int `json:"by_priority"`
	Grooming   agendaGrooming `json:"grooming"`
}

type agendaAges struct {
	Under7d int `json:"under_7d"`
	D7To30d int `json:"7d_to_30d"`
	Over30d int `json:"over_30d"`
}

type agendaGrooming struct {
	Duplicates []agendaDuplicate `json:"duplicates"`
	Stale      agendaStale       `json:"stale"`
}

type agendaDuplicate struct {
	Title string   `json:"title"`
	IDs   []string `json:"ids"`
}

type agendaStale struct {
	Count int      `json:"count"`
	IDs   []string `json:"ids"`
}

// agendaNeed is the part of a waiting request the agenda reads. It is built
// from ask.Request field by field so nothing else (argv, cwd) can leak in.
type agendaNeed struct {
	ID, Kind, Title, Urgency, State string
	Created                         time.Time
	Refs                            []string
	// Report: the request needs no decision (ask.Request.ClearableReport).
	Report bool
}

// agendaProposal is one line of shape/proposals.jsonl.
type agendaProposal struct {
	At      time.Time `json:"at"`
	Action  string    `json:"action"`
	Subject string    `json:"subject"`
	Reason  string    `json:"reason"`
	By      string    `json:"by"`
	id      string
}

// agendaSprintIn is one open sprint with the stories found for it.
type agendaSprintIn struct {
	Story   *weaveStory
	Stories []*issue.Issue
}

type agendaInput struct {
	Needs     []agendaNeed
	Todos     []*issue.Issue // repository store + every owner's host store, deduplicated
	Sprints   []agendaSprintIn
	Proposals []agendaProposal
}

func newSprintAgendaCmd() *cobra.Command {
	var flags weaveOutputFlags
	cmd := &cobra.Command{
		Use:   "agenda",
		Short: "What waits on you, the open sprints and the backlog, in one read-only record",
		Long: "agenda is the record a planning session and the board's Needs-you box both\n" +
			"draw: the requests, intake items, stuck sprints and proposals waiting on\n" +
			"the person (with one severity and one line), every open sprint, and the\n" +
			"backlog grouped and counted with grooming hints.\n\n" +
			"It reads the repository's todo list (when run inside one), every owner's\n" +
			"host list, the sprint board, the request store and shape proposals. It\n" +
			"changes nothing.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			mode := flags.mode()
			now := time.Now().UTC()
			in, err := collectAgenda(now, hideBashySprints())
			if err != nil {
				return ec(weavecli.EmitError(cmd.ErrOrStderr(), mode, "sprint agenda", weavecli.ExitGenericFail, err))
			}
			a := buildAgenda(in, now)
			if mode == weavecli.OutputJSON {
				return ec(emitOK(cmd.OutOrStdout(), mode, "sprint agenda", a))
			}
			renderAgenda(cmd.OutOrStdout(), a)
			return nil
		},
	}
	flags.attach(cmd)
	return cmd
}

// collectAgenda reads every store the agenda draws. Read-only throughout.
// hideBashy leaves out bashy's own sprints and stories (own_sprints.go).
func collectAgenda(now time.Time, hideBashy bool) (agendaInput, error) {
	return collectAgendaWithList(now, hideBashy, todopkg.List)
}

func collectAgendaWithList(now time.Time, hideBashy bool, list func(*issue.Store, string) ([]*issue.Issue, error)) (agendaInput, error) {
	var in agendaInput

	pending, err := ask.PendingNeeds()
	if err != nil {
		return in, fmt.Errorf("read the requests waiting on you: %w — check BASHY_ASK_DIR and retry: bashy approve list", err)
	}
	for _, r := range pending {
		if !ask.NeedsHuman(r, now) {
			continue
		}
		n := r.Approval.Need
		in.Needs = append(in.Needs, agendaNeed{ID: r.ID, Kind: n.Kind, Title: n.Title,
			Urgency: n.Urgency, State: ask.NeedState(r, now), Created: r.Created, Refs: n.Refs, Report: r.ClearableReport()})
	}

	// A checkout can belong to many sprints. Read each store once for this
	// agenda, but apply the sprint filter separately for each reference.
	byDir := make(map[string][]*issue.Issue)
	seen := map[string]bool{}
	add := func(dst *[]*issue.Issue, st *issue.Store, keep func(*issue.Issue) bool) error {
		dir := st.Dir()
		items, loaded := byDir[dir]
		if !loaded {
			var err error
			items, err = list(st, "")
			if err != nil {
				return err
			}
			byDir[dir] = items
		}
		if keep == nil {
			// All stories from this store will be selected from in.Todos.
			byDir[dir] = nil
		}
		for _, it := range items {
			key := dir + "\x00" + it.ID
			if seen[key] || (keep != nil && !keep(it)) {
				continue
			}
			seen[key] = true
			*dst = append(*dst, it)
		}
		return nil
	}
	if root, ok := todopkg.FindGitRoot(); ok && !(hideBashy && home.InBashySource(root)) {
		if err := add(&in.Todos, todopkg.RepoStore(root), nil); err != nil {
			return in, fmt.Errorf("read the repository todo list: %w — check it with: bashy todo list --repo", err)
		}
	}
	stores, err := agendaHostStores()
	if err != nil {
		return in, fmt.Errorf("read the host todo lists: %w — check BASHY_TODO_DIR and retry: bashy todo list --user", err)
	}
	for _, st := range stores {
		if err := add(&in.Todos, st, nil); err != nil {
			return in, fmt.Errorf("read the host todo list %s: %w — check it with: bashy todo list --user", st.Sub, err)
		}
	}

	dir, err := sprintStoreDir()
	if err != nil {
		return in, fmt.Errorf("locate the sprint board: %w — set BASHY_SPRINT_DIR or BASHY_HOME and retry: bashy sprint board", err)
	}
	q, err := loadWeaveQueue(dir)
	if err != nil {
		return in, fmt.Errorf("read the sprint board: %w — check it with: bashy sprint board", err)
	}
	for _, s := range q.Stories {
		if s.Column == "done" || hideBashy && OnlyBashySource(s.StoryRoots) {
			continue
		}
		sp := agendaSprintIn{Story: s}
		for _, it := range in.Todos {
			if it.Sprint == s.ID {
				sp.Stories = append(sp.Stories, it)
			}
		}
		for _, root := range sprintStoryRoots(s) {
			// A story root that cannot be read is skipped, as the tick does:
			// one missing checkout must not blind the whole agenda.
			_ = add(&sp.Stories, todopkg.RepoStore(root), func(it *issue.Issue) bool { return it.Sprint == s.ID })
		}
		in.Sprints = append(in.Sprints, sp)
	}

	in.Proposals = readAgendaProposals(filepath.Join(home.Home(), "shape", "proposals.jsonl"))
	return in, nil
}

// AgendaJSON is the record `bashy sprint agenda --json` prints (its result,
// without the envelope), for a host that draws it without running the command:
// the board's Needs-you box reads its needs summary and the planning panel the
// whole record. Read-only, like the command.
func AgendaJSON(now time.Time) ([]byte, error) {
	in, err := collectAgenda(now, !BashySprintsShown())
	if err != nil {
		return nil, err
	}
	return json.Marshal(buildAgenda(in, now))
}

// agendaHostStores lists every owner's host todo store under todo.Root().
func agendaHostStores() ([]*issue.Store, error) {
	root, err := todopkg.Root()
	if err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*issue.Store
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if name == ".windows-owners" {
			sub, _ := os.ReadDir(filepath.Join(root, name))
			for _, s := range sub {
				if s.IsDir() {
					out = append(out, &issue.Store{Root: root, Sub: filepath.Join(name, s.Name())})
				}
			}
			continue
		}
		if strings.HasPrefix(name, ".") {
			continue
		}
		out = append(out, &issue.Store{Root: root, Sub: name})
	}
	return out, nil
}

// readAgendaProposals reads shape proposals with a small local reader: the
// shape package's own reader may not exist yet. A missing file is no
// proposals; a malformed line is skipped.
func readAgendaProposals(path string) []agendaProposal {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []agendaProposal
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var p agendaProposal
		if json.Unmarshal([]byte(line), &p) != nil {
			continue
		}
		sum := sha256.Sum256([]byte(line))
		p.id = "proposal-" + hex.EncodeToString(sum[:6])
		out = append(out, p)
	}
	return out
}

var agendaSeverityRank = map[string]int{"red": 0, "amber": 1, "grey": 2}

// buildAgenda turns what was read into the record. Pure: no I/O.
func buildAgenda(in agendaInput, now time.Time) sprintAgenda {
	a := sprintAgenda{Schema: sprintAgendaSchema, Now: now, Sprints: []agendaSprint{}}
	age := func(t time.Time) int64 {
		if t.IsZero() || t.After(now) {
			return 0
		}
		return int64(now.Sub(t).Seconds())
	}

	items := []agendaItem{}
	// asked maps an intake record to the request already raised for it, so one
	// event is one item: the request is the one the person answers.
	asked := map[string]int{}
	var newest time.Time
	for _, n := range in.Needs {
		if !n.Report {
			a.Needs.Approvals++
			if a.Needs.NewestApproval == nil || n.Created.After(newest) {
				newest = n.Created
				a.Needs.NewestApproval = &agendaApprovalRef{ID: n.ID, Title: agendaLine(n.Title)}
			}
		}
		sev := "grey"
		switch {
		case n.Urgency == "urgent" || n.State == "overdue" || n.State == "escalated":
			sev = "red"
		case n.Kind == "decision" || n.Kind == "approval" || n.Kind == "action":
			sev = "amber"
		}
		items = append(items, agendaItem{ID: n.ID, Kind: n.Kind, Title: agendaLine(n.Title),
			Severity: sev, AgeSeconds: age(n.Created), Source: "request", Report: n.Report})
		for _, ref := range n.Refs {
			if id, ok := strings.CutPrefix(ref, "todo:"); ok {
				asked[id] = len(items) - 1
			}
		}
	}
	for _, it := range in.Todos {
		if !strings.HasPrefix(it.Origin, "feedback:") || it.Status != todopkg.StatusTodo || it.Triage != "" {
			continue
		}
		// bashy's own automatic self-reports (fileLocal, origin feedback:feedback)
		// are not a request to the person unless they are a runtime crash or a
		// p0 bug (a crash filed as kind bug, priority p0, still counts): the
		// record stays filed and visible in `bashy todo list`, just not on the
		// agenda. A person or agent filing the same label on purpose (origin
		// feedback:bashy-source, via `bashy feedback request --source
		// bashy-source`) still counts.
		if it.Origin == "feedback:feedback" && slices.Contains(it.Labels, issue.BashySourceLabel) && it.Kind != "runtime" && it.Priority != "p0" {
			continue
		}
		sev := "grey"
		if it.Kind == "runtime" || it.Priority == "p0" {
			sev = "red"
		}
		if i, ok := asked[it.ID]; ok {
			if sev == "red" {
				items[i].Severity = "red"
			}
			continue
		}
		items = append(items, agendaItem{ID: it.ID, Kind: it.Kind, Title: agendaLine(it.Title),
			Severity: sev, AgeSeconds: age(it.Created), Source: "intake"})
	}
	for _, sp := range in.Sprints {
		s := sp.Story
		row := agendaSprint{Number: s.ID, Title: agendaLine(s.Title), Stories: map[string]int{},
			AgeSeconds: age(s.Created), Overdue: s.currentBox().Overdue(now)}
		for _, st := range sp.Stories {
			row.Stories[st.Status]++
			if st.Status == todopkg.StatusBlocked {
				row.Blocked = true
			}
		}
		switch {
		case row.Overdue:
			row.State = "overdue"
		case s.currentBox().Running():
			row.State = "running"
		case len(s.Boxes) > 0:
			row.State = "stopped"
		default:
			row.State = "idle"
		}
		a.Sprints = append(a.Sprints, row)
		if row.Overdue || row.Blocked {
			why := "overdue"
			if !row.Overdue {
				why = "blocked"
			} else if row.Blocked {
				why = "overdue and blocked"
			}
			items = append(items, agendaItem{ID: strconv.FormatInt(s.ID, 10), Kind: why,
				Title:    agendaLine(fmt.Sprintf("Sprint #%d is %s: %s", s.ID, why, s.Title)),
				Severity: "red", AgeSeconds: age(s.Created), Source: "sprint"})
		}
	}
	sort.Slice(a.Sprints, func(i, j int) bool { return a.Sprints[i].Number < a.Sprints[j].Number })
	for _, p := range in.Proposals {
		items = append(items, agendaItem{ID: p.id, Kind: p.Action,
			Title:    agendaLine(strings.TrimSpace(p.Action + " " + p.Subject)),
			Severity: "grey", AgeSeconds: age(p.At), Source: "proposal"})
	}

	// Worst first, then the longest waiting.
	sort.SliceStable(items, func(i, j int) bool {
		if ri, rj := agendaSeverityRank[items[i].Severity], agendaSeverityRank[items[j].Severity]; ri != rj {
			return ri < rj
		}
		return items[i].AgeSeconds > items[j].AgeSeconds
	})
	a.Needs.Items = items
	a.Needs.Count = len(items)
	for _, it := range items {
		if it.Report {
			continue
		}
		switch it.Severity {
		case "red":
			a.Needs.BySeverity.Red++
		case "amber":
			a.Needs.BySeverity.Amber++
		default:
			a.Needs.BySeverity.Grey++
		}
	}
	if len(items) == 0 {
		a.Needs.Severity = "none"
		a.Needs.Line = "Nothing is waiting on you."
	} else {
		a.Needs.Severity = "none"
		for _, it := range items {
			if !it.Report {
				a.Needs.Severity = it.Severity
				break
			}
		}
		a.Needs.Line = items[0].Title
		if len(items) > 1 {
			a.Needs.Line += fmt.Sprintf(" and %d more", len(items)-1)
		}
	}

	a.Backlog = buildAgendaBacklog(in.Todos, now)
	return a
}

func buildAgendaBacklog(todos []*issue.Issue, now time.Time) agendaBacklog {
	b := agendaBacklog{BySource: map[string]int{}, ByPriority: map[string]int{},
		Grooming: agendaGrooming{Duplicates: []agendaDuplicate{}, Stale: agendaStale{IDs: []string{}}}}
	byTitle := map[string][]string{}
	firstTitle := map[string]string{}
	var stale []*issue.Issue
	for _, it := range todos {
		if !todopkg.IsOpen(it.Status) {
			continue
		}
		key := strings.ToLower(strings.Join(strings.Fields(it.Title), " "))
		if key != "" {
			if _, ok := firstTitle[key]; !ok {
				firstTitle[key] = agendaLine(it.Title)
			}
			byTitle[key] = append(byTitle[key], it.ID)
		}
		if it.Sprint != 0 {
			continue
		}
		b.Count++
		src := it.Origin
		if src == "" {
			src = "person"
		}
		b.BySource[src]++
		pri := it.Priority
		if pri == "" {
			pri = "none"
		}
		b.ByPriority[pri]++
		switch d := now.Sub(it.Created); {
		case d < 7*24*time.Hour:
			b.ByAge.Under7d++
		case d <= 30*24*time.Hour:
			b.ByAge.D7To30d++
		default:
			b.ByAge.Over30d++
			stale = append(stale, it)
		}
	}
	for key, ids := range byTitle {
		if len(ids) < 2 {
			continue
		}
		sort.Strings(ids)
		b.Grooming.Duplicates = append(b.Grooming.Duplicates, agendaDuplicate{Title: firstTitle[key], IDs: ids})
	}
	sort.Slice(b.Grooming.Duplicates, func(i, j int) bool {
		return b.Grooming.Duplicates[i].IDs[0] < b.Grooming.Duplicates[j].IDs[0]
	})
	// Oldest first, so the twenty shown are the most overdue for a look.
	sort.Slice(stale, func(i, j int) bool { return stale[i].Created.Before(stale[j].Created) })
	b.Grooming.Stale.Count = len(stale)
	for i, it := range stale {
		if i == 20 {
			break
		}
		b.Grooming.Stale.IDs = append(b.Grooming.Stale.IDs, it.ID)
	}
	return b
}

// agendaLine makes a title one plain line of at most agendaTitleMax
// characters: whitespace (newlines included) collapsed, control characters
// dropped, cut on a rune boundary.
func agendaLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= agendaTitleMax {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:agendaTitleMax-1])) + "…"
}

func renderAgenda(w io.Writer, a sprintAgenda) {
	fmt.Fprintf(w, "Needs you: %d [%s] %s\n", a.Needs.Count, a.Needs.Severity, a.Needs.Line)
	// The text form is read in a conversation: the worst ten, then a count.
	// The whole list is in --json.
	const shown = 10
	for i, it := range a.Needs.Items {
		if i == shown {
			fmt.Fprintf(w, "  and %d more: bashy sprint agenda --json lists them all\n", len(a.Needs.Items)-shown)
			break
		}
		fmt.Fprintf(w, "  %-5s %-8s %s\n", it.Severity, it.Source, it.Title)
	}
	fmt.Fprintf(w, "Sprints: %d open\n", len(a.Sprints))
	for _, s := range a.Sprints {
		var parts []string
		for st, n := range s.Stories {
			parts = append(parts, fmt.Sprintf("%s %d", st, n))
		}
		sort.Strings(parts)
		fmt.Fprintf(w, "  #%d %s (%s) %s\n", s.Number, weaveTruncate(s.Title, 50), s.State, strings.Join(parts, ", "))
	}
	b := a.Backlog
	fmt.Fprintf(w, "Backlog: %d open with no sprint (under 7d %d, 7-30d %d, over 30d %d)\n",
		b.Count, b.ByAge.Under7d, b.ByAge.D7To30d, b.ByAge.Over30d)
	fmt.Fprintf(w, "  by source: %s\n", agendaCounts(b.BySource))
	fmt.Fprintf(w, "  by priority: %s\n", agendaCounts(b.ByPriority))
	fmt.Fprintf(w, "  grooming: %d duplicate groups, %d stale\n", len(b.Grooming.Duplicates), b.Grooming.Stale.Count)
}

func agendaCounts(m map[string]int) string {
	if len(m) == 0 {
		return "none"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s %d", k, m[k]))
	}
	return strings.Join(parts, ", ")
}
