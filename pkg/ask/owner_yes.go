package ask

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// OwnerYesFor is how long an unused yes stays good, measured from the answer.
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
	ctx, cancel := context.WithDeadline(ctx, r.Expires)
	defer cancel()
	for {
		if d, ok := LoadDecision(r.ID); ok {
			if ownerDecided(d) && d.Allowed() {
				if !freshOwnerAnswer(r, d, time.Now()) {
					return "", ownerWaitError(r, time.Now())
				}
				if ctx.Err() != nil {
					return "", ownerWaitError(r, time.Now())
				}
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
			return "", ownerWaitError(r, time.Now())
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
		if !r.IsNeed() || r.Approval.Need.Key != key || yesSpent(r.ID) || r.Approval.Need.Title != sanitizePrompt(title) {
			continue
		}
		if d, ok := LoadDecision(r.ID); !ok && time.Now().Before(r.Expires) || ok && ownerDecided(d) && d.Allowed() && freshOwnerAnswer(r, d, time.Now()) {
			return r, nil
		}
	}
	r, err := RaiseNeed(NeedSpec{Kind: NeedApproval, Title: title, Key: key, Urgency: "urgent", Risk: []string{"access"}, At: "owner", TTL: DefaultApprovalTTL})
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

func freshOwnerAnswer(r Request, d Decision, now time.Time) bool {
	return !d.At.Before(r.Created) && d.At.Before(r.Expires) && !d.At.After(now) && now.Before(d.At.Add(OwnerYesFor)) && now.Before(r.Expires)
}

func ownerWaitError(r Request, now time.Time) error {
	if !now.Before(r.Expires) {
		return fmt.Errorf("request %s expired. Nothing was done. Running the command again asks a new question", r.ID)
	}
	if _, ok := LoadDecision(r.ID); ok {
		return fmt.Errorf("waiting for request %s ended without using its answer. Nothing was done", r.ID)
	}
	return fmt.Errorf("request %s is still open until %s. Nothing was done. Run the same command before then to check it again", r.ID, r.Expires.Local().Format(time.RFC1123))
}
