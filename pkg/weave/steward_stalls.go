package weave

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/policy/coord"
	"github.com/qiangli/yoke/pkg/shape/state"
)

// The steward's stall duty (S914 W2, first iteration of 74c3aa3d3254): a
// stalled worker is TOLD to its manager; a stalled manager gets ONE nudge;
// with no response inside the window — or a manager that did not act on a
// worker report — the steward REAPS: it waits out a merge, push or gate run
// in flight, saves each worker's branch (or its patch), stops the processes,
// releases seats and claims, parks the sprint with a card note and sends one
// line upward. A sprint past its box with no extension on record is stalled.
//
// State lives on the sprint thread as steward entries; there is no new store.

const (
	stallAuthor = "steward"
	stallTell   = "stall-tell"
	stallNudge  = "stall-nudge"
	stallWait   = "stall-wait"
	stallReaped = "reaped"
)

// StallSeat is one seat's last output, as `bashy agent` reports it (W1).
type StallSeat struct {
	Agent      string
	Producing  bool
	LastOutput time.Time
}

// StewardStallOptions are the duty's inputs. Seats is required; the rest
// default to the host's own mechanisms.
type StewardStallOptions struct {
	Now time.Time
	// Window is how long without output counts as a stall, and how long a
	// told or nudged manager has to respond. Default: the stall setting.
	Window time.Duration
	// Seats returns the sprint manager's and workers' last output.
	Seats func(sprint int64, manager string) (StallSeat, []StallSeat)
	// Tell messages the manager; Upward sends the one line above the steward.
	Tell   func(to, body string) error
	Upward func(body string) error
	// InFlight names a critical section (merge, push, gate lane) a seat holds.
	InFlight func(agents []string) (string, bool)
	// SaveWork pushes a run's branch or saves its patch, returning where.
	SaveWork func(run sprintRun) (string, error)
	// StopOwner stops a Bashy-managed manager session before the park.
	StopOwner func(ctx context.Context, s *weaveStory) error
	// Reclaim releases the claims the sprint's seats hold.
	Reclaim func(agents []string) (int, error)
}

// StallReport is one pass: what was found and done.
type StallReport struct {
	Found   int      `json:"found"`
	Acted   int      `json:"acted"`
	Reaped  int      `json:"reaped"`
	Waiting int      `json:"waiting"`
	Lines   []string `json:"lines,omitempty"`
}

func (o *StewardStallOptions) defaults() {
	if o.Now.IsZero() {
		o.Now = time.Now().UTC()
	}
	if o.Window <= 0 {
		_, o.Window = ask.StallThresholds(0, 0)
	}
	if o.Tell == nil {
		o.Tell = weaveSupervisionSend
	}
	if o.InFlight == nil {
		o.InFlight = seatsHoldingClaims
	}
	if o.SaveWork == nil {
		o.SaveWork = saveRunWork
	}
	if o.StopOwner == nil {
		o.StopOwner = func(ctx context.Context, s *weaveStory) error {
			cwd, _ := os.Getwd()
			return stopRecordedSprintOwner(ctx, s, cwd)
		}
	}
	if o.Reclaim == nil {
		o.Reclaim = reclaimSeatClaims
	}
}

// StewardStalls runs one pass over every doing sprint on the board.
func StewardStalls(ctx context.Context, o StewardStallOptions) (StallReport, error) {
	var r StallReport
	if o.Seats == nil {
		return r, fmt.Errorf("steward stalls: no seat progress reader; run it as the steward's stalls duty (bashy steward run)")
	}
	o.defaults()
	dir, err := sprintStoreDir()
	if err != nil {
		return r, err
	}
	q, err := loadWeaveQueue(dir)
	if err != nil {
		return r, err
	}
	for _, s := range q.Stories {
		if s.Column != "doing" || s.Lease == nil || strings.TrimSpace(s.Lease.Holder) == "" {
			continue
		}
		if err := stewardSprintStall(ctx, dir, s, o, &r); err != nil {
			r.Lines = append(r.Lines, fmt.Sprintf("sprint #%d: %v", s.ID, err))
		}
	}
	return r, nil
}

