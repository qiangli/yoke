package chat

import (
	"context"
	"io"
	"testing"

	"github.com/qiangli/yoke/pkg/policy/coord"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/steward"
)

// episodeNames are the variables a session's episode is read from.
var episodeNames = []string{coord.EpisodeEnv, coord.ParentEpisodeEnv, "WEAVE_EPISODE"}

// asStarterIn is asStarter with the starter's episode, as a session has it
// that claimed something (the steward's seat, a lease).
func asStarterIn(t *testing.T, name, episode string) principal.Ref {
	t.Helper()
	asStarter(t, name)
	t.Setenv(coord.EpisodeEnv, episode)
	t.Setenv(coord.ParentEpisodeEnv, "")
	t.Setenv("WEAVE_EPISODE", "")
	return coord.Self()
}

// becomeStarted makes this process the session that env starts, and says who
// it is to the holder comparisons.
func becomeStarted(t *testing.T, env []string) principal.Ref {
	t.Helper()
	for _, k := range append(append([]string{}, starterNames...), episodeNames...) {
		t.Setenv(k, envValue(env, k))
	}
	return coord.Self()
}

const (
	startedInstance = "0190f3a2-7c1e-7a4b-9d53-2f6e8b1c4a70"
	otherInstance   = "0190f3a2-7c1e-7a4b-9d53-2f6e8b1c4a71"
)

// TestStartedSessionHasItsOwnEpisode: a chat start renews the episode, as a
// sprint worker's start does. A session that the steward starts under another
// name was the steward to the holder comparison, which accepts an equal
// episode without comparing names.
func TestStartedSessionHasItsOwnEpisode(t *testing.T) {
	pinChildEnvIsolation(t)
	child := Launch{Nick: "child", Tool: "claude", ToolName: "claude"}
	ctx := context.Background()
	named := withLaunch(ctx, child)
	for name, start := range map[string]func() []string{
		"one-shot with a name":               func() []string { return agentChildEnv(named) },
		"one-shot without a name":            func() []string { return agentChildEnv(ctx) },
		"interactive with a name":            func() []string { return agentChildEnvFor(named, startedInstance, io.Discard) },
		"interactive without a name":         func() []string { return agentChildEnvFor(ctx, startedInstance, io.Discard) },
		"interactive, first-party":           func() []string { return nativeChildEnv(startedInstance, io.Discard) },
		"interactive, first-party, no entry": func() []string { return nativeChildEnv("", io.Discard) },
		"team session with a name": func() []string {
			return ownSeatEnv(agentChildEnv(named), child, SessionOptions{Mode: "session", RoomID: "room-1"})
		},
		"standing session with a name": func() []string {
			return ownSeatEnv(agentChildEnv(named), child, SessionOptions{Mode: "steward"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			holder := asStarterIn(t, "the-steward", "ep-the-steward")
			env := start()
			if got := envValue(env, coord.EpisodeEnv); got == "" || got == holder.Episode || envCount(env, coord.EpisodeEnv) != 1 {
				t.Errorf("%s=%q (%d entries), want one episode of its own", coord.EpisodeEnv, got, envCount(env, coord.EpisodeEnv))
			}
			if got := envValue(env, coord.ParentEpisodeEnv); got != holder.Episode {
				t.Errorf("%s=%q, want the starter's %q", coord.ParentEpisodeEnv, got, holder.Episode)
			}
			started := becomeStarted(t, env)
			if started.Episode == holder.Episode {
				t.Errorf("the started session has its starter's episode %q", started.Episode)
			}
			if steward.SameHolder(holder, started) {
				t.Errorf("the started session %+v is the holder %+v to the steward's comparison", started, holder)
			}
		})
	}
}

// TestResumedSessionKeepsItsOwnEpisode: the episode of a started session that
// has an identity of its own, its instance or its name, follows that
// identity. Started again, by the same session or by another, it has the
// episode it had, and never the one of the session that starts it. Sessions
// with no identity of their own never share an episode.
func TestResumedSessionKeepsItsOwnEpisode(t *testing.T) {
	pinChildEnvIsolation(t)
	child := Launch{Nick: "child", Tool: "claude", ToolName: "claude"}
	ctx := context.Background()
	named := withLaunch(ctx, child)
	episode := func(t *testing.T, starter string, start func() []string) string {
		t.Helper()
		asStarterIn(t, starter, "ep-"+starter)
		got := envValue(start(), coord.EpisodeEnv)
		if got == "" || got == "ep-"+starter {
			t.Fatalf("started by %s: episode %q is not its own", starter, got)
		}
		return got
	}
	for name, start := range map[string]func(instance string) []string{
		"interactive with a name":  func(id string) []string { return agentChildEnvFor(named, id, io.Discard) },
		"interactive, first-party": func(id string) []string { return nativeChildEnv(id, io.Discard) },
	} {
		t.Run(name, func(t *testing.T) {
			first := episode(t, "first-starter", func() []string { return start(startedInstance) })
			if again := episode(t, "first-starter", func() []string { return start(startedInstance) }); again != first {
				t.Errorf("resumed by its starter: episode %q, was %q", again, first)
			}
			if again := episode(t, "second-starter", func() []string { return start(startedInstance) }); again != first {
				t.Errorf("resumed by another session: episode %q, was %q", again, first)
			}
			if other := episode(t, "first-starter", func() []string { return start(otherInstance) }); other == first {
				t.Errorf("another instance has the same episode %q", other)
			}
		})
	}
	t.Run("standing session restored under its name", func(t *testing.T) {
		start := func() []string { return ownSeatEnv(agentChildEnv(named), child, SessionOptions{Mode: "steward"}) }
		first := episode(t, "first-starter", start)
		if again := episode(t, "second-starter", start); again != first {
			t.Errorf("restored by another session: episode %q, was %q", again, first)
		}
	})
	t.Run("sessions without a name or an instance", func(t *testing.T) {
		start := func() []string { return agentChildEnv(ctx) }
		if a, b := episode(t, "first-starter", start), episode(t, "first-starter", start); a == b {
			t.Errorf("two sessions started without a name share the episode %q", a)
		}
	})
}
