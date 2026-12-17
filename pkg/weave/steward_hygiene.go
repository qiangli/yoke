package weave

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/otelquery"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/shape/state"
	"github.com/qiangli/yoke/pkg/steward"
	todopkg "github.com/qiangli/yoke/pkg/todo"
	"github.com/spf13/cobra"
)

// The steward's hygiene duty (S914 W3, first iteration of 566ad7154d78):
// (1) a sprint whose stories are all closed is ended — by its manager when
// one holds it (told once), else by the steward through `sprint end`, with
// the reason; (2) the water mark (open stories in sprints above a setting's
// days of closed-per-day) and the growth trigger (work opened with nothing
// delivered over the window), both from the marks query; (3) on either, new
// sprint starts are held and ONE item goes upward with the numbers and a
// proposed list; nothing is moved; (4) the hourly line.

const (
	hygieneCloseReady = "close-ready"
	waterMarkNeedKey  = "water-mark"
	proposalLimit     = 10
)

type HygieneOptions struct {
	Now time.Time
	// MarkDays and Window default to ask.WaterMarkSettings.
	MarkDays float64
	Window   time.Duration
	// Marks reads the marks query; default the board reader (W1).
	Marks func(from, now time.Time) (otelquery.Marks, error)
	// Steward is the registered name the steward acts as; default the held
	// steward seat's holder.
	Steward string
	// End ends a finished sprint; default takes the free lease as Steward and
	// runs `sprint end`, so every closure gate it applies still applies.
	End func(ctx context.Context, id int64, reason string) error
	// Tell messages a sprint's manager; Raise posts the one item upward.
	Tell  func(to, body string) error
	Raise func(title string, refs []string) error
}

type HygieneReport struct {
	OpenSprints  int      `json:"open_sprints"`
	ClosedToday  int      `json:"closed_today"`
	ReadyToClose int      `json:"ready_to_close"`
	Ended        int      `json:"ended"`
	Mark         bool     `json:"mark"`
	Trigger      bool     `json:"trigger"`
	Item         string   `json:"item,omitempty"`
	Lines        []string `json:"lines,omitempty"`
}

// Line is the hourly line.
func (r HygieneReport) Line() string {
	raised := "none"
	switch {
	case r.Mark && r.Trigger:
		raised = "mark and trigger"
	case r.Mark:
		raised = "mark"
	case r.Trigger:
		raised = "trigger"
	}
	return fmt.Sprintf("open sprints %d, closed today %d, ready to close %d, raised: %s", r.OpenSprints, r.ClosedToday, r.ReadyToClose, raised)
}

func (o *HygieneOptions) defaults() {
	if o.Now.IsZero() {
		o.Now = time.Now().UTC()
	}
	days, window := ask.WaterMarkSettings()
	if o.MarkDays <= 0 {
		o.MarkDays = days
	}
	if o.Window <= 0 {
		o.Window = window
	}
	if o.Marks == nil {
		o.Marks = ReadMarks
	}
	if o.Steward == "" {
		o.Steward = stewardSeatHolder()
	}
	if o.End == nil {
		steward := o.Steward
		o.End = func(ctx context.Context, id int64, reason string) error {
			return endSprintAsSteward(ctx, steward, id, reason)
		}
	}
	if o.Tell == nil {
		o.Tell = weaveSupervisionSend
	}
	if o.Raise == nil {
		o.Raise = raiseWaterMark
	}
}

// WaterMark evaluates the mark and the trigger on one marks record.
func WaterMark(m otelquery.Marks, days float64) (mark, trigger bool) {
	return float64(m.OpenInSprints) > days*m.ClosedPerDay, m.Opened > 0 && m.Delivered == 0
}

// NewStartsHeld reports whether the steward holds new sprint starts now, and
// why; the supervise duty asks before it leases a manager for a new sprint.
func NewStartsHeld(now time.Time) (bool, string, error) {
	days, window := ask.WaterMarkSettings()
	m, err := otelquery.ReadMarksFor(window, now)
	if err != nil {
		return false, "", err
	}
	mark, trigger := WaterMark(m, days)
	return mark || trigger, waterMarkNumbers(m, days, window), nil
}

func waterMarkNumbers(m otelquery.Marks, days float64, window time.Duration) string {
	return fmt.Sprintf("%d open stories in %d open sprints against %.1f closed/day (mark %.0f days = %.0f); opened %d, delivered %d over %s",
		m.OpenInSprints, m.OpenSprints, m.ClosedPerDay, days, days*m.ClosedPerDay, m.Opened, m.Delivered, roundDur(window))
}

