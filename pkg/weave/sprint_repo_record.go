package weave

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	gitconfig "github.com/go-git/go-git/v5/plumbing/format/config"

	"github.com/qiangli/yoke/pkg/src/home"
)

// A repository sprint's state travels in the repository.
//
// Owner rule (2026-12-20): a sprint is placed where it is meant. A sprint
// that has a story root is a repository sprint: its stories are committed
// there, and so is one small record of the sprint itself, so another clone
// sees which sprints are open without naming them. A sprint with no story
// root is a host sprint and writes nothing.
//
// The record is docs/sprint/<uuid>.md in the sprint's first story root: uuid,
// title, the filer's number, column and plan reference. One file per sprint,
// so two sprints never conflict. Lease, thread, goals and the local number
// stay on the host.
//
// Writing: every board save writes the record of a card whose column differs
// from the one last written (RecordColumn). A card that ended before records
// existed is never written, so an upgrade does not backfill history.
//
// Reading: the board creates a card, in the record's column, for each open
// record (backlog or doing) this host has no card for. With no checkout
// around the working directory it looks in the repositories under
// $BASHY_HOME/src, without bashy's own (own_sprints.go). A record that says
// done creates nothing and drops the sprint from the "not on this host" list.
//
// Not done here: a card that exists on two hosts is not reconciled when the
// record changes on one of them.

const repoSprintRecordSub = "docs/sprint"

// sprintRecord is one committed record.
type sprintRecord struct {
	UUID    string
	Title   string
	Seq     int64
	Column  string
	SpecRef string
	Updated time.Time
	Root    string // the checkout it was read from; not stored
}

func sprintRecordPath(root, uuid string) string {
	return filepath.Join(root, filepath.FromSlash(repoSprintRecordSub), strings.ToLower(uuid)+".md")
}

// sprintRecordRoot is the checkout that holds a card's record: its first story
// root that is a directory with a story store. Empty for a host sprint.
func sprintRecordRoot(s *weaveStory) string {
	for _, root := range s.StoryRoots {
		if st, err := os.Stat(filepath.Join(root, "docs", "todo")); err == nil && st.IsDir() {
			return root
		}
	}
	return ""
}

func writeSprintRecord(root string, r sprintRecord) error {
	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "sprint_id: %s\n", strings.ToLower(r.UUID))
	fmt.Fprintf(&b, "title: %s\n", strconv.Quote(r.Title))
	if r.Seq > 0 {
		fmt.Fprintf(&b, "sprint: %d\n", r.Seq)
	}
	fmt.Fprintf(&b, "column: %s\n", r.Column)
	if r.SpecRef != "" {
		fmt.Fprintf(&b, "spec_ref: %s\n", strconv.Quote(r.SpecRef))
	}
	fmt.Fprintf(&b, "updated: %s\n", r.Updated.UTC().Format(time.RFC3339))
	b.WriteString("---\n\nThe state of one sprint, written by `bashy sprint`. Commit it with the sprint's stories.\n")
	path := sprintRecordPath(root, r.UUID)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(b.String()), 0o644)
}

func parseSprintRecord(raw string) (sprintRecord, bool) {
	var r sprintRecord
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return r, false
	}
	for _, line := range lines[1:] {
		if strings.TrimSpace(line) == "---" {
			break
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		val = strings.TrimSpace(val)
		if strings.HasPrefix(val, `"`) {
			if u, err := strconv.Unquote(val); err == nil {
				val = u
			}
		}
		switch strings.TrimSpace(key) {
		case "sprint_id":
			r.UUID = strings.ToLower(val)
		case "title":
			r.Title = val
		case "sprint":
			r.Seq, _ = strconv.ParseInt(val, 10, 64)
		case "column":
			r.Column = val
		case "spec_ref":
			r.SpecRef = val
		case "updated":
			r.Updated, _ = time.Parse(time.RFC3339, val)
		}
	}
	return r, r.UUID != "" && r.Column != ""
}

// readSprintRecords returns a checkout's records by uuid. A missing folder is
// no records; a file that does not parse is skipped.
func readSprintRecords(root string) map[string]sprintRecord {
	out := map[string]sprintRecord{}
	entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(repoSprintRecordSub)))
	if err != nil {
		return out
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(repoSprintRecordSub), e.Name()))
		if err != nil {
			continue
		}
		if r, ok := parseSprintRecord(string(raw)); ok {
			r.Root = root
			out[r.UUID] = r
		}
	}
	return out
}