// boxExpiredUnextended is a running box past its cutoff with no
// `sprint extend` on the thread.
func boxExpiredUnextended(s *weaveStory, now time.Time) bool {
	b := s.currentBox()
	if b == nil || b.Cutoff.IsZero() || !now.After(b.Cutoff) {
		return false
	}
	for _, c := range s.Thread {
		if strings.HasPrefix(c.Body, "extended by ") {
			return false
		}
	}
	return true
}

func lastStewardEntry(s *weaveStory, kind, subject string) *weaveComment {
	for i := len(s.Thread) - 1; i >= 0; i-- {
		c := &s.Thread[i]
		if c.Author == stallAuthor && c.Kind == kind && (subject == "" || strings.HasPrefix(c.Body, subject+" ")) {
			return c
		}
	}
	return nil
}

func stewardSprintStall(ctx context.Context, dir string, s *weaveStory, o StewardStallOptions, r *StallReport) error {
	home, err := state.Home()
	if err != nil {
		return fmt.Errorf("steward stalls: %w; check BASHY_HOME with bashy inspect context", err)
	}
	subject := fmt.Sprintf("sprint %d", s.ID)
	propose := func(action, target, reason string) {
		if err := state.ProposeAt(home, action, target, reason); err != nil {
			r.Lines = append(r.Lines, err.Error())
		}
	}
	now, manager := o.Now, strings.TrimSpace(s.Lease.Holder)
	mgr, workers := o.Seats(s.ID, manager)
	expired := boxExpiredUnextended(s, now)
	var posts []weaveComment
	post := func(kind, body string) {
		posts = append(posts, weaveComment{At: now, Author: stallAuthor, Kind: kind, Body: body})
	}
	reap, reapReason := "", ""

	// (1) A stalled worker is told to its manager, once per stall.
	for _, w := range workers {
		if w.Producing {
			continue
		}
		r.Found++
		tell := lastStewardEntry(s, stallTell, w.Agent)
		if tell == nil || !tell.At.After(w.LastOutput) {
			body := fmt.Sprintf("%s stalled: no output since %s; manager %s, act on it (nudge, step in or reassign)", w.Agent, stallSince(w.LastOutput), manager)
			if !state.AutoEnabled(home) {
				propose("nudge", subject+" worker "+w.Agent, body)
				continue
			}
			post(stallTell, body)
			r.Acted++
			if err := o.Tell(manager, fmt.Sprintf("sprint #%d %s", s.ID, body)); err != nil {
				r.Lines = append(r.Lines, fmt.Sprintf("sprint #%d: tell %s: %v", s.ID, manager, err))
			}
			continue
		}
		// (3b) The manager did not act on the report inside the window.
		if now.Sub(tell.At) >= o.Window && !mgr.LastOutput.After(tell.At) {
			reap = fmt.Sprintf("manager %s did not act on the stall of %s reported %s ago", manager, w.Agent, roundDur(now.Sub(tell.At)))
			reapReason = fmt.Sprintf("manager %s did not act on the stall of %s reported at %s", manager, w.Agent, stallSince(tell.At))
		}
	}

	// (2) A stalled manager, or a box past its cutoff with no extension,
	// gets one nudge; (3a) no response inside the window is a reap.
	if !mgr.Producing || expired {
		r.Found++
		why := fmt.Sprintf("no output since %s", stallSince(mgr.LastOutput))
		if expired {
			why = "the sprint is past its box with no extension on record"
		}
		nudge := lastStewardEntry(s, stallNudge, manager)
		current := nudge != nil && (expired || nudge.At.After(mgr.LastOutput))
		switch {
		case !current:
			body := fmt.Sprintf("%s stalled: %s; report progress, run sprint extend, or hand off; with no response in %s the steward reaps and parks the sprint", manager, why, roundDur(o.Window))
			if !state.AutoEnabled(home) {
				propose("nudge", subject, body)
				break
			}
			post(stallNudge, body)
			r.Acted++
			if err := o.Tell(manager, fmt.Sprintf("sprint #%d %s", s.ID, body)); err != nil {
				r.Lines = append(r.Lines, fmt.Sprintf("sprint #%d: nudge %s: %v", s.ID, manager, err))
			}
		case now.Sub(nudge.At) >= o.Window && reap == "":
			reap = fmt.Sprintf("manager %s did not respond to the nudge of %s ago (%s)", manager, roundDur(now.Sub(nudge.At)), why)
			reapReason = fmt.Sprintf("manager %s did not respond to the nudge at %s (%s)", manager, stallSince(nudge.At), why)
		}
	}

	if reap != "" {
		if !state.AutoEnabled(home) {
			propose("reap", subject, reapReason)
			return nil
		}
		return stewardReap(ctx, dir, s, mgr, workers, reap, o, r, posts)
	}
	return appendStewardPosts(dir, s.ID, posts)
}

