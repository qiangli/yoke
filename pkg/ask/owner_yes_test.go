package ask

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOwnerYes(t *testing.T) {
	t.Setenv("BASHY_ASK_DIR", t.TempDir())
	t.Setenv("BASHY_HOME", t.TempDir())
	answer := func(d Decision) func(Request) {
		return func(r Request) {
			if len(nonDelegableRisk(r.Approval.Need.Risk)) == 0 {
				t.Error("an agent could answer this")
			}
			d.At = time.Now()
			if err := writeTestDecision(r.ID, d); err != nil {
				t.Error(err)
			}
		}
	}
	owner := needHuman()
	page := &PersonAnswer{Name: owner, Way: PersonWayPage}
	id, err := OwnerYes(context.Background(), "k", "Stop?", answer(Decision{Verdict: VerdictAllow, By: owner, Via: ViaBoard, Person: page}))
	if err != nil {
		t.Fatal(err)
	}
	if spendYes(id) == nil {
		t.Error("the yes was not spent")
	}
	short, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	// Another order in between does not make the first yes good again.
	if _, err := OwnerYes(context.Background(), "k", "Go on?", answer(Decision{Verdict: VerdictAllow, By: owner, Via: ViaBoard, Person: page})); err != nil {
		t.Fatal(err)
	}
	if again, err := OwnerYes(short, "k", "Stop?", nil); err == nil {
		t.Errorf("a used yes opened it again: %s", again)
	}
	// The stop is still waiting for its answer; a cancel gets its own question.
	var cancelID string
	if _, err := OwnerYes(context.Background(), "k", "Cancel?", func(r Request) {
		cancelID = r.ID
		if r.Approval.Need.Title != "Cancel?" {
			t.Errorf("the cancel got the question %q", r.Approval.Need.Title)
		}
		answer(Decision{Verdict: VerdictAllow, By: owner, Via: ViaBoard, Person: page})(r)
	}); err != nil {
		t.Fatal(err)
	}
	if again, err := OwnerYes(short, "k", "Stop?", nil); err == nil || cancelID == "" {
		t.Errorf("the yes to a cancel opened the stop: %s", again)
	}
	// A caller that was cut off while waiting finds the answer that came later.
	late, stop := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer stop()
	var open Request
	if _, err := OwnerYes(late, "k", "Restart?", func(r Request) { open = r }); err == nil {
		t.Fatal("no answer was taken as yes")
	}
	answer(Decision{Verdict: VerdictAllow, By: owner, Via: ViaBoard, Person: page})(open)
	if again, err := OwnerYes(context.Background(), "k", "Restart?", nil); err != nil || again != open.ID {
		t.Errorf("%s %v", again, err)
	}
	for name, d := range map[string]Decision{
		"no":             {Verdict: VerdictDeny, By: owner, Via: ViaBoard, Person: page},
		"on instruction": {Verdict: VerdictAllow, By: "agent", OnBehalfOf: owner, Via: ViaInstruction, Instruction: "yes"},
		"delegate":       {Verdict: VerdictAllow, By: "agent", OnBehalfOf: owner, Via: ViaDelegate},
		"another agent":  {Verdict: VerdictAllow, By: "agent", Via: ViaHuman},
	} {
		if _, err := OwnerYes(context.Background(), "k-"+strings.ReplaceAll(name, " ", "-"), "Stop?", answer(d)); err == nil {
			t.Errorf("%s was taken as the owner's yes", name)
		}
	}
}