// readSprintRecord reads one sprint's record from a checkout.
func readSprintRecord(root, uuid string) (sprintRecord, bool) {
	raw, err := os.ReadFile(sprintRecordPath(root, uuid))
	if err != nil {
		return sprintRecord{}, false
	}
	r, ok := parseSprintRecord(string(raw))
	r.Root = root
	return r, ok
}

// syncSprintRecords writes the record of every repository sprint whose column
// changed since it was last written. It runs on every board save. A failed
// write is reported and leaves RecordColumn unset, so the next save retries.
//
// The file is the truth about what was written, RecordColumn only saves the
// read: an older bashy on the same host drops the field when it saves the
// board, and the record must not be rewritten for that.
func syncSprintRecords(q *weaveQueue, warn io.Writer) {
	for _, s := range q.Stories {
		if s.Column == s.RecordColumn || s.UUID == "" {
			continue
		}
		root := sprintRecordRoot(s)
		if root == "" {
			continue
		}
		old, have := readSprintRecord(root, s.UUID)
		if have && old.Column == s.Column {
			s.RecordColumn = s.Column
			continue
		}
		if s.Column == "done" && !have {
			continue // ended before records existed: history is not backfilled
		}
		rec := sprintRecord{UUID: s.UUID, Title: s.Title, Seq: s.ID, Column: s.Column, SpecRef: s.SpecRef, Updated: time.Now()}
		if have && old.Seq > 0 {
			rec.Seq = old.Seq // the filer's number stays; this host's may differ
		}
		if err := writeSprintRecord(root, rec); err != nil {
			fmt.Fprintf(warn, "sprint: could not write the record of #%d to %s: %v — fix the folder's permissions; the next sprint verb writes it again\n", s.ID, sprintRecordPath(root, s.UUID), err)
			continue
		}
		s.RecordColumn = s.Column
	}
}

// bashyHomeSrc is $BASHY_HOME/src, where bashy keeps its source trees.
func bashyHomeSrc() string {
	home := strings.TrimSpace(os.Getenv("BASHY_HOME"))
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		home = filepath.Join(h, ".bashy")
	}
	return filepath.Join(home, "src")
}

// homeSprintRepos lists the repositories under $BASHY_HOME/src that hold
// sprint records: src/<name> or src/<host>/<owner>/<repo>. It reads folder
// names only, three levels at most.
func homeSprintRepos() []string {
	src := bashyHomeSrc()
	if src == "" {
		return nil
	}
	var out []string
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		if st, err := os.Stat(filepath.Join(dir, filepath.FromSlash(repoSprintRecordSub))); err == nil && st.IsDir() {
			out = append(out, dir)
			return
		}
		if depth == 3 {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
				walk(filepath.Join(dir, e.Name()), depth+1)
			}
		}
	}
	walk(src, 0)
	sort.Strings(out)
	return out
}

// sprintRecordRoots reads the checkout and its direct submodules only.
// Outside a checkout, discovery stays limited to repositories under $BASHY_HOME/src.
func sprintRecordRoots() []string {
	root, err := normalizeStoryRoot("")
	if err != nil {
		repos := homeSprintRepos()
		if hideBashySprints() {
			repos = slices.DeleteFunc(repos, home.InBashySource)
		}
		return repos
	}
	roots := []string{root}
	checkout, err := os.OpenRoot(root)
	if err != nil {
		return roots
	}
	defer checkout.Close()
	f, err := checkout.Open(".gitmodules")
	if err != nil {
		return roots
	}
	defer f.Close()
	cfg := gitconfig.New()
	if err := gitconfig.NewDecoder(f).Decode(cfg); err != nil {
		return roots
	}
	// Resolve paths within the checkout even when a component is a symlink.
	for _, sub := range cfg.Section("submodule").Subsections {
		path := filepath.Clean(filepath.FromSlash(sub.Option("path")))
		if path == "." || !filepath.IsLocal(path) {
			continue
		}
		if st, err := checkout.Stat(filepath.Join(path, repoSprintRecordSub)); err == nil && st.IsDir() {
			roots = append(roots, filepath.Join(root, path))
		}
	}
	return roots
}