func appendStewardPosts(dir string, id int64, posts []weaveComment) error {
	if len(posts) == 0 {
		return nil
	}
	return withWeaveQueueLock(dir, func(q *weaveQueue) error {
		card := findWeaveStory(q, id)
		if card == nil {
			return fmt.Errorf("sprint disappeared")
		}
		for _, p := range posts {
			weaveStoryAppendEntry(card, p)
		}
		return nil
	})
}

// stewardReap is step 3: wait for a critical section, save work, stop,
// release, park, note and send one line up.
func stewardReap(ctx context.Context, dir string, s *weaveStory, mgr StallSeat, workers []StallSeat, why string, o StewardStallOptions, r *StallReport, posts []weaveComment) error {
	agents := []string{strings.TrimSpace(s.Lease.Holder)}
	for _, w := range workers {
		agents = append(agents, w.Agent)
	}
	if what, busy := o.InFlight(agents); busy {
		r.Waiting++
		if w := lastStewardEntry(s, stallWait, ""); w == nil || w.Body != "reap waits: "+what {
			posts = append(posts, weaveComment{At: o.Now, Author: stallAuthor, Kind: stallWait, Body: "reap waits: " + what})
		}
		r.Lines = append(r.Lines, fmt.Sprintf("sprint #%d: reap waits for %s", s.ID, what))
		return appendStewardPosts(dir, s.ID, posts)
	}
	var saved []string
	for _, run := range s.Runs {
		where, err := o.SaveWork(run)
		if err != nil {
			// Nothing is stopped while work exists nowhere else.
			r.Lines = append(r.Lines, fmt.Sprintf("sprint #%d: reap stopped: %s#%d not saved: %v", s.ID, run.Repo, run.ID, err))
			return appendStewardPosts(dir, s.ID, posts)
		}
		saved = append(saved, fmt.Sprintf("%s#%d -> %s", run.Repo, run.ID, where))
	}
	if err := o.StopOwner(ctx, s); err != nil {
		r.Lines = append(r.Lines, fmt.Sprintf("sprint #%d: reap stopped: manager session still running: %v", s.ID, err))
		return appendStewardPosts(dir, s.ID, posts)
	}
	submitted, done := storyOutcomes(s)
	var killed, failed []string
	err := withWeaveQueueLock(dir, func(q *weaveQueue) error {
		card := findWeaveStory(q, s.ID)
		if card == nil {
			return fmt.Errorf("sprint disappeared")
		}
		if card.Lease == nil || card.Lease.Holder != s.Lease.Holder || card.Column != "doing" {
			return fmt.Errorf("sprint changed during the reap; nothing parked")
		}
		for _, p := range posts {
			weaveStoryAppendEntry(card, p)
		}
		var err error
		if killed, failed, err = parkSprint(card, "steward reap"); err != nil {
			return err
		}
		note := fmt.Sprintf("reaped and parked: %s. Saved: [%s]. Stopped runs: [%s]. Done: [%s]. Submitted, awaiting acceptance: [%s].",
			why, strings.Join(saved, "; "), strings.Join(killed, " "), strings.Join(done, " "), strings.Join(submitted, " "))
		if len(failed) > 0 {
			note += " Could not stop: " + strings.Join(failed, ", ") + "."
		}
		weaveStoryAppend(card, stallAuthor, stallReaped, note)
		return nil
	})
	if err != nil {
		return err
	}
	released, rerr := o.Reclaim(agents)
	if rerr != nil {
		r.Lines = append(r.Lines, fmt.Sprintf("sprint #%d: claims not released: %v", s.ID, rerr))
	}
	r.Reaped++
	line := fmt.Sprintf("steward reaped sprint #%d and parked it in backlog: %s; %d run(s) saved, %d claim(s) released; resume with bashy sprint start %d", s.ID, why, len(saved), released, s.ID)
	r.Lines = append(r.Lines, line)
	if o.Upward != nil {
		if err := o.Upward(line); err != nil {
			r.Lines = append(r.Lines, fmt.Sprintf("sprint #%d: upward line not sent: %v", s.ID, err))
		}
	}
	return nil
}

