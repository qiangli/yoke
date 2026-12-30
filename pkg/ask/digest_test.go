package ask

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDecideNeedDigestExpiryAndProposedBy(t *testing.T) {
	t.Setenv("BASHY_ASK_DIR", t.TempDir())
	t.Setenv("BASHY_AGENT", "")
	t.Setenv("BASHY_AGENT_ID", "")
	t.Setenv("WEAVE_AGENT", "")
	t.Setenv("BASHY_PRINCIPAL", "")
	prevDetect := detectAgentTool
	detectAgentTool = func() (string, bool) { return "", false }
	defer func() { detectAgentTool = prevDetect }()

	deadline := time.Date(2026, 12, 31, 18, 0, 0, 0, time.UTC)
	req, err := RaiseNeed(NeedSpec{
		Kind:     NeedApproval,
		Title:    "Deploy release 1.2?",
		Options:  []ApprovalOption{{ID: "ship", Name: "Ship now"}, {ID: "hold", Name: "Hold"}},
		Risk:     []string{"Deploy", "security"},
		Deadline: deadline,
		Key:      "test-digest-1",
	})
	if err != nil {
		t.Fatalf("RaiseNeed: %v", err)
	}

	snap, err := InspectNeed(req.ID, time.Now().UTC())
	if err != nil {
		t.Fatalf("InspectNeed: %v", err)
	}
	if snap.Digest == "" || len(snap.Digest) != 64 {
		t.Fatalf("expected 64-hex digest, got %q", snap.Digest)
	}
	if snap.Digest != NeedDigest(req) {
		t.Fatalf("snapshot digest %q != NeedDigest %q", snap.Digest, NeedDigest(req))
	}
	if snap.Title != "Deploy release 1.2?" || len(snap.Options) != 2 || len(snap.Risks) != 2 {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	wantLocal := deadline.In(time.Local).Format("Mon, Jan 2, 2006 at 3:04 PM MST")
	if snap.DeadlineLocal != wantLocal {
		t.Fatalf("DeadlineLocal = %q, want %q", snap.DeadlineLocal, wantLocal)
	}

	// Mutating any displayed field must change the digest.
	checkMut := func(name string, mut func(*Request)) {
		t.Helper()
		cp := req
		a := *req.Approval
		n := *req.Approval.Need
		a.Options = append([]ApprovalOption(nil), req.Approval.Options...)
		n.Risk = append([]string(nil), req.Approval.Need.Risk...)
		a.Need = &n
		cp.Approval = &a
		mut(&cp)
		if NeedDigest(cp) == snap.Digest {
			t.Errorf("mutating %s did not change NeedDigest", name)
		}
	}
	checkMut("title", func(r *Request) { r.Approval.Need.Title = "Deploy release 1.3?" })
	checkMut("description/question", func(r *Request) { r.Approval.Need.Question = "Different description" })
	checkMut("option id", func(r *Request) { r.Approval.Options[0].ID = "ship-v2" })
	checkMut("option label", func(r *Request) { r.Approval.Options[0].Name = "Ship immediately" })
	checkMut("asker", func(r *Request) { r.Approval.Need.From = "other-agent" })
	checkMut("risks", func(r *Request) { r.Approval.Need.Risk = append(r.Approval.Need.Risk, "money") })
	checkMut("deadline", func(r *Request) { r.Approval.Need.Deadline = deadline.Add(time.Hour) })

	// Expired proposal must be refused even with matching digest.
	if _, err := Decide(req.ID, Decision{Verdict: VerdictAllow, OptionID: "ship", ProposedBy: "Claude"}, DecideOpts{
		Via:        ViaBoard,
		Caller:     Caller{Human: req.Approval.Need.Human},
		NeedDigest: snap.Digest,
		ExpiresAt:  time.Now().UTC().Add(-time.Second),
	}); !errors.Is(err, ErrProposalExpired) {
		t.Fatalf("expired proposal err = %v, want ErrProposalExpired", err)
	}

	// Mismatched digest must be refused atomically.
	if _, err := Decide(req.ID, Decision{Verdict: VerdictAllow, OptionID: "ship", ProposedBy: "Claude"}, DecideOpts{
		Via:        ViaBoard,
		Caller:     Caller{Human: req.Approval.Need.Human},
		NeedDigest: strings.Repeat("0", 64),
		ExpiresAt:  time.Now().UTC().Add(5 * time.Minute),
	}); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("mismatched digest err = %v, want ErrDigestMismatch", err)
	}

	// Agent (even with --on-instruction) still cannot answer this risky request.
	t.Setenv("BASHY_AGENT", "assistant-bot")
	if _, err := Decide(req.ID, Decision{Verdict: VerdictAllow, OptionID: "ship"}, DecideOpts{
		Instruction: "owner said ship it",
	}); !errors.Is(err, ErrNotYours) {
		t.Fatalf("agent --on-instruction err = %v, want ErrNotYours", err)
	}
	t.Setenv("BASHY_AGENT", "")

	// Valid owner confirmation with matching digest and future expiry succeeds and records both By and ProposedBy.
	if _, err := Decide(req.ID, Decision{Verdict: VerdictAllow, OptionID: "ship", ProposedBy: "Claude\nDuet"}, DecideOpts{
		Via:        ViaBoard,
		Caller:     Caller{Human: req.Approval.Need.Human},
		NeedDigest: snap.Digest,
		ExpiresAt:  time.Now().UTC().Add(5 * time.Minute),
	}); err != nil {
		t.Fatalf("owner confirm failed: %v", err)
	}

	dec, ok := LoadDecision(req.ID)
	if !ok {
		t.Fatal("decision not stored")
	}
	if dec.By != req.Approval.Need.Human {
		t.Fatalf("By = %q, want %q", dec.By, req.Approval.Need.Human)
	}
	if dec.ProposedBy != "Claude Duet" {
		t.Fatalf("ProposedBy = %q, want %q", dec.ProposedBy, "Claude Duet")
	}
	if dec.OptionID != "ship" || dec.Verdict != VerdictAllow {
		t.Fatalf("unexpected decision: %+v", dec)
	}

	// Second confirm must fail with ErrDecided (single-use).
	if _, err := Decide(req.ID, Decision{Verdict: VerdictAllow, OptionID: "ship", ProposedBy: "Claude"}, DecideOpts{
		Via:        ViaBoard,
		Caller:     Caller{Human: req.Approval.Need.Human},
		NeedDigest: snap.Digest,
		ExpiresAt:  time.Now().UTC().Add(5 * time.Minute),
	}); !errors.Is(err, ErrDecided) {
		t.Fatalf("second confirm err = %v, want ErrDecided", err)
	}
}