// TestOwnerYesTakesPageAndTerminalOnly: the yes counts when the owner gave it
// themselves on the page or at the terminal. An answer on another way, and one
// without the record, stays as it was recorded and does not open the order.
func TestOwnerYesTakesPageAndTerminalOnly(t *testing.T) {
	t.Setenv("BASHY_ASK_DIR", t.TempDir())
	t.Setenv("BASHY_HOME", t.TempDir())
	owner := needHuman()
	n := 0
	try := func(d Decision) (Request, Decision, error) {
		t.Helper()
		n++
		var asked Request
		_, err := OwnerYes(context.Background(), fmt.Sprintf("way-%d", n), "Stop?", func(r Request) {
			asked = r
			d.Verdict, d.By, d.At = VerdictAllow, owner, time.Now()
			if err := writeTestDecision(r.ID, d); err != nil {
				t.Error(err)
			}
		})
		kept, _ := LoadDecision(asked.ID)
		return asked, kept, err
	}
	for _, c := range []struct {
		via, way string
	}{{ViaBoard, PersonWayPage}, {ViaHuman, PersonWayTerminal}} {
		if _, _, err := try(Decision{Via: c.via, Person: &PersonAnswer{Name: owner, Way: c.way}}); err != nil {
			t.Errorf("the owner's own yes on way %s was not taken: %v", c.way, err)
		}
	}
	for name, d := range map[string]Decision{
		"another host":            {Via: ViaRemote, Person: &PersonAnswer{Name: owner, Way: PersonWayRemote}},
		"a paired chat":           {Via: ViaChat, Person: &PersonAnswer{Name: owner, Way: PersonWayChat}},
		"no record, via board":    {Via: ViaBoard},
		"no record, via human":    {Via: ViaHuman},
		"no record, via remote":   {Via: ViaRemote},
		"no record, via chat":     {Via: ViaChat},
		"an unknown way":          {Via: ViaBoard, Person: &PersonAnswer{Name: owner, Way: "board"}},
		"another person's record": {Via: ViaBoard, Person: &PersonAnswer{Name: "mallory", Way: PersonWayPage}},
	} {
		r, kept, err := try(d)
		if err == nil {
			t.Errorf("%s was taken as the owner's yes", name)
		}
		if kept.Verdict != VerdictAllow || kept.Via != d.Via || yesSpent(r.ID) {
			t.Errorf("%s: the answer did not stay as recorded, or a yes was spent: %+v", name, kept)
		}
	}
}

func writeTestDecision(id string, d Decision) error {
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(requestDir(id), decisionFile), b, 0o600)
}

func TestTeamOrderQuestionLifetime(t *testing.T) {
	t.Setenv("BASHY_ASK_DIR", t.TempDir())
	t.Setenv("BASHY_HOME", t.TempDir())
	ctx, cancel := context.WithCancel(t.Context())
	var r Request
	_, err := OwnerYes(ctx, "team:stop", "Stop?", func(req Request) { r = req; cancel() })
	if err == nil || !strings.Contains(err.Error(), "still open") || r.Expires.Sub(r.Created) != 24*time.Hour {
		t.Fatal(r.Expires.Sub(r.Created), err)
	}
	age := func(d time.Duration) {
		r.Created = time.Now().Add(-d)
		r.Expires = r.Created.Add(24 * time.Hour)
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(requestDir(r.ID), requestFile), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	age(2 * time.Hour)
	again, err := openOwnerQuestion("team:stop\x00Stop?", "Stop?")
	if err != nil || again.ID != r.ID {
		t.Fatal("lost still-open question", err)
	}
	if err := writeTestDecision(r.ID, Decision{At: time.Now().Add(-16 * time.Minute), By: needHuman(), Via: ViaBoard, Verdict: VerdictAllow, Person: &PersonAnswer{Name: needHuman(), Way: PersonWayPage}}); err != nil {
		t.Fatal(err)
	}
	next, err := openOwnerQuestion("team:stop\x00Stop?", "Stop?")
	if err != nil || next.ID == r.ID {
		t.Fatal("old yes accepted", err)
	}
	r = next
	age(25 * time.Hour)
	if !strings.Contains(ownerWaitError(r, time.Now()).Error(), "new question") {
		t.Fatal("misleading expiry")
	}
	if err := writeTestDecision(r.ID, Decision{At: time.Now(), By: needHuman(), Via: ViaBoard, Verdict: VerdictAllow, Person: &PersonAnswer{Name: needHuman(), Way: PersonWayPage}}); err != nil {
		t.Fatal(err)
	}
	next, err = openOwnerQuestion("team:stop\x00Stop?", "Stop?")
	if err != nil || next.ID == r.ID {
		t.Fatal("late approval accepted", err)
	}
}