func stallSince(t time.Time) string {
	if t.IsZero() {
		return "it started"
	}
	return t.UTC().Format(time.RFC3339)
}

// storyOutcomes reads the thread: stories submitted and not yet decided,
// and stories accepted (done).
func storyOutcomes(s *weaveStory) (submitted, done []string) {
	waiting := map[string]bool{}
	accepted := map[string]bool{}
	var order []string
	for _, e := range s.Thread {
		f := strings.Fields(e.Body)
		if len(f) < 4 || f[2] != "story" {
			continue
		}
		id := strings.TrimSuffix(f[3], ":")
		switch f[1] {
		case "submitted":
			if !waiting[id] {
				order = append(order, id)
			}
			waiting[id] = true
		case "accepted":
			waiting[id] = false
			if !accepted[id] {
				done = append(done, id)
			}
			accepted[id] = true
		case "rejected", "yielded":
			waiting[id] = false
		}
	}
	for _, id := range order {
		if waiting[id] {
			submitted = append(submitted, id)
		}
	}
	return submitted, done
}

// seatsHoldingClaims reports a live claim a seat holds: a repo push, a
// merge or a gate lane is in flight and the reap waits for it.
func seatsHoldingClaims(agents []string) (string, bool) {
	claims, err := coord.List(coord.DefaultDir())
	if err != nil {
		return "the claim table is unreadable: " + err.Error(), true
	}
	now := time.Now()
	for _, c := range claims {
		if c.Holder.Name == "" || !seatNamed(agents, c.Holder.Name) || !c.Live(now) {
			continue
		}
		return fmt.Sprintf("%s holds %s (%s)", c.Holder.Name, c.Kind+":"+strings.Join(c.Members, ","), c.Intent), true
	}
	return "", false
}

func reclaimSeatClaims(agents []string) (int, error) {
	got, err := coord.ReclaimClaims("", func(c *coord.Claim) (string, bool) {
		return "steward reap", seatNamed(agents, c.Holder.Name)
	})
	return len(got), err
}

func seatNamed(list []string, s string) bool {
	for _, v := range list {
		if strings.TrimSpace(v) == s && s != "" {
			return true
		}
	}
	return false
}

