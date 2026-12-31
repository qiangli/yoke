package ask

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// OwnerYesFor is how long an unused yes stays good, and how long a question waits.
const OwnerYesFor = 15 * time.Minute

// OwnerYes asks the owner one yes-or-no question and waits for the answer. No
// agent can give it: the risk tag keeps it off every delegate, and an answer an
// agent recorded on the owner's words does not count. One yes opens one
// operation: it is spent here, before the caller goes on. A caller that was cut
// off while waiting asks again and gets the same question or its fresh answer.
func OwnerYes(ctx context.Context, key, title string, asked func(Request)) (string, error) {
	// Another question is another order, even under the same command.
	r, err := openOwnerQuestion(key+"\x00"+title, title)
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
				if err := spendYes(r.ID); err != nil {
					return "", fmt.Errorf("the yes to request %s was used already, so nothing was done; run the same command again to ask again: %w", r.ID, err)
				}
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

func openOwnerQuestion(key, title string) (Request, error) {
	rows, err := ListApprovals()
	if err != nil {
		return Request{}, err
	}
	for _, r := range rows {
		if !r.IsNeed() || r.Approval.Need.Key != key || yesSpent(r.ID) || r.Approval.Need.Title != sanitizePrompt(title) || time.Since(r.Created) > OwnerYesFor {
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
	if r.Approval.Need.Key != key || r.Approval.Need.Title != sanitizePrompt(title) {
		return r, errors.New("another question is open in its place, so it is not used")
	}
	return r, nil
}

const spentFile = "spent"

func yesSpent(id string) bool {
	_, err := os.Stat(filepath.Join(requestDir(id), spentFile))
	return err == nil
}

// spendYes succeeds once for each request, whoever comes first.
func spendYes(id string) error {
	f, err := os.OpenFile(filepath.Join(requestDir(id), spentFile), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	return f.Close()
}

// ownerDecided: the person answered it, at a terminal or on a checked page.
func ownerDecided(d Decision) bool {
	return d.By == needHuman() && d.OnBehalfOf == "" && d.Instruction == "" &&
		(d.Via == ViaHuman || d.Via == ViaBoard || d.Via == ViaRemote || d.Via == ViaChat)
}
