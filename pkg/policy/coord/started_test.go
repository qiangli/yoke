package coord

import (
	"slices"
	"strings"
	"testing"
)

func startedValue(env []string, key string) string {
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, key+"="); ok {
			return v
		}
	}
	return ""
}

func TestStartedEnvGivesAnEpisodeOfItsOwn(t *testing.T) {
	for _, h := range harnessSessionEnv {
		t.Setenv(h.env, "")
	}
	starter := []string{"PATH=/bin", EpisodeEnv + "=ep-starter", ParentEpisodeEnv + "=ep-before"}
	a := StartedEnv(starter, "instance:one")
	if got := startedValue(a, EpisodeEnv); got == "" || got == "ep-starter" {
		t.Fatalf("episode %q is not its own", got)
	}
	if got := startedValue(a, ParentEpisodeEnv); got != "ep-starter" {
		t.Fatalf("parent %q, want the starter's", got)
	}
	if !slices.Contains(a, "PATH=/bin") || len(a) != 3 {
		t.Fatalf("env = %v", a)
	}
	// The episode follows the session, not who starts it.
	other := StartedEnv([]string{EpisodeEnv + "=ep-another"}, "instance:one")
	if startedValue(other, EpisodeEnv) != startedValue(a, EpisodeEnv) {
		t.Fatal("started again by another session, the episode changed")
	}
	alone := StartedEnv(nil, "instance:one")
	if startedValue(alone, EpisodeEnv) != startedValue(a, EpisodeEnv) || startedValue(alone, ParentEpisodeEnv) != "" {
		t.Fatalf("started by a session without an episode: %v", alone)
	}
	if startedValue(StartedEnv(starter, "instance:two"), EpisodeEnv) == startedValue(a, EpisodeEnv) {
		t.Fatal("two sessions share an episode")
	}
	// Nobody in particular: a fresh episode each time, and none to inherit.
	x, y := StartedEnv(starter, ""), StartedEnv(starter, "")
	if ex, ey := startedValue(x, EpisodeEnv), startedValue(y, EpisodeEnv); ex == "" || ex == ey || ex == "ep-starter" {
		t.Fatalf("sessions without an identity: %q and %q", ex, ey)
	}
	if got := StartedEnv([]string{"PATH=/bin"}, ""); !slices.Equal(got, []string{"PATH=/bin"}) {
		t.Fatalf("no starter episode and no identity: %v", got)
	}
	// The older variable and the harness session are the starter's episode too.
	legacy := StartedEnv([]string{"WEAVE_EPISODE=ep-old"}, "")
	if got := startedValue(legacy, EpisodeEnv); got == "" || got == "ep-old" || startedValue(legacy, "WEAVE_EPISODE") != "" || startedValue(legacy, ParentEpisodeEnv) != "ep-old" {
		t.Fatalf("older variable: %v", legacy)
	}
	harness := StartedEnv([]string{harnessSessionEnv[0].env + "=session-1"}, "")
	if startedValue(harness, EpisodeEnv) == "" || startedValue(harness, ParentEpisodeEnv) == "" || startedValue(harness, EpisodeEnv) == startedValue(harness, ParentEpisodeEnv) {
		t.Fatalf("harness session: %v", harness)
	}
}

// TestStartedEnvNeverGivesTheStartersEpisode: the rule holds inside
// StartedEnv, whatever identity the caller passes. A session that starts the
// identity it has itself gets a fresh episode, not its own back.
func TestStartedEnvNeverGivesTheStartersEpisode(t *testing.T) {
	for _, h := range harnessSessionEnv {
		t.Setenv(h.env, "")
	}
	for _, own := range []string{"agent:n", "instance:one"} {
		kept := startedValue(StartedEnv(nil, own), EpisodeEnv)
		if kept == "" {
			t.Fatalf("%s: no episode", own)
		}
		starter := []string{EpisodeEnv + "=" + kept}
		a, b := StartedEnv(starter, own), StartedEnv(starter, own)
		ea, eb := startedValue(a, EpisodeEnv), startedValue(b, EpisodeEnv)
		if ea == "" || ea == kept || eb == kept {
			t.Errorf("%s started by itself: episode %q and %q, the starter has %q", own, ea, eb, kept)
		}
		if ea == eb {
			t.Errorf("%s started by itself twice: one episode %q", own, ea)
		}
		if got := startedValue(a, ParentEpisodeEnv); got != kept {
			t.Errorf("%s: parent %q, want the starter's %q", own, got, kept)
		}
		// Started by anyone else it keeps the episode of its identity.
		if got := startedValue(StartedEnv([]string{EpisodeEnv + "=ep-another"}, own), EpisodeEnv); got != kept {
			t.Errorf("%s started by another: episode %q, was %q", own, got, kept)
		}
	}
}