// saveRunWork pushes the run's branch to its origin; when that fails it
// writes the commits and the uncommitted diff as a patch beside the board.
func saveRunWork(run sprintRun) (string, error) {
	qd, err := weaveQueueDirForSprintRun(run)
	if err != nil {
		return "", err
	}
	q, err := loadWeaveQueue(qd)
	if err != nil {
		return "", err
	}
	it := findWeaveItem(q, run.ID)
	if it == nil || it.Workspace == "" {
		return "nothing to save (no workspace)", nil
	}
	if _, err := os.Stat(it.Workspace); err != nil {
		return "nothing to save (workspace gone)", nil
	}
	branch := it.Branch
	if branch == "" {
		branch = fmt.Sprintf("reap/%s-%d", run.Repo, run.ID)
	}
	_, pushErr := pushWorkspaceWithPersonHooks(q.Root, it.Workspace, branch)
	if pushErr == nil {
		if diff, err := workspaceGitOut(it.Workspace, "status", "--porcelain", "--untracked-files=all"); err == nil && strings.TrimSpace(diff) == "" {
			return "pushed " + branch, nil
		}
	}
	fail := func(err error) (string, error) {
		if pushErr != nil {
			return "", fmt.Errorf("push failed: %v; patch not saved: %w", pushErr, err)
		}
		return "", fmt.Errorf("patch not saved: %w", err)
	}
	base := it.BaseSHA
	var patch strings.Builder
	formatArgs := []string{"format-patch", "--stdout", "--binary"}
	if base != "" {
		formatArgs = append(formatArgs, base+"..HEAD")
	} else {
		formatArgs = append(formatArgs, "--root", "HEAD")
	}
	out, err := workspaceGitOut(it.Workspace, formatArgs...)
	if err != nil {
		return fail(fmt.Errorf("format commits: %w", err))
	}
	patch.WriteString(out)
	out, err = workspaceGitOut(it.Workspace, "diff", "--binary", "HEAD")
	if err != nil {
		return fail(fmt.Errorf("diff workspace: %w", err))
	}
	patch.WriteString(out)
	untracked, err := workspaceGitOut(it.Workspace, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return fail(fmt.Errorf("list untracked files: %w", err))
	}
	for _, name := range strings.Split(strings.TrimSuffix(untracked, "\x00"), "\x00") {
		if name == "" {
			continue
		}
		out, err := workspaceGit("-C", it.Workspace, "diff", "--no-index", "--binary", "--", os.DevNull, name).Output()
		if err != nil {
			if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
				return fail(fmt.Errorf("diff untracked %q: %w", name, err))
			}
		}
		patch.Write(out)
	}
	store, err := sprintStoreDir()
	if err != nil {
		return fail(err)
	}
	path := filepath.Join(store, "reaped", fmt.Sprintf("%s-%d.patch", run.Repo, run.ID))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fail(err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".reaped-*.patch")
	if err != nil {
		return fail(err)
	}
	defer os.Remove(tmp.Name())
	data := []byte(patch.String())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fail(err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		return fail(err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fail(err)
	}
	read, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(read, data) {
		return fail(fmt.Errorf("verify patch %s: %v", path, err))
	}
	if pushErr != nil {
		return "patch " + path + " (push failed: " + pushErr.Error() + ")", nil
	}
	return "patch " + path, nil
}

// HourlyStallLine counts the steward's stall entries over the last hour.
func HourlyStallLine(now time.Time) (string, error) {
	dir, err := sprintStoreDir()
	if err != nil {
		return "", err
	}
	q, err := loadWeaveQueue(dir)
	if err != nil {
		return "", err
	}
	found, acted, reaped := 0, 0, 0
	for _, s := range q.Stories {
		for _, c := range s.Thread {
			if c.Author != stallAuthor || now.Sub(c.At) > time.Hour || c.At.After(now) {
				continue
			}
			switch c.Kind {
			case stallTell, stallNudge:
				found++
				acted++
			case stallWait:
				found++
			case stallReaped:
				acted++
				reaped++
			}
		}
	}
	return fmt.Sprintf("stalls in the last hour: found %d, acted on %d, reaped %d", found, acted, reaped), nil
}
