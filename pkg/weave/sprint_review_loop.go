package weave

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/issue"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/room"
	todopkg "github.com/qiangli/yoke/pkg/todo"
	"github.com/spf13/cobra"
)

// fileSprintReviewItem files one backlog item for a review that asks for
// changes. Best effort and bounded; intake only files, it never dispatches,
// nudges or repairs. The story path keeps no structured findings list, so
// the verdict line is the evidence there; the run path records defects.
func fileSprintReviewItem(s *weaveStory, storyID, reviewer, verdict string, findings []string) error {
	if s == nil {
		return nil
	}
	if verdict == "approve" && len(findings) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, _, err := todopkg.ResolveStore(todopkg.DefaultOwner, false, true, "")
	if err != nil {
		return fmt.Errorf("resolve host todo store for review filing: %w; fix: run bashy todo list --user", err)
	}
	reporter := reviewer
	if reporter == "" {
		if r, err := bus.ResolveAuthoredActor(""); err == nil {
			reporter = r
		} else {
			reporter = todopkg.DefaultOwner
		}
	}
	story := storyID
	if story == "" {
		story = "unknown-story"
	}
	ev := strings.Join(findings, ", ")
	if ev == "" {
		ev = fmt.Sprintf("verdict %s (no structured findings recorded for this review)", verdict)
	}
	title := s.Title
	if title == "" {
		title = "untitled"
	}
	text := fmt.Sprintf("Sprint #%d %q review of story %s by %s: verdict %s; findings: %s",
		s.ID, title, story, reviewer, verdict, ev)
	sig := fmt.Sprintf("review:%d:%s:%s", s.ID, story, reviewer)
	_, err = issue.File(ctx, store, issue.Issue{
		Source: "review", Kind: issue.KindBug, Text: text, Reporter: reporter,
		Tier: "owner", Signature: sig,
	})
	if err != nil {
		return fmt.Errorf("file review backlog item for sprint #%d story %s: %w; fix: run bashy feedback request --kind bug --source review --signature %s %q", s.ID, story, err, sig, text)
	}
	return nil
}

// deliverSprintHandoff steers only a seat this command has just leased. Any
// other session is steered when the caller may, and otherwise gets mail.
func deliverSprintHandoff(cmd *cobra.Command, id int64, from, to, brief string, leased bool) error {
	body := fmt.Sprintf("sprint #%d handoff: %s", id, brief)
	var status string
	if c, ok, err := room.Find(to); err != nil {
		return fmt.Errorf("%w but the new manager was not found: %w", ErrHandoffRecorded, err)
	} else if ok && (c.ID == to || c.Nick == to) && chat.SteerableCard(c) {
		steer := steerChecked
		if leased {
			steer = chat.SteerSystem
		} else if maySteer(c) != nil {
			steer = nil
		}
		if steer != nil {
			rec, err := steer(c.ID, from, body)
			if err != nil {
				return fmt.Errorf("%w but steer failed: %w", ErrHandoffRecorded, err)
			}
			status = rec.TurnStatus()
		}
	}
	if status == "" {
		if len(body) > bus.MaxCoordinationBodyBytes {
			body = fmt.Sprintf("sprint #%d handoff: you are the next manager; read the brief with bashy sprint show %d", id, id)
		}
		if _, err := bus.Send(bus.SendRequest{From: from, To: to, Topic: sprintTopic(id), Body: body}); err != nil {
			return fmt.Errorf("%w but delivery failed: %w", ErrHandoffRecorded, err)
		}
		status = "sent by mb; pending: check with bashy chat sessions"
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "handoff to %s: %s\n", to, status)
	return nil
}

func sprintReviewerHolder(seat string) string {
	if holder, ok := bus.RoleHolderFor(seat); ok {
		return holder
	}
	return seat
}

// The launcher can name the conversation instead of the seat it took.
// Use the holder only for the same instance and owning session recorded by
// take. An unrelated caller must never inherit the sprint owner's identity.
func sprintReviewActor(s *weaveStory) (string, bool) {
	if lease := s.Lease; lease != nil && lease.Instance != "" {
		instance, session := sprintLeaseIdentity()
		if strings.EqualFold(instance, lease.Instance) && session == lease.Session {
			return lease.Holder, true
		}
	}
	return weaveConductorIdentity("")
}

