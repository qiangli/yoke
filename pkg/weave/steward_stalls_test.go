package weave

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/shape/state"
)

// S914 W2 (85a1b1c696d7); the names are asserted by the S913 chain
// contract (bashy shapeware/chain-of-command A-37..43).

type stallRig struct {
	t       *testing.T
	dir     string
	now     time.Time
	mgr     StallSeat
	workers []StallSeat
	tells   []string
	upward  []string
	saved   []string
	stopped int
	order   []string
	reclaim int
	busy    string
}

func newStallRig(t *testing.T, s *weaveStory) *stallRig {
	t.Helper()
	g := newStallBoard(t, s)
	if err := state.SetAuto(os.Getenv("BASHY_HOME"), true); err != nil {
		t.Fatal(err)
	}
	return g
}

func newStallBoard(t *testing.T, s *weaveStory) *stallRig {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("BASHY_SPRINT_DIR", dir)
	t.Setenv("BASHY_HOME", t.TempDir())
	if err := saveWeaveQueue(dir, &weaveQueue{Stories: []*weaveStory{s}}); err != nil {
		t.Fatal(err)
	}
	// Thread entries are stamped with the real clock; passes run at offsets from it.
	now := time.Now().UTC()
	return &stallRig{t: t, dir: dir, now: now, mgr: StallSeat{Agent: "mgr", Producing: true, LastOutput: now.Add(-time.Minute)}}
}

func (g *stallRig) pass(at time.Time) StallReport {
	g.t.Helper()
	r, err := StewardStalls(context.Background(), StewardStallOptions{
		Now: at, Window: 30 * time.Minute,
		Seats:    func(int64, string) (StallSeat, []StallSeat) { return g.mgr, g.workers },
		Tell:     func(to, body string) error { g.tells = append(g.tells, to+": "+body); return nil },
		Upward:   func(body string) error { g.upward = append(g.upward, body); return nil },
		InFlight: func([]string) (string, bool) { return g.busy, g.busy != "" },
		SaveWork: func(run sprintRun) (string, error) {
			g.saved = append(g.saved, run.Repo)
			g.order = append(g.order, "save")
			return "pushed agent/weave-issue-3", nil
		},
		StopOwner: func(context.Context, *weaveStory) error { g.stopped++; g.order = append(g.order, "stop"); return nil },
		Reclaim: func([]string) (int, error) {
			g.reclaim++
			g.order = append(g.order, "reclaim")
			return 1, nil
		},
	})
	if err != nil {
		g.t.Fatal(err)
	}
	return r
}

func (g *stallRig) card() *weaveStory {
	g.t.Helper()
	q, err := loadWeaveQueue(g.dir)
	if err != nil {
		g.t.Fatal(err)
	}
	return q.Stories[0]
}

func (g *stallRig) entries(kind string) []weaveComment {
	var out []weaveComment
	for _, c := range g.card().Thread {
		if c.Author == stallAuthor && c.Kind == kind {
			out = append(out, c)
		}
	}
	return out
}

func doingSprint() *weaveStory {
	return &weaveStory{ID: 7, Column: "doing", Lease: &weaveStoryLease{Holder: "mgr", At: time.Now()},
		Runs: []sprintRun{{Repo: "demo", ID: 3}},
		Thread: []weaveComment{
			{Kind: "submit", Author: "w1", Body: "w1 submitted story aaaa0001 for merge/closure"},
			{Kind: "decision", Author: "mgr", Body: "mgr accepted story aaaa0001: ok"},
			{Kind: "submit", Author: "w1", Body: "w1 submitted story bbbb0002 for merge/closure"},
		}}
}

func TestStewardReportsWorkerStall(t *testing.T) {
	g := newStallRig(t, doingSprint())
	g.workers = []StallSeat{{Agent: "w1", LastOutput: g.now.Add(-time.Hour)}}
	r := g.pass(g.now)
	if r.Found != 1 || r.Acted != 1 || len(g.entries(stallTell)) != 1 || len(g.tells) != 1 || !strings.HasPrefix(g.tells[0], "mgr: sprint #7 w1 stalled") {
		t.Fatalf("report=%+v tells=%q thread=%+v", r, g.tells, g.card().Thread)
	}
	g.pass(g.now.Add(time.Minute))
	if len(g.entries(stallTell)) != 1 {
		t.Fatal("the same stall was told twice")
	}
}

