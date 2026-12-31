package ask

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// OwnerYesFor is how long an unused yes stays good, and how long a question waits.
const OwnerYesFor = 15 * time.Minute

// OwnerYes asks the owner one yes-or-no question and waits for the answer. No
// agent can give it: the risk tag keeps it off every delegate, and an answer an
// agent recorded on the owner's words does not count. used names the request
// that was spent before, so one yes opens one operation. A caller that was cut
// off while waiting asks again and gets the same question or its fresh answer.
func OwnerYes(ctx context.Context, key, title, used string, asked func(Request)) (string, error) {
	r, err := openOwnerQuestion(key, title, used)
	if err != nil {
		return "", err
	}
	if asked != nil {
		asked(r)
	}
	ctx, cancel := context.WithDeadline(ctx, r.Created.Add(OwnerYesFor))
	defer cancel()
	for {
		if d, ok := LoadDecision(r.ID); ok {
			if ownerDecided(d) && d.Allowed() {
				return r.ID, nil
			}
			if d.Allowed() {
				return "", fmt.Errorf("request %s was answered by an agent; only the owner's own yes counts", r.ID)
			}
			return "", fmt.Errorf("the owner said no (request %s); nothing was done", r.ID)
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("the owner has not answered request %s, so nothing was done; run the same command again to go on waiting", r.ID)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func openOwnerQuestion(key, title, used string) (Request, error) {
	rows, err := ListApprovals()
	if err != nil {
		return Request{}, err
	}
	for _, r := range rows {
		if !r.IsNeed() || r.Approval.Need.Key != key || r.ID == used || r.Approval.Need.Title != title || time.Since(r.Created) > OwnerYesFor {
			continue
		}
		if d, ok := LoadDecision(r.ID); !ok || ownerDecided(d) && d.Allowed() {
			return r, nil
		}
	}
	r, err := RaiseNeed(NeedSpec{Kind: NeedApproval, Title: title, Key: key, Urgency: "urgent", Risk: []string{"access"}, At: "owner", TTL: OwnerYesFor})
	if err != nil {
		return r, fmt.Errorf("the owner could not be asked: %w", err)
	}
	if !r.IsNeed() || len(nonDelegableRisk(r.Approval.Need.Risk)) == 0 {
		return r, errors.New("the question could be answered by an agent, so it is not used")
	}
	return r, nil
}

// ownerDecided: the person answered it, at a terminal or on a checked page.
func ownerDecided(d Decision) bool {
	return d.By == needHuman() && d.OnBehalfOf == "" && d.Instruction == "" &&
		(d.Via == ViaHuman || d.Via == ViaBoard || d.Via == ViaRemote || d.Via == ViaChat)
}