// The manager is whoever holds the sprint's lease: a caller presenting the
// lease token is the manager, and so is the session the lease names. There is
// one check, not a token check followed by a second identity match.
func requireSprintManager(s *weaveStory) error {
	if s.Lease == nil || strings.TrimSpace(s.Lease.Holder) == "" {
		return fmt.Errorf("sprint #%d needs a manager lease; run bashy sprint take %d --owner AGENT", s.ID, s.ID)
	}
	if sprintLeaseTokenPresented(s) {
		return nil
	}
	actor, known := sprintReviewActor(s)
	if !known || !strings.EqualFold(s.Lease.Holder, actor) {
		return fmt.Errorf("only sprint #%d's current manager %s may record acceptance or end the sprint (caller %s); contact them with bashy mb send %s MESSAGE, or take the seat with bashy sprint take %d --owner AGENT --force", s.ID, s.Lease.Holder, actor, s.Lease.Holder, s.ID)
	}
	return nil
}

// Only review-result writes this field. Comments, including ones with kind
// "review", cannot populate it. Author and StoryID live on the thread entry.
type sprintReviewVerdict struct {
	Vendor  string `json:"vendor"`
	Verdict string `json:"verdict"`
	Run     string `json:"run,omitempty"`
	// Commit is the candidate the reviewer reviewed (review-result
	// --commit REPO@SHA).
	Commit string `json:"commit,omitempty"`
}

type sprintReviewAssignment struct {
	Agent    string `json:"agent"`
	Instance string `json:"instance"`
	Run      int64  `json:"run"`
}

// sprintReviewRunAgent names the fleet reviewer this process is, when
// `sprint review` launched it for the story: the latest review assignment
// since the delivery records the run's instance. It links the verdict to the
// reviewer run for the record; it is not a proof of identity.
func sprintReviewRunAgent(s *weaveStory, story string) string {
	uuid, ok := principal.SelfInstanceUUID()
	if !ok || story == "" {
		return ""
	}
	short := shortSprintStoryID(story)
	for i := len(s.Thread) - 1; i >= 0; i-- {
		c := s.Thread[i]
		if c.submitsStory(story) || c.storyDeliveryBoundary(short) {
			break
		}
		if r := c.ReviewRun; r != nil && c.StoryID == story {
			if r.Instance == uuid {
				return r.Agent
			}
			break
		}
	}
	return ""
}

func sprintReviewCommand(id int64, story, worker string) string {
	if a, tool, model, err := fleetCatalog().Binding(worker); err == nil {
		return fmt.Sprintf("bashy sprint review %d %s --author %s --author-band %d --exclude-tool %s", id, story, a.MatrixKey(), min(5, max(3, model.Band)), tool.Name)
	}
	return fmt.Sprintf("bashy sprint review %d %s --author TOOL:MODEL --author-band BAND --exclude-tool TOOL", id, story)
}

