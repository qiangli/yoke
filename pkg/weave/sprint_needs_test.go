package weave

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/ask"
)

func TestReaperClimbsApprovalWithNoWeaveQueue(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv(ask.DirEnv, t.TempDir())
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	t.Setenv("BASHY_PRINCIPAL", "olivia")
	t.Setenv("BASHY_APPROVE_HOP_URGENT", "1ns")
	teamDir := filepath.Join(home, "team")
	if err := os.MkdirAll(teamDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(teamDir, "roles.json"), []byte(`{"assistant":"assistant-agent"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := ask.RaiseNeed(ask.NeedSpec{Kind: ask.NeedInfo, Title: "Needs review", FromRole: "steward", Urgency: "urgent"})
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Approval.Need.CurrentLink; got != "assistant" {
		t.Fatalf("initial link = %s, want assistant", got)
	}
	if _, err := weaveReapQueue(t.TempDir(), "", ""); err != nil {
		t.Fatal(err)
	}
	r, err = ask.Load(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	n := r.Approval.Need
	if n.CurrentLink != "owner" || n.Hops[len(n.Hops)-1].Why != "climbed-timeout" {
		t.Fatalf("route after the sweep: %+v", n.RequestRoute)
	}
}

func TestRenderSprintNeedsListsOpenRequests(t *testing.T) {
	t.Setenv(ask.DirEnv, t.TempDir())
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	t.Setenv("BASHY_PRINCIPAL", "olivia")
	if _, err := ask.RaiseNeed(ask.NeedSpec{Kind: ask.NeedDecision, Title: "Ship the hotfix?", Sprint: "741"}); err != nil {
		t.Fatal(err)
	}
	if _, err := ask.RaiseNeed(ask.NeedSpec{Kind: ask.NeedInfo, Title: "Other sprint", Sprint: "700"}); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	renderSprintNeeds(&b, &weaveStory{ID: 741})
	out := b.String()
	if !strings.Contains(out, "NEEDS YOU:  1 open request") || !strings.Contains(out, "decision: Ship the hotfix?") ||
		!strings.Contains(out, "olivia") || strings.Contains(out, "Other sprint") {
		t.Fatalf("sprint needs block:\n%s", out)
	}
	b.Reset()
	renderSprintNeeds(&b, &weaveStory{ID: 9})
	if b.Len() != 0 {
		t.Fatalf("a sprint with no requests must print nothing: %q", b.String())
	}
}
