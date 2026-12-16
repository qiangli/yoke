package weave

import (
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

func requireSprintManager(s *weaveStory) error {
	if s.Lease == nil || strings.TrimSpace(s.Lease.Holder) == "" {
		return fmt.Errorf("sprint #%d needs a manager lease; run bashy sprint take %d --owner AGENT", s.ID, s.ID)
	}
	actor, known := sprintReviewActor(s)
	if !known || !strings.EqualFold(s.Lease.Holder, actor) {
		return fmt.Errorf("only sprint #%d's current manager %s may record acceptance or end the sprint (caller %s); contact them with bashy mb send %s MESSAGE", s.ID, s.Lease.Holder, actor, s.Lease.Holder)
	}
	return nil
}

// Only review-result writes this field. Comments, including ones with kind
// "review", cannot populate it. Author and StoryID live on the thread entry.
type sprintReviewVerdict struct {
	Vendor  string `json:"vendor"`
	Verdict string `json:"verdict"`
	Run     string `json:"run,omitempty"`
}

func verifiedSprintReviewer(requested string) (string, string, error) {
	name, _ := weaveConductorIdentity("")
	cat := fleetCatalog()
	a, tool, _, err := cat.Binding(name)
	if err != nil || tool.Name == "" {
		return "", "", fmt.Errorf("review requires a registered agent session; check bashy agent whoami")
	}
	if requested != "" && !strings.EqualFold(requested, a.Name) {
		return "", "", fmt.Errorf("cannot record a verdict for %s as %s; run bashy sprint review-result from the reviewer's session", requested, a.Name)
	}
	card, ok := bus.VerifiedAgentSession(a.Name)
	if !ok {
		return "", "", fmt.Errorf("no verified live session for %s; run bashy inbox --as %s --watch in the reviewer's session", a.Name, a.Name)
	}
	if card.Tool != "" {
		bound, found := cat.Tool(card.Tool)
		if !found || bound.Name != tool.Name {
			return "", "", fmt.Errorf("reviewer session binding mismatch; inspect bashy agent show %s", a.Name)
		}
	}
	return a.Name, tool.Name, nil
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
	for i := len(s.Thread) - 1; i >= 0; i-- {
		c := s.Thread[i]
		if c.submitsStory(story) || c.storyDeliveryBoundary(short) {
			break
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
	return fmt.Errorf("story %s needs approval from a different vendor than %s; request review with bashy sprint review %d %s --author %s --author-band %d --exclude-tool %s", story, worker, s.ID, story, binding, min(5, max(3, band)), vendorName)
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
	if err := bus.SendReview(from, to, sprintTopic(id), body); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "sprint #%d: reviewer %s NOT notified (%v); retry with bashy mb send %s\n", id, to, err, to)
	}
}