// StewardHygiene runs one pass.
func StewardHygiene(ctx context.Context, o HygieneOptions) (HygieneReport, error) {
	var r HygieneReport
	o.defaults()
	dir, err := sprintStoreDir()
	if err != nil {
		return r, err
	}
	q, err := loadWeaveQueue(dir)
	if err != nil {
		return r, err
	}
	home, err := state.Home()
	if err != nil {
		return r, fmt.Errorf("steward hygiene: %w; check BASHY_HOME with bashy inspect context", err)
	}
	y, mo, d := o.Now.Date()
	var tells []int64
	for _, s := range q.Stories {
		if s.Column == "done" {
			if u := s.UpdatedAt.UTC(); u.Year() == y && u.Month() == mo && u.Day() == d {
				r.ClosedToday++
			}
			continue
		}
		r.OpenSprints++
		if n, open, err := sprintStoryCounts(s); err != nil || n == 0 || open > 0 {
			continue
		}
		r.ReadyToClose++
		if !state.AutoEnabled(home) {
			if err := state.ProposeAt(home, "end-sprint", fmt.Sprintf("sprint %d", s.ID), "every story is closed"); err != nil {
				r.Lines = append(r.Lines, err.Error())
			}
			continue
		}
		holder := ""
		if s.Lease != nil && s.seat().Live(o.Now) == role.LivenessLive {
			holder = strings.TrimSpace(s.Lease.Holder)
		}
		if holder != "" {
			// (1) The manager ends its own sprint; tell it once.
			if lastStewardEntry(s, hygieneCloseReady, "") == nil {
				tells = append(tells, s.ID)
				body := fmt.Sprintf("sprint #%d: every story is closed; end it with bashy sprint end %d", s.ID, s.ID)
				if err := o.Tell(holder, body); err != nil {
					r.Lines = append(r.Lines, fmt.Sprintf("sprint #%d: tell %s: %v", s.ID, holder, err))
				}
			}
			continue
		}
		reason := "ended by the steward: every story is closed and no manager holds the sprint"
		if err := o.End(ctx, s.ID, reason); err != nil {
			r.Lines = append(r.Lines, fmt.Sprintf("sprint #%d ready to close but not ended: %v", s.ID, err))
			continue
		}
		r.Ended++
		r.OpenSprints--
		r.ReadyToClose--
		r.ClosedToday++
		r.Lines = append(r.Lines, fmt.Sprintf("sprint #%d %s", s.ID, reason))
	}
	if len(tells) > 0 {
		if err := withWeaveQueueLock(dir, func(q *weaveQueue) error {
			for _, id := range tells {
				if card := findWeaveStory(q, id); card != nil {
					weaveStoryAppendEntry(card, weaveComment{Author: stallAuthor, Kind: hygieneCloseReady, Body: "every story is closed; the manager was told to end the sprint"})
				}
			}
			return nil
		}); err != nil {
			return r, err
		}
	}

	// (2)-(3) The water mark and the growth trigger.
	m, err := o.Marks(o.Now.Add(-o.Window), o.Now)
	if err != nil {
		return r, err
	}
	m.ClosedPerDay = float64(m.Closed) / o.Window.Hours() * 24
	r.Mark, r.Trigger = WaterMark(m, o.MarkDays)
	if !r.Mark && !r.Trigger {
		return r, nil
	}
	q, err = loadWeaveQueue(dir)
	if err != nil {
		return r, err
	}
	why := "open work is over the water mark"
	if !r.Mark {
		why = "work was opened with nothing delivered"
	} else if r.Trigger {
		why += " and work was opened with nothing delivered"
	}
	park, merge, unsprint := waterMarkProposal(q, o.Now.Add(-o.Window))
	r.Item = fmt.Sprintf("New sprint starts held: %s. %s. Proposed (nothing moved): park sprints [%s]; merge sprints [%s]; unsprint stories [%s].",
		why, waterMarkNumbers(m, o.MarkDays, o.Window), strings.Join(park, " "), strings.Join(merge, " "), strings.Join(unsprint, " "))
	if err := o.Raise(r.Item, nil); err != nil {
		r.Lines = append(r.Lines, "water mark item not raised: "+err.Error())
	}
	return r, nil
}

