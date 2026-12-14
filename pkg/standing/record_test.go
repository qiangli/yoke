package standing

import (
	"crypto/ed25519"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/feed"
)

func testFeedKey(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	key, err := feed.LoadOrCreateKey(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func measuredWork() Work {
	return Work{ID: "story-1", Owner: "creator", Seat: "agent:builder", Vendor: "vendor", Model: "first", Peer: "reviewer", Source: "review", Artifact: "project/pull/1", Score: 1}
}

func TestStandingRequiresIndependentSigners(t *testing.T) {
	r := Record{Work: measuredWork()}
	peer, owner := testFeedKey(t), testFeedKey(t)
	if r.Sign(r.Work.Owner, owner) == nil {
		t.Fatal("worker originated rating")
	}
	if err := r.Sign(r.Work.Peer, peer); err != nil {
		t.Fatal(err)
	}
	if r.Verify() == nil {
		t.Fatal("one signature verified")
	}
	if out, err := Select([]Record{r}, r.Work.Owner, r.Work.Seat, nil); err != nil || len(out) != 0 {
		t.Fatalf("one signature counted: %v %v", out, err)
	}
	if r.Sign(r.Work.Owner, peer) == nil {
		t.Fatal("same key counted twice")
	}
	if err := r.Sign(r.Work.Owner, owner); err != nil {
		t.Fatal(err)
	}
	if err := r.Verify(); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*Work){
		func(w *Work) { w.Score = 0.5 },
		func(w *Work) { w.Artifact += "x" },
		func(w *Work) { w.Model += "x" },
		func(w *Work) { w.Vendor += "x" },
		func(w *Work) { w.Seat += "x" },
		func(w *Work) { w.Owner += "x" },
	} {
		changed := r
		mutate(&changed.Work)
		if err := changed.Verify(); err == nil || !strings.Contains(err.Error(), "request a fresh copy") {
			t.Errorf("tamper error: %v", err)
		}
	}
	other := Record{Work: r.Work}
	if err := other.Sign(r.Work.Peer, testFeedKey(t)); err != nil {
		t.Fatal(err)
	}
	other.Signatures = append(other.Signatures, r.Signatures[1])
	if other.Verify() == nil {
		t.Fatal("countersignature reused after evaluator substitution")
	}
	r.Signatures[1].Pubkey += "\n"
	if r.Verify() == nil {
		t.Fatal("noncanonical public key accepted")
	}
}

func TestStandingSeatHistoryAndReaderTrust(t *testing.T) {
	peer, owner := testFeedKey(t), testFeedKey(t)
	sign := func(w Work) Record {
		t.Helper()
		r := Record{Work: w}
		if err := r.Sign(w.Peer, peer); err != nil {
			t.Fatal(err)
		}
		if err := r.Sign(w.Owner, owner); err != nil {
			t.Fatal(err)
		}
		return r
	}
	w := measuredWork()
	first := sign(w)
	w.Model = "second"
	conflict := sign(w)
	w.ID = "story-2"
	second := sign(w)
	otherSeat := w
	otherSeat.Seat = "agent:other"
	otherOwner := w
	otherOwner.Owner = "another"
	known := map[string]string{w.Peer: first.Signatures[0].Pubkey}
	got, err := Select([]Record{first, second, first, sign(otherSeat), sign(otherOwner)}, w.Owner, w.Seat, known)
	if err != nil || len(got) != 2 || got[0].Work.Model != "first" || got[1].Work.Model != "second" {
		t.Fatalf("seat history: %+v %v", got, err)
	}
	if !got[0].Signers[0].Known || got[0].Signers[1].Known {
		t.Fatal("trusted the wrong owner")
	}
	bad := first
	bad.Work.Model = "tampered"
	got, err = Select([]Record{bad, second}, w.Owner, w.Seat, known)
	if err != nil || len(got) != 1 || got[0].Work != second.Work {
		t.Fatalf("lost valid work: %+v %v", got, err)
	}
	var result selection
	if got, err := result.selectRecords([]Record{first, first, second, conflict, first}, w.Owner, w.Seat, known); err != nil || len(got) != 1 || got[0].Work != second.Work || result.Causes["conflicting work"] != 4 {
		t.Fatal("conflicting copies counted")
	}
	known[w.Peer] = first.Signatures[1].Pubkey
	if got, err := Select([]Record{first}, w.Owner, w.Seat, known); err != nil || len(got) != 0 {
		t.Fatal("trusted a known name under a different key")
	}
}

func TestStandingNativeScoreScales(t *testing.T) {
	for _, tc := range []struct {
		source string
		score  float64
		valid  bool
	}{
		{"review", 0, false}, {"review", .5, true}, {"review", 1, true}, {"review", 2, false},
		{"benchmark", 0, true}, {"benchmark", 1, false}, {"benchmark", 2, true}, {"benchmark", -1, false},
		{"rating", 1, false},
	} {
		w := measuredWork()
		w.Source, w.Score = tc.source, tc.score
		if err := (Record{Work: w}).Validate(); (err == nil) != tc.valid {
			t.Errorf("%s %v: %v", tc.source, tc.score, err)
		}
	}
}
