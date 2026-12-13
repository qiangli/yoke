package shape

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"
)

func saveTestCandidate(t *testing.T, svc Service, caller Caller, id, wish, status string) {
	t.Helper()
	dir, err := svc.CandidateDir(caller.Principal, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	c := Candidate{ID: id, App: svc.App.Name, Principal: caller.Principal, Request: wish, Status: status, Created: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	if err := SaveCandidate(dir, c); err != nil {
		t.Fatal(err)
	}
}

func TestStatusAllListsOnlyAppsWithNonFinalCandidates(t *testing.T) {
	home := t.TempDir()
	caller := Caller{Principal: "alice", Actor: "tester", RepresentedUser: "alice"}
	mk := func(name string) Service { return Service{App: App{Name: name}, Options: Options{Home: home}} }
	busy, quiet, doneApp := mk("busy"), mk("quiet"), mk("doneapp")
	saveTestCandidate(t, busy, caller, "aaaaaaaaaaaaaaaa", "make it blue", Requested)
	saveTestCandidate(t, busy, caller, "bbbbbbbbbbbbbbbb", "make it fast", Ready)
	saveTestCandidate(t, busy, caller, "cccccccccccccccc", "old and approved", Approved)
	saveTestCandidate(t, doneApp, caller, "dddddddddddddddd", "rejected wish", Rejected)
	saveTestCandidate(t, doneApp, caller, "eeeeeeeeeeeeeeee", "failed wish", Failed)

	got, err := StatusAll(context.Background(), caller, []Service{doneApp, quiet, busy})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Apps) != 1 || got.Apps[0].App != "busy" {
		t.Fatalf("apps = %+v, want only busy", got.Apps)
	}
	cands := got.Apps[0].Candidates
	if len(cands) != 2 {
		t.Fatalf("candidates = %+v, want the two non-final ones", cands)
	}
	states := map[string]string{}
	for _, c := range cands {
		states[c.ID] = c.State
		if c.Wish == "" || c.Updated.IsZero() {
			t.Fatalf("candidate summary incomplete: %+v", c)
		}
	}
	if states["aaaaaaaaaaaaaaaa"] != Requested || states["bbbbbbbbbbbbbbbb"] != Ready {
		t.Fatalf("states = %v", states)
	}
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Apps []struct {
			App        string `json:"app"`
			Candidates []struct {
				ID    string `json:"id"`
				Wish  string `json:"wish"`
				State string `json:"state"`
			} `json:"candidates"`
		} `json:"apps"`
	}
	if err := json.Unmarshal(b, &wire); err != nil || len(wire.Apps) != 1 || len(wire.Apps[0].Candidates) != 2 {
		t.Fatalf("wire = %s err=%v", b, err)
	}

	empty, err := StatusAll(context.Background(), caller, []Service{quiet})
	if err != nil {
		t.Fatal(err)
	}
	if empty.Apps == nil || len(empty.Apps) != 0 {
		t.Fatalf("empty apps = %+v, want empty non-nil list", empty.Apps)
	}
	if _, err := StatusAll(context.Background(), Caller{}, []Service{busy}); err == nil {
		t.Fatal("missing principal must error")
	}
}