// adoptOpenRepoSprints creates a card for each open record this host has no
// card for, and says so once per card.
func adoptOpenRepoSprints(dir string, w io.Writer) error {
	var open []sprintRecord
	for _, root := range sprintRecordRoots() {
		for _, r := range readSprintRecords(root) {
			if r.Column == "backlog" || r.Column == "doing" {
				open = append(open, r)
			}
		}
	}
	if len(open) == 0 {
		return nil
	}
	q, err := loadWeaveQueue(dir)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, s := range q.Stories {
		have[strings.ToLower(s.UUID)] = true
	}
	var missing []sprintRecord
	for _, r := range open {
		if !have[r.UUID] {
			missing = append(missing, r)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	sort.Slice(missing, func(i, j int) bool {
		if missing[i].Seq != missing[j].Seq {
			return missing[i].Seq < missing[j].Seq
		}
		return missing[i].UUID < missing[j].UUID
	})
	var made []*weaveStory
	err = withWeaveQueueLock(dir, func(q *weaveQueue) error {
		for _, r := range missing {
			cand := repoSprint{UUID: r.UUID, Title: r.Title, Seq: r.Seq, Root: r.Root}
			if s, created := cardFromRepoLocked(q, &cand, &r); created {
				made = append(made, s)
			}
		}
		return nil
	})
	for _, s := range made {
		fmt.Fprintf(w, "sprint: created #%d [%s] on this host from its record in %s — %s\n", s.ID, s.Column, s.StoryRoots[0], s.Title)
	}
	return err
}

// TodaySprint is a read-only choice. A missing checkout leaves Root empty.
type TodaySprint struct {
	roots             []string
	Number            int64
	UUID, Title, Goal string
	Root              string `json:"-"`
}

func TodaySprints() ([]TodaySprint, error) {
	dir, err := sprintStoreDir()
	if err != nil {
		return nil, err
	}
	q, err := loadStoredBriefBoard(dir)
	if err != nil {
		return nil, err
	}
	rank := map[string]int{"doing": 0, "review": 1, "backlog": 2}
	hide := !BashySprintsShown()
	var cards []*weaveStory
	for _, s := range q.Stories {
		if _, ok := rank[s.Column]; ok && !(hide && OnlyBashySource(s.StoryRoots)) {
			cards = append(cards, s)
		}
	}
	sort.Slice(cards, func(i, j int) bool {
		a, b := cards[i], cards[j]
		if a.Column != b.Column {
			return rank[a.Column] < rank[b.Column]
		}
		return a.ID > b.ID
	})
	var out []TodaySprint
	for _, s := range cards {
		choice := TodaySprint{Number: s.ID, UUID: s.UUID, Title: s.Title, Goal: s.PrimaryGoal}
		for _, path := range s.StoryRoots {
			if !filepath.IsAbs(path) {
				continue
			}
			root := storyRootIdentity(path)
			if _, err := os.Stat(filepath.Join(root, ".git")); err != nil {
				continue
			}
			if choice.Root == "" {
				choice.Root = root
			}
			choice.roots = append(choice.roots, root)
		}
		out = append(out, choice)
	}
	return out, nil
}

// TodayProjects resolves new-work destinations against the current board.
func TodayProjects() []string {
	cards, _ := TodaySprints()
	return TodayProjectFolders(cards)
}

// TodayProjectFolders prefers the server checkout, then the folder shared by
// the most open cards. Each card gets one vote per full checkout.
func TodayProjectFolders(cards []TodaySprint) []string {
	main, _ := normalizeStoryRoot("")
	main = storyRootIdentity(main)
	excluded := []string{storyRootIdentity(os.TempDir())}
	if src := bashyHomeSrc(); src != "" {
		excluded = append(excluded, storyRootIdentity(filepath.Dir(src)))
	}
	home, _ := os.UserHomeDir()
	within := func(base, root string) bool {
		rel, err := filepath.Rel(base, root)
		return err == nil && filepath.IsLocal(rel)
	}
	for _, dir := range []string{"/tmp", "/var/tmp"} {
		if filepath.IsAbs(dir) && !within(storyRootIdentity(dir), storyRootIdentity(home)) {
			excluded = append(excluded, storyRootIdentity(dir))
		}
	}
	votes := map[string]int{}
	for _, path := range append(homeSprintRepos(), main) {
		if filepath.IsAbs(path) {
			votes[storyRootIdentity(path)] = 0
		}
	}
	for _, card := range cards {
		seen := map[string]bool{}
		for _, root := range card.roots {
			if !seen[root] {
				votes[root]++
				seen[root] = true
			}
		}
	}
	var out []string
roots:
	for root := range votes {
		for _, base := range excluded {
			if within(base, root) {
				continue roots
			}
		}
		if st, err := os.Stat(filepath.Join(root, ".git")); err == nil && st.IsDir() {
			out = append(out, root)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a == main || b == main {
			return a == main && b != main
		}
		if votes[a] != votes[b] {
			return votes[a] > votes[b]
		}
		return a < b
	})
	return out
}
