package live

import (
	"context"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/browser/guard"
	"github.com/qiangli/yoke/pkg/browser/wire"
)

// A new bashy still drives an extension that is older than the fixes of
// sprint 978. It says so, once and in one line, on an action they change.
func TestOutdatedExtensionGetsOneHint(t *testing.T) {
	methods := append([]string{"click", "tabs"}, guardedMethods...)
	for _, tc := range []struct {
		version string
		hinted  bool
	}{{"0.16.0", true}, {LiveExtensionTruthVersion, false}, {"0.17.0", false}} {
		t.Run(tc.version, func(t *testing.T) {
			guardIsolate(t)
			t.Setenv("BASHY_HINTS", "")
			hubSvc, _, port := startHubWithExt(t, tc.version, methods, guard.Field{})
			client := New(port)
			if err := client.EnsureReady(context.Background()); err != nil || client.role != roleClient {
				t.Fatalf("second service did not take the client role: %v", err)
			}
			for name, s := range map[string]*Service{"hub": hubSvc, "client": client} {
				run := func(a wire.Action) *wire.Result {
					t.Helper()
					res, err := s.Execute(context.Background(), a)
					if err != nil || !res.Success {
						t.Fatalf("%s: %s was refused: %+v, %v", name, a.Type, res, err)
					}
					return res
				}
				if res := run(wire.Action{Type: wire.ActionTabs}); len(res.Hints) != 0 {
					t.Errorf("%s: tabs got the hint %q", name, res.Hints)
				}
				res := run(wire.Action{Type: wire.ActionType, Selector: "#a", Text: "x"})
				if !tc.hinted {
					if len(res.Hints) != 0 {
						t.Errorf("%s: a current extension got the hint %q", name, res.Hints)
					}
					continue
				}
				if len(res.Hints) != 1 || strings.Contains(res.Hints[0], "\n") || !strings.HasPrefix(res.Hints[0], OutdatedPrefix) ||
					!strings.Contains(res.Hints[0], tc.version) || !strings.Contains(res.Hints[0], LiveExtensionTruthVersion) ||
					!strings.Contains(res.Hints[0], "bashy browser setup live") {
					t.Errorf("%s: hints = %q", name, res.Hints)
				}
				if res := run(wire.Action{Type: wire.ActionClick, Selector: "#a"}); len(res.Hints) != 0 {
					t.Errorf("%s: hinted again: %q", name, res.Hints)
				}
			}
		})
	}
	// The fixes ship in the copy this binary carries.
	if versionLess(EmbeddedVersion(), LiveExtensionTruthVersion) {
		t.Errorf("the embedded extension is %s, older than %s", EmbeddedVersion(), LiveExtensionTruthVersion)
	}
}