func TestStewardNudgesManagerOnce(t *testing.T) {
	g := newStallRig(t, doingSprint())
	g.mgr = StallSeat{Agent: "mgr", LastOutput: g.now.Add(-time.Hour)}
	g.pass(g.now)
	g.pass(g.now.Add(5 * time.Minute))
	if n := g.entries(stallNudge); len(n) != 1 || len(g.tells) != 1 {
		t.Fatalf("nudges=%+v tells=%q", n, g.tells)
	}
	if g.card().Column != "doing" {
		t.Fatal("a nudge parked the sprint")
	}
}

func TestStewardReapsAndParks(t *testing.T) {
	t.Run("unresponsive manager", func(t *testing.T) {
		g := newStallRig(t, doingSprint())
		g.mgr = StallSeat{Agent: "mgr", LastOutput: g.now.Add(-time.Hour)}
		g.pass(g.now)
		r := g.pass(g.now.Add(31 * time.Minute))
		assertReaped(t, g, r)
	})
	t.Run("worker escalation after manager inaction", func(t *testing.T) {
		g := newStallRig(t, doingSprint())
		g.workers = []StallSeat{{Agent: "w1", LastOutput: g.now.Add(-time.Hour)}}
		g.mgr = StallSeat{Agent: "mgr", Producing: true, LastOutput: g.now.Add(-time.Minute)}
		g.pass(g.now)
		r := g.pass(g.now.Add(31 * time.Minute))
		assertReaped(t, g, r)
		if note := g.entries(stallReaped)[0].Body; !strings.Contains(note, "did not act on the stall of w1") {
			t.Fatalf("note = %q", note)
		}
	})
}

func assertReaped(t *testing.T, g *stallRig, r StallReport) {
	t.Helper()
	card := g.card()
	if r.Reaped != 1 || card.Column != "backlog" || len(g.saved) != 1 || g.stopped != 1 || len(g.upward) != 1 {
		t.Fatalf("report=%+v column=%s saved=%q stopped=%d upward=%q", r, card.Column, g.saved, g.stopped, g.upward)
	}
	if strings.Join(g.order, ",") != "save,stop,reclaim" || g.reclaim != 1 || card.Lease != nil {
		t.Fatalf("reap order=%q reclaimed=%d lease=%+v: work must be saved before anything stops, then claims and the lease released", g.order, g.reclaim, card.Lease)
	}
	note := g.entries(stallReaped)
	if len(note) != 1 || !strings.Contains(note[0].Body, "Saved: [demo#3 -> pushed") || !strings.Contains(note[0].Body, "Done: [aaaa0001]") || !strings.Contains(note[0].Body, "awaiting acceptance: [bbbb0002]") {
		t.Fatalf("reap note = %+v", note)
	}
}

func TestStewardWaitsForCriticalSection(t *testing.T) {
	g := newStallRig(t, doingSprint())
	g.mgr = StallSeat{Agent: "mgr", LastOutput: g.now.Add(-time.Hour)}
	g.pass(g.now)
	g.busy = "mgr holds repo:bashy (git push origin HEAD:main)"
	r := g.pass(g.now.Add(31 * time.Minute))
	if r.Waiting != 1 || r.Reaped != 0 || g.card().Column != "doing" || len(g.saved) != 0 || g.stopped != 0 {
		t.Fatalf("reaped during a push: report=%+v saved=%q", r, g.saved)
	}
	g.busy = ""
	assertReaped(t, g, g.pass(g.now.Add(35*time.Minute)))
}

