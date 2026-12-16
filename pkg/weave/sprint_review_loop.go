package weave

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/spf13/cobra"
)

func deliverSprintHandoff(cmd *cobra.Command, id int64, from, to, brief string) error {
	body := fmt.Sprintf("sprint #%d handoff: %s", id, brief)
	var status string
	if c, ok, err := room.Find(to); err != nil {
		return err
	} else if ok && (c.ID == to || c.Nick == to) && chat.SteerableCard(c) {
		rec, err := chat.Steer(c.ID, from, body)
		if err != nil {
			return fmt.Errorf("handoff recorded but steer failed: %w", err)
		}
		status = rec.TurnStatus()
	} else {
		if _, err := bus.Send(bus.SendRequest{From: from, To: to, Topic: sprintTopic(id), Body: body}); err != nil {
			return fmt.Errorf("handoff recorded but delivery failed: %w", err)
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

// A sprint ends under its manager. Story approvals were checked individually
// before closure. Preserve the existing unowned end path for unboxed cards.
func requireSprintManager(s *weaveStory) error {
	actor, known := sprintReviewActor(s)
	if s.Lease != nil && (!known || !strings.EqualFold(s.Lease.Holder, actor)) {
		return fmt.Errorf("only sprint #%d's current manager %s may record acceptance or end the sprint (caller %s)", s.ID, s.Lease.Holder, actor)
	}
	return nil
}

// Read the latest verdict for this delivery only. A review assignment, prose
// comment, or an approval from before a resubmission is not a verdict.
func requireSprintReviewer(s *weaveStory, story, worker, remoteBinding string) error {
	cat := fleetCatalog()
	// Remote workers have a verified offer in the circle ticket instead
	// of a local fleet entry.
	binding := remoteBinding
	vendorName, _, _ := strings.Cut(binding, ":")
	band := 3
	if binding == "" {
		author, tool, model, err := cat.Binding(worker)
		if err != nil {
			return fmt.Errorf("cannot resolve author binding for %s: %w; request review with bashy sprint review %d %s --author TOOL:MODEL --author-band BAND --exclude-tool TOOL", worker, err, s.ID, story)
		}
		binding, vendorName, band = author.MatrixKey(), tool.Name, model.Band
	}
	short := shortSprintStoryID(story)
	for i := len(s.Thread) - 1; i >= 0; i-- {
		c := s.Thread[i]
		if c.submitsStory(story) || c.storyDeliveryBoundary(short) {
			break
		}
		if c.Kind != "review" {
			continue
		}
		var v struct{ Run, Reviewer, Verdict string }
		if json.Unmarshal([]byte(c.Body), &v) != nil {
			continue
		}
		if c.StoryID != "" {
			if c.StoryID != story || !strings.EqualFold(c.Author, v.Reviewer) {
				continue
			}
		} else {
			// Existing review-result --run entries are recorded by the
			// manager for the linked run, which can be in another repo.
			linked := false
			for _, r := range s.Runs {
				if r.Story == story && fmt.Sprintf("%s#%d", r.Repo, r.ID) == v.Run {
					linked = true
					break
				}
			}
			if !linked || !recordedRunVerdict(s.ID, v.Run, v.Reviewer, v.Verdict) {
				continue
			}
		}
		if v.Verdict == "request-changes" {
			break
		}
		if v.Verdict != "approve" || strings.EqualFold(worker, v.Reviewer) {
			continue
		}
		_, vendor, _, bindErr := cat.Binding(v.Reviewer)
		if bindErr == nil && vendorName != "" && !strings.EqualFold(vendorName, vendor.Name) {
			return nil
		}
	}
	if events, e := sprintAssignReadEvents(); e == nil {
		band = seatBand(band, events, binding).Band
	}
	return fmt.Errorf("story %s needs approval from a different vendor than %s; request review with bashy sprint review %d %s --author %s --author-band %d --exclude-tool %s", story, worker, s.ID, story, binding, min(5, max(3, band)), vendorName)
}

// A free-form sprint comment can also have kind "review". Verify legacy
// run events against the record written by review-result --run.
func recordedRunVerdict(id int64, run, reviewer, verdict string) bool {
	file, err := sprintPlantedRead(id)
	if err != nil {
		return false
	}
	for _, record := range file.Records {
		if record.Run == run && record.Reviewer == reviewer && record.Verdict == verdict {
			return true
		}
	}
	return false
}

func wakeSprintReviewer(cmd *cobra.Command, id int64, from, to, body string) {
	if to == "" {
		return
	}
	if err := bus.SendReview(from, to, sprintTopic(id), body); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "sprint #%d: reviewer %s NOT notified (%v); retry with bashy mb send %s\n", id, to, err, to)
	}
}
