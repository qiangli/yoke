package ask

import (
	"context"
	"encoding/json"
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
	id, err := OwnerYes(context.Background(), "k", "Stop?", "", answer(Decision{Verdict: VerdictAllow, By: owner, Via: ViaBoard}))
	if err != nil {
		t.Fatal(err)
	}
	// Cut off before use: the same yes is found. Once used, it is not.
	if again, err := OwnerYes(context.Background(), "k", "Stop?", "", nil); err != nil || again != id {
		t.Errorf("%s %v", again, err)
	}
	short, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if again, err := OwnerYes(short, "k", "Stop?", id, nil); err == nil {
		t.Errorf("a used yes opened it again: %s", again)
	}
	for name, d := range map[string]Decision{
		"no":             {Verdict: VerdictDeny, By: owner, Via: ViaBoard},
		"on instruction": {Verdict: VerdictAllow, By: "agent", OnBehalfOf: owner, Via: ViaInstruction, Instruction: "yes"},
		"delegate":       {Verdict: VerdictAllow, By: "agent", OnBehalfOf: owner, Via: ViaDelegate},
		"another agent":  {Verdict: VerdictAllow, By: "agent", Via: ViaHuman},
	} {
		if _, err := OwnerYes(context.Background(), "k-"+strings.ReplaceAll(name, " ", "-"), "Stop?", "", answer(d)); err == nil {
			t.Errorf("%s was taken as the owner's yes", name)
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
