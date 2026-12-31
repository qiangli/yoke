package weave

import (
	"slices"
	"testing"

	"github.com/qiangli/yoke/pkg/teamrun"
)

func TestWorkerDoesNotSpeakForItsManagersSession(t *testing.T) {
	env := weaveChildEnv([]string{"A=1", teamrun.SessionEnv + "=0123456789abcdef:claude"}, t.TempDir(), "b", "main", t.TempDir(), &weaveItem{ID: 1}, nil)
	if slices.ContainsFunc(env, func(kv string) bool {
		return len(kv) > len(teamrun.SessionEnv) && kv[:len(teamrun.SessionEnv)] == teamrun.SessionEnv
	}) {
		t.Fatal("the worker got its manager's session")
	}
}

func TestNoWorkerStartsWhileStopped(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	if _, err := teamrun.Update(func(s *teamrun.State) error { s.State = teamrun.Stopped; return nil }); err != nil {
		t.Fatal(err)
	}
	cmd := newWeaveStartCmd()
	cmd.SetArgs([]string{"--issue", "1"})
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	if err := cmd.Execute(); err == nil {
		t.Fatal("a worker started")
	}
}