// sprintStoryCounts counts the sprint's stories and the open ones, from the
// same stores `sprint end`'s closure audit reads.
func sprintStoryCounts(s *weaveStory) (total, open int, err error) {
	for _, root := range sprintDeclaredStoryRoots(s) {
		items, err := todopkg.List(todopkg.RepoStore(root), "")
		if err != nil {
			return 0, 0, err
		}
		for _, it := range items {
			if it.Sprint != s.ID {
				continue
			}
			total++
			if !todopkg.IsClosed(it.Status) {
				open++
			}
		}
	}
	return total, open, nil
}

// waterMarkProposal lists, oldest first: open sprints with no acceptance in
// the window (park), open sprints with one or two open stories (merge), and
// the not-started stories of the park candidates (unsprint).
func waterMarkProposal(q *weaveQueue, from time.Time) (park, merge, unsprint []string) {
	open := []*weaveStory{}
	for _, s := range q.Stories {
		if s.Column != "done" {
			open = append(open, s)
		}
	}
	sort.SliceStable(open, func(i, j int) bool { return open[i].ID < open[j].ID })
	for _, s := range open {
		accepted := false
		for _, c := range s.Thread {
			if f := strings.Fields(c.Body); len(f) > 2 && f[1] == "accepted" && f[2] == "story" && !c.At.Before(from) {
				accepted = true
			}
		}
		_, n, _ := sprintStoryCounts(s)
		ref := "#" + strconv.FormatInt(s.ID, 10)
		if !accepted && len(park) < proposalLimit {
			park = append(park, ref)
			for _, root := range sprintDeclaredStoryRoots(s) {
				items, _ := todopkg.List(todopkg.RepoStore(root), "")
				for _, it := range items {
					if it.Sprint == s.ID && (it.Status == todopkg.StatusReady || it.Status == todopkg.StatusTodo) && len(unsprint) < proposalLimit {
						unsprint = append(unsprint, shortSprintStoryID(it.ID))
					}
				}
			}
		} else if n > 0 && n <= 2 && len(merge) < proposalLimit {
			merge = append(merge, ref)
		}
	}
	return park, merge, unsprint
}

// raiseWaterMark is the ONE upward item: a pending need deduplicated by key.
func raiseWaterMark(title string, refs []string) error {
	_, err := ask.RaiseNeed(ask.NeedSpec{Kind: ask.NeedDecision, At: "owner", Key: waterMarkNeedKey, Title: title, Refs: refs})
	return err
}

// endSprintAsSteward takes the sprint's free lease under the steward's own
// registered name, then runs the existing `sprint end` as that holder: only
// a sprint's manager may end it, and the steward becomes that manager.
func endSprintAsSteward(ctx context.Context, steward string, id int64, reason string) error {
	if strings.TrimSpace(steward) == "" {
		return fmt.Errorf("no steward seat is held on this host to end it as; take one with bashy steward start, or end it as its manager with bashy sprint take %d --owner NAME then bashy sprint end %d", id, id)
	}
	sid := strconv.FormatInt(id, 10)
	if err := runSprintVerb(ctx, newWeaveStoryTakeCmd(), sid, "--owner", steward); err != nil {
		return fmt.Errorf("take as %s: %w", steward, err)
	}
	return runSprintVerb(ctx, newSprintEndCmd(), sid, "--note", reason)
}

func runSprintVerb(ctx context.Context, cmd *cobra.Command, args ...string) error {
	var errb bytes.Buffer
	cmd.SetOut(io.Discard)
	cmd.SetErr(&errb)
	cmd.SilenceUsage = true
	cmd.SetArgs(args)
	if err := cmd.ExecuteContext(ctx); err != nil {
		if s := strings.TrimSpace(errb.String()); s != "" {
			return fmt.Errorf("%w: %s", err, s)
		}
		return err
	}
	return nil
}

// stewardSeatHolder is the held steward seat's holder name, or "".
func stewardSeatHolder() string {
	dir, err := steward.DefaultSeatDir()
	if err != nil || strings.TrimSpace(dir) == "" {
		return ""
	}
	if _, err := os.Stat(dir); err != nil {
		return ""
	}
	st, err := steward.Open(dir)
	if err != nil {
		return ""
	}
	view, err := st.Status(time.Now())
	if err != nil || view.Authority.Vacant {
		return ""
	}
	return strings.TrimSpace(view.Authority.Holder.Name)
}
