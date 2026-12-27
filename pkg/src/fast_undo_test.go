package src_test

import (
	"context"
	"testing"

	"github.com/qiangli/yoke/pkg/shape/state"
	"github.com/qiangli/yoke/pkg/shape/verify"
	"github.com/qiangli/yoke/pkg/src"
)

type countUndo struct {
	n     int
	shell string
}

func (r *countUndo) RunCheck(ctx context.Context, c verify.CheckRun) (verify.Outcome, error) {
	r.n++
	return (verify.TrustedRunner{Bin: r.shell, Effects: []string{"read"}}).RunCheck(ctx, c)
}

func TestVerifiedFastUndo(t *testing.T) {
	for _, tc := range []string{"sealed", "missing", "schema"} {
		t.Run(tc, func(t *testing.T) {
			home := t.TempDir()
			dir, a, b, _, _, _, _, _ := s525a10Fixture(t, home)
			const app, p = s525a10App, s525a10Alice
			if tc != "missing" {
				s525a10gSeal(t, home, dir, a, a, p)
			}
			for _, v := range []string{a, b} {
				if _, err := src.Activate(home, app, v, p, src.ActivateOptions{Gate: alwaysPassGate()}); err != nil {
					t.Fatal(err)
				}
			}
			if tc == "schema" {
				s, _ := state.OpenAt(home, app, p)
				st, _ := s.Read()
				st.DataSchema = 3
				if err := s.Write(st); err != nil {
					t.Fatal(err)
				}
			}
			r := &countUndo{shell: nativeFixtureShell(t)}
			got, err := src.UndoSealed(context.Background(), home, app, p, src.RestoreSealedOptions{Runner: r})
			log, e := state.ReadAutoLog(home)
			if e != nil || len(log) == 0 || got.RevertNS <= 0 || log[len(log)-1].RevertNS != got.RevertNS {
				t.Fatalf("missing revert time %v %v", log, e)
			}
			t.Logf("revert %d ns", got.RevertNS)
			if err != nil || got.Revision != a || (r.n == 0) != (tc == "sealed") {
				t.Fatalf("undo %+v checks=%d err=%v", got, r.n, err)
			}
		})
	}
}
