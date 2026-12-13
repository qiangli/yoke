package shape

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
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
	busy, caller, _, _, _ := testServiceNamed(t, "busy")
	mk := func(name string) Service {
		return Service{App: App{Name: name, Seed: func() error {
			t.Errorf("StatusAll tried to seed %s without open candidates", name)
			return errors.New("source unavailable")
		}}, Options: busy.Options}
	}
	quiet, doneApp := mk("quiet"), mk("doneapp")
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
	invalid, err := StatusAll(context.Background(), Caller{}, []Service{busy})
	if err != nil || len(invalid.Apps) != 1 || !strings.Contains(invalid.Apps[0].Error, "principal is required; run bashy shape status busy to inspect") {
		t.Fatalf("missing principal: apps = %+v, err = %v", invalid.Apps, err)
	}
}

func TestStatusAllListsBrokenAndHealthyApps(t *testing.T) {
	healthy, caller, _, _, _ := testServiceNamed(t, "healthy")
	broken := Service{App: App{Name: "broken", Seed: func() error {
		return errors.New("source checkout unavailable")
	}}, Options: healthy.Options}
	corrupt := Service{App: App{Name: "corrupt"}, Options: healthy.Options}
	const id = "aaaaaaaaaaaaaaaa"
	for _, svc := range []Service{healthy, broken, corrupt} {
		saveTestCandidate(t, svc, caller, id, "make it blue", Requested)
	}
	dir, err := corrupt.CandidateDir(caller.Principal, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "candidate.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := StatusAll(context.Background(), caller, []Service{healthy, corrupt, broken})
	if err != nil || len(got.Apps) != 3 {
		t.Fatalf("apps = %+v, err = %v", got.Apps, err)
	}
	// An app whose source is unavailable still lists its shaping in flight:
	// the active revision is best-effort and its failure is not an error.
	if app := got.Apps[0]; app.App != "broken" || app.Active != "" || len(app.Candidates) != 1 || app.Error != "" {
		t.Errorf("broken app = %+v", app)
	}
	if app := got.Apps[1]; app.App != "corrupt" || len(app.Candidates) != 0 || !strings.Contains(app.Error, "unexpected end of JSON input; run bashy shape status corrupt to inspect") {
		t.Errorf("corrupt app = %+v", app)
	}
	if app := got.Apps[2]; app.App != "healthy" || app.Active == "" || len(app.Candidates) != 1 || app.Error != "" {
		t.Errorf("healthy app = %+v", app)
	}
}