func TestStewardHonorsSprintExtension(t *testing.T) {
	t.Run("extended box left alone", func(t *testing.T) {
		s := doingSprint()
		s.Boxes = []weaveStoryBox{{StartedAt: time.Now().Add(-5 * time.Hour), Cutoff: time.Now().Add(-2 * time.Hour)}}
		s.Thread = []weaveComment{{Kind: "system", Author: "mgr", Body: "extended by 30m (original estimate 2h stands)"}}
		g := newStallRig(t, s)
		r := g.pass(g.now)
		g.pass(g.now.Add(time.Hour))
		if r.Found != 0 || len(g.entries(stallNudge)) != 0 || g.card().Column != "doing" {
			t.Fatalf("extended sprint acted on: %+v", r)
		}
	})
	t.Run("expired unextended box: nudge then reap", func(t *testing.T) {
		s := doingSprint()
		s.Boxes = []weaveStoryBox{{StartedAt: time.Now().Add(-5 * time.Hour), Cutoff: time.Now().Add(-2 * time.Hour)}}
		g := newStallRig(t, s)
		g.pass(g.now)
		if n := g.entries(stallNudge); len(n) != 1 || !strings.Contains(n[0].Body, "past its box") {
			t.Fatalf("nudges = %+v", n)
		}
		assertReaped(t, g, g.pass(g.now.Add(31*time.Minute)))
	})
}

func TestStewardLeavesProducingSeat(t *testing.T) {
	g := newStallRig(t, doingSprint())
	g.workers = []StallSeat{{Agent: "w1", Producing: true, LastOutput: g.now.Add(-time.Minute)}}
	r := g.pass(g.now)
	r2 := g.pass(g.now.Add(2 * time.Hour))
	if r.Found+r2.Found != 0 || len(g.tells) != 0 || len(g.card().Thread) != 3 || g.card().Column != "doing" {
		t.Fatalf("producing seats acted on: %+v %+v tells=%q", r, r2, g.tells)
	}
}

func TestStewardHourlyStallCounts(t *testing.T) {
	g := newStallRig(t, doingSprint())
	g.mgr = StallSeat{Agent: "mgr", LastOutput: g.now.Add(-time.Hour)}
	g.workers = []StallSeat{{Agent: "w1", LastOutput: g.now.Add(-time.Hour)}}
	g.pass(g.now)
	g.pass(g.now.Add(31 * time.Minute))
	line, err := HourlyStallLine(g.now.Add(40 * time.Minute))
	if err != nil || line != "stalls in the last hour: found 2, acted on 3, reaped 1" {
		t.Fatalf("line = %q, %v", line, err)
	}
	if line, _ := HourlyStallLine(g.now.Add(3 * time.Hour)); line != "stalls in the last hour: found 0, acted on 0, reaped 0" {
		t.Fatalf("stale entries counted: %q", line)
	}
}

func TestStewardProposesReapWhileAutoOff(t *testing.T) {
	s := doingSprint()
	nudged := time.Now().Add(-time.Hour)
	s.Thread = append(s.Thread, weaveComment{At: nudged, Author: stallAuthor, Kind: stallNudge, Body: "mgr stalled"})
	g := newStallBoard(t, s)
	g.mgr = StallSeat{Agent: "mgr", LastOutput: nudged.Add(-time.Hour)}
	for _, at := range []time.Time{g.now, g.now.Add(5 * time.Minute)} {
		r := g.pass(at)
		card := g.card()
		if r.Found != 1 || r.Reaped != 0 || r.Acted != 0 || card.Lease == nil || card.Column != "doing" ||
			len(g.order) != 0 || len(g.tells) != 0 || len(g.upward) != 0 || len(card.Thread) != len(s.Thread) {
			t.Fatalf("report=%+v card=%+v actions=%q tells=%q upward=%q", r, card, g.order, g.tells, g.upward)
		}
	}
	proposals, err := state.Proposals()
	if err != nil || len(proposals) != 1 || proposals[0].Action != "reap" || proposals[0].Subject != "sprint 7" ||
		proposals[0].At.IsZero() || proposals[0].By != "steward" || !strings.Contains(proposals[0].Reason, "did not respond") {
		t.Fatalf("proposals=%+v, err=%v", proposals, err)
	}
}