// A verdict belongs only to the delivery preceding it in the locked thread.
// Never recover a verdict from comment text or the per-run scoring records.
func requireSprintReviewer(s *weaveStory, story, worker, remoteBinding string) error {
	cat := fleetCatalog()
	binding := remoteBinding
	var vendorName string
	band := 3
	if binding == "" {
		author, tool, model, err := cat.Binding(worker)
		if err == nil {
			binding, vendorName, band = author.MatrixKey(), tool.Name, model.Band
			worker = author.Name
		}
	} else if name, model, ok := strings.Cut(binding, ":"); ok && model != "" {
		if tool, found := cat.Tool(name); found {
			vendorName = tool.Name
			binding = tool.Name + ":" + model
		}
	}
	if vendorName == "" {
		return fmt.Errorf("cannot resolve author binding for %s; check bashy agent show %s and request review with bashy sprint review %d %s --author TOOL:MODEL --author-band BAND --exclude-tool TOOL", worker, worker, s.ID, story)
	}
	short := shortSprintStoryID(story)
	// Newest first, within the delivery round. A verdict recorded after the
	// latest submission counts as always. One recorded before it counts only
	// when it names the commit that submission names: a review on the branch
	// before the push, of exactly what was then submitted.
	submitted, seenSubmit, otherCommit := "", false, false
	for i := len(s.Thread) - 1; i >= 0; i-- {
		c := s.Thread[i]
		if c.storyDeliveryBoundary(short) {
			break
		}
		if c.submitsStory(story) {
			if !seenSubmit {
				seenSubmit, submitted = true, c.Commit
			}
			continue
		}
		v := c.Review
		if c.Kind != "review" || c.StoryID != story || v == nil || c.Author == "" || strings.EqualFold(c.Author, worker) {
			continue
		}
		if v.Run != "" {
			if linked, ok := sprintReviewRunStory(s, v.Run); !ok || linked != story {
				continue
			}
		}
		if seenSubmit && !sameReviewCommit(v.Commit, submitted) {
			otherCommit = otherCommit || v.Verdict == "approve"
			continue
		}
		if v.Verdict == "request-changes" {
			break
		}
		if v.Verdict == "approve" && v.Vendor != "" && !strings.EqualFold(vendorName, v.Vendor) {
			return nil
		}
	}
	if events, e := sprintAssignReadEvents(); e == nil {
		band = seatBand(band, events, binding).Band
	}
	if otherCommit {
		want := submitted
		if want == "" {
			want = "REPO@SHA"
		}
		return fmt.Errorf("story %s: the approval recorded before the submission names a different commit than the one submitted (%s), so it does not count; review the submitted commit and record it with bashy sprint review-result %d --story %s --verdict approve --commit %s, or request review with bashy sprint review %d %s --author %s --author-band %d --exclude-tool %s", story, want, s.ID, story, want, s.ID, story, binding, min(5, max(3, band)), vendorName)
	}
	return fmt.Errorf("story %s needs approval from a different vendor than %s; request review with bashy sprint review %d %s --author %s --author-band %d --exclude-tool %s", story, worker, s.ID, story, binding, min(5, max(3, band)), vendorName)
}

// sameReviewCommit reports whether a verdict's commit and a submission's
// commit name the same candidate: REPO@SHA or SHA, an abbreviation of at
// least 7 hex digits matching the full hash, and the repos equal when both
// name one. Either one empty never matches.
func sameReviewCommit(a, b string) bool {
	split := func(v string) (repo, sha string) {
		v = strings.ToLower(strings.TrimSpace(v))
		if r, h, ok := strings.Cut(v, "@"); ok {
			return r, h
		}
		return "", v
	}
	ra, ha := split(a)
	rb, hb := split(b)
	if len(ha) < 7 || len(hb) < 7 || (ra != "" && rb != "" && ra != rb) {
		return false
	}
	for _, r := range ha + hb {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return false
		}
	}
	return strings.HasPrefix(ha, hb) || strings.HasPrefix(hb, ha)
}

func sprintReviewRunStory(s *weaveStory, run string) (string, bool) {
	var story string
	found := false
	for _, r := range s.Runs {
		if fmt.Sprintf("%s#%d", r.Repo, r.ID) == run {
			if found {
				return "", false
			}
			story, found = r.Story, true
		}
	}
	return story, found
}

func wakeSprintReviewer(cmd *cobra.Command, id int64, from, to, body string) {
	if to == "" {
		return
	}
	// A standing reviewer saved before a role change must not turn a
	// submission or stall into an automatic request to a host coordinator.
	if role, _ := deliverySeat(sprintReviewerHolder(to)); role != "" {
		fmt.Fprintf(cmd.ErrOrStderr(), "sprint #%d: the %s was not notified. Choose an independent reviewer with bashy sprint review %d or escalate.\n", id, role, id)
		return
	}
	if err := bus.SendReview(from, to, sprintTopic(id), body); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "sprint #%d: reviewer %s NOT notified (%v); retry with bashy mb send %s\n", id, to, err, to)
	}
}
