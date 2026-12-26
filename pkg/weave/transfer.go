package weave

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/spf13/cobra"
)

// Offers live on the existing sprint cards. One queue transaction moves
// every seat, or none if a reviewer or session changed during the read.
type reviewOffer struct {
	ID      string    `json:"id"`
	From    string    `json:"from"`
	Start   string    `json:"start"`
	To      string    `json:"to"`
	ToStart string    `json:"to_start"`
	Count   int       `json:"count"`
	Until   time.Time `json:"until"`
}

func (s *weaveStory) transferStatus(now time.Time) string {
	if s.Offer == nil {
		return ""
	}
	if !now.Before(s.Offer.Until) {
		return "Transfer not confirmed. Current supervisor retained. Ask the supervisor to retry."
	}
	return "Waiting for the new supervisor to confirm the brief"
}

var errTransfer = errors.New("no matching live supervision handoff. Check bashy sprint board and bashy chat sessions")

func supervisedBy(s *weaveStory, p bus.ProvenCaller) bool {
	return s != nil && (sprintColumnOpen(s.Column) || s.Column == "backlog") && s.Reviewer != "" && p.Session != "" && p.Start != "" && s.ReviewerSession == p.Session && s.ReviewerStart == p.Start
}
func offerReview(q *weaveQueue, from, to bus.ProvenCaller, brief string, now time.Time) (string, error) {
	if from.Session == to.Session || to.Session == "" || to.Start == "" || strings.TrimSpace(brief) == "" {
		return "", errTransfer
	}
	var group []*weaveStory
	for _, s := range q.Stories {
		if !supervisedBy(s, from) {
			continue
		}
		if s.Lease != nil && s.Lease.Holder == to.Session || s.AssignedManager == to.Session {
			return "", errTransfer
		}
		group = append(group, s)
	}
	if len(group) == 0 {
		return "", errTransfer
	}
	offer := &reviewOffer{ID: rand.Text(), From: from.Session, Start: from.Start, To: to.Session, ToStart: to.Start, Count: len(group), Until: now.Add(10 * time.Minute)}
	for _, s := range group {
		s.Offer = offer
	}
	return offer.ID, nil
}
func confirmReview(q *weaveQueue, p bus.ProvenCaller, id string, now time.Time) error {
	var group []*weaveStory
	var offer *reviewOffer
	for _, s := range q.Stories {
		if s == nil || s.Offer == nil || s.Offer.ID != id {
			continue
		}
		o := s.Offer
		if p.Session != o.To || p.Start != o.ToStart || !now.Before(o.Until) || !supervisedBy(s, bus.ProvenCaller{Session: o.From, Start: o.Start}) || s.Lease != nil && s.Lease.Holder == p.Session {
			return errTransfer
		}
		offer = o
		group = append(group, s)
	}
	if offer == nil || len(group) != offer.Count {
		return errTransfer
	}
	for _, s := range q.Stories {
		if supervisedBy(s, bus.ProvenCaller{Session: offer.From, Start: offer.Start}) && (s.Offer == nil || s.Offer.ID != id) {
			return errTransfer
		}
	}
	for _, s := range group {
		s.Reviewer, s.ReviewerSession, s.ReviewerStart = p.Session, p.Session, p.Start
		if s.Plan != nil {
			s.Plan.Judge = p.Session
		}
		s.Offer = nil
		weaveStoryAppend(s, p.Session, kindStage, "confirmed supervision brief from "+offer.From)
	}
	return nil
}

func todayMember(name string) (bus.ProvenCaller, error) {
	dir, err := agentpool.DefaultDir()
	if err != nil {
		return bus.ProvenCaller{}, err
	}
	_, sessions, err := (&agentpool.Pool{Dir: dir}).Inventory()
	if err != nil {
		return bus.ProvenCaller{}, err
	}
	sessions, err = agentpool.TodaySessions(sessions)
	if err != nil {
		return bus.ProvenCaller{}, err
	}
	for _, x := range sessions {
		if x.Agent.Name != name {
			continue
		}
		c, ok, err := room.Find(x.ID)
		if err == nil && ok && c.ID == x.ID && c.HolderStart != "" && !c.Turn.Active(time.Now()) {
			return bus.ProvenCaller{Session: c.ID, Start: c.HolderStart}, nil
		}
	}
	return bus.ProvenCaller{}, errTransfer
}

func newTransferCmd() *cobra.Command {
	var member, brief, confirm string
	cmd := &cobra.Command{Use: "transfer", Short: "Offer all your open supervision seats to a Today member, or confirm reading the brief", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		caller, err := bus.ProveCaller()
		if err != nil || caller.Session == "" || caller.Start == "" {
			return errTransfer
		}
		dir, err := sprintStoreDir()
		if err != nil {
			return err
		}
		if confirm != "" && member == "" && brief == "" {
			if err = withWeaveQueueLock(dir, func(q *weaveQueue) error { return confirmReview(q, caller, confirm, time.Now()) }); err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"confirmed": true, "owner_mail": "bashy meet dm assistant inbox --json"})
		}
		if confirm != "" || member == "" || strings.TrimSpace(brief) == "" {
			return fmt.Errorf("use bashy sprint transfer --to MEMBER --brief 'open, decided and waiting'")
		}
		target, err := todayMember(member)
		if err != nil {
			return err
		}
		var message, id string
		err = withWeaveQueueLock(dir, func(q *weaveQueue) error {
			id, err = offerReview(q, caller, target, brief, time.Now())
			if err != nil {
				return err
			}
			var numbers []string
			for _, s := range q.Stories {
				if s != nil && s.Offer != nil && s.Offer.ID == id {
					numbers = append(numbers, fmt.Sprintf("#%d", s.ID))
				}
			}
			message = "Supervision of " + strings.Join(numbers, ", ") + ". After reading this brief confirm with bashy sprint transfer --confirm " + id + ". For owner updates use bashy meet dm assistant say --json -- 'TEXT'. Brief: " + brief
			if len(message) > bus.MaxCoordinationBodyBytes {
				return fmt.Errorf("shorten the brief and retry bashy sprint transfer --to %s --brief TEXT", member)
			}
			return nil
		})
		if err != nil {
			return err
		}
		if err = bus.SendReview(caller.Session, target.Session, "supervision", message); err != nil {
			cleanup := withWeaveQueueLock(dir, func(q *weaveQueue) error { cancelOffer(q, id); return nil })
			return fmt.Errorf("brief delivery unconfirmed. Check bashy sprint board and bashy chat sessions: %w", errors.Join(err, cleanup))
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"waiting": true, "member": member})
	}}
	cmd.Flags().StringVar(&member, "to", "", "Today member name")
	cmd.Flags().StringVar(&brief, "brief", "", "what is open, decided and waiting")
	cmd.Flags().StringVar(&confirm, "confirm", "", "offer from a brief you have read")
	cmd.Flags().Bool("json", true, "emit JSON")
	return cmd
}

// A late send failure must never cancel a more recent handoff.
func cancelOffer(q *weaveQueue, id string) {
	for _, s := range q.Stories {
		if s != nil && s.Offer != nil && s.Offer.ID == id {
			s.Offer = nil
		}
	}
}
