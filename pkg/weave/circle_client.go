package weave

import (
	"crypto/rand"
	"errors"
	"fmt"
	"strings"

	"github.com/qiangli/yoke/pkg/agentpool"
	todopkg "github.com/qiangli/yoke/pkg/todo"
	"github.com/spf13/cobra"
)

func requestCircle(cmd *cobra.Command, id int64, circle, to, vendor, story, brief, reviewer string) (string, string, string, error) {
	s, err := sprintOwnerSnapshot(id)
	if err != nil {
		return "", "", "", err
	}
	actor, known := weaveConductorIdentity("")
	if !known || s.Lease == nil || s.Lease.Holder != actor || strings.HasPrefix(s.PoolLease, "circle:") || s.Reviewer != "" && !strings.EqualFold(s.Reviewer, reviewer) {
		return "", "", "", errors.New("circle handoff requires current conductor and designated reviewer")
	}
	if err = sprintUnansweredGate(s, "hand off"); err != nil {
		return "", "", "", err
	}
	if story == "" {
		rows, err := loadBoardTodos([]*weaveStory{s}, false)
		if err != nil {
			return "", "", "", err
		}
		if len(rows[0]) != 1 {
			return "", "", "", errors.New("select a story with --todo")
		}
		story = rows[0][0].ID
	}
	_, it, err := resolveSprintStoryFor(s, "", story)
	if err != nil {
		return "", "", "", err
	}
	if !sprintColumnOpen(s.Column) || todopkg.IsClosed(it.Status) || it.Assignee != "" {
		return "", "", "", errors.New("circle handoff needs an unclaimed open story on an active sprint")
	}
	if err = preflightStoryClaimLedger(); err != nil {
		return "", "", "", err
	}
	band, err := sprintPoolBand(to)
	if err != nil {
		return "", "", "", err
	}
	pool, err := openSprintPool(cmd)
	if err != nil {
		return "", "", "", err
	}
	links, err := circleLinks(pool.Dir)
	if err != nil {
		return "", "", "", err
	}
	var causes []error
	for _, l := range links {
		if l.Circle != circle {
			continue
		}
		relay, err := relayFor(l, false)
		if err != nil {
			return "", "", "", err
		}
		res, err := relay.call(cmd.Context(), circleMessage{Op: "offers", Band: band, Vendor: vendor})
		if err != nil {
			causes = append(causes, err)
			continue
		}
		var best *agentpool.Offer
		for _, a := range res.Offers {
			if a.Band >= band && (best == nil || strings.EqualFold(vendor, a.Tool)) {
				best = &a
			}
		}
		if best == nil {
			continue
		}
		q := circleMessage{Op: "lease", Offer: *best, Story: it.ID, Sprint: id, Brief: brief}
		m, err := relay.call(cmd.Context(), q)
		if err != nil {
			return "", "", "", err
		}
		if m.Lease == "" || m.Seat == "" || m.Branch == "" || m.Story != it.ID || m.Sprint != id || m.Offer.Binding != best.Binding {
			return "", "", "", errors.New("invalid circle lease receipt")
		}
		ref := "circle:" + rand.Text()
		if err = saveCircle(pool.Dir, "lease", ref, circleTicket{Host: l.Peer, Member: l.Self, Circle: circle, Job: m}); err != nil {
			_, cancelErr := relay.call(cmd.Context(), circleMessage{Op: "release", Lease: m.Lease})
			return "", "", "", errors.Join(err, cancelErr)
		}
		fmt.Fprintf(cmd.ErrOrStderr(), "Remote %s:%s on %s, review branch %s\n", best.Tool, best.Model, l.Peer, m.Branch)
		return m.Seat + "@" + l.Peer, ref, it.ID, nil
	}
	return "", "", "", errors.Join(append(causes, fmt.Errorf("no qualifying member capacity in %s", circle))...)
}
