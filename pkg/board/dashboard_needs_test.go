// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

package board

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/ask"
)

// The decisions gauge is fed one reading per request that waits on the
// person's decision. A report waits on nobody's decision: with five reports
// and one decision in the store, the gauge reads one, and a report that carries
// a risk, which the card asks about, makes it two.
func TestDecisionsGaugeCountsRealRequestsOnly(t *testing.T) {
	// Who holds a request comes from the seats and delegations of this computer;
	// without a home of its own the test counts what the developer set up.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_STEWARD_DIR", filepath.Join(home, "steward"))
	t.Setenv("BASHY_SPRINT", "")
	t.Setenv("WEAVE_STORY", "")
	t.Setenv(ask.DirEnv, t.TempDir())
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	t.Setenv("BASHY_PRINCIPAL", "olivia")
	t.Setenv("BASHY_AGENT", "intake-agent")
	raise := func(spec ask.NeedSpec) {
		t.Helper()
		if _, err := ask.RaiseNeed(spec); err != nil {
			t.Fatal(err)
		}
	}
	for _, title := range []string{"Report one", "Report two", "Report three", "Report four", "Report five"} {
		raise(ask.NeedSpec{Kind: ask.NeedTriage, Title: title})
	}
	raise(ask.NeedSpec{Kind: ask.NeedDecision, Title: "Which track?",
		Options: []ask.ApprovalOption{{ID: "first"}, {ID: "second"}}, Recommend: "second"})
	// A report that carries a risk is not cleared with the others: the card
	// asks for an answer to it, so the gauge counts it as well.
	raise(ask.NeedSpec{Kind: ask.NeedTriage, Title: "Report with a risk", Risk: []string{"security"}})
	pending, err := ask.PendingNeeds()
	if err != nil {
		t.Fatal(err)
	}
	if got := needsAges(pending, time.Now()); len(got) != 2 {
		t.Fatalf("the decisions gauge reads %d requests, want the decision and the report with a risk", len(got))
	}
}
