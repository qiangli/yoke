package browsercmd

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/qiangli/coreutils/tool"

	"github.com/qiangli/yoke/pkg/browser/live"
	"github.com/qiangli/yoke/pkg/browser/wire"
)

// What a result says beside its answer goes to stderr: a picture's path and an
// action's outcome stay alone on stdout.
func TestPrintResultPutsNotesOnStderr(t *testing.T) {
	hint := live.OutdatedPrefix + "0.16.0"
	for _, r := range []struct {
		res       *wire.Result
		out, note string
	}{
		{&wire.Result{Success: true, Path: "/shot.png", Content: "the page kept changing"}, "/shot.png", "kept changing"},
		{&wire.Result{Success: true, Image: "aGk=", Content: "the page kept changing"}, "aGk=", "kept changing"},
		{&wire.Result{Success: true, Content: "typed", Hints: []string{hint, "a site skill"}}, "typed", hint},
		{&wire.Result{Error: "type: value did not stick", Hints: []string{hint}}, "", hint},
	} {
		var out, errb bytes.Buffer
		rc := &tool.RunContext{Ctx: context.Background(), Stdio: tool.Stdio{Out: &out, Err: &errb}}
		printResult(rc, r.res, false)
		if strings.TrimSpace(out.String()) != r.out || !strings.Contains(errb.String(), r.note) || strings.Contains(errb.String(), "site skill") {
			t.Errorf("%+v: stdout %q, stderr %q", r.res, out.String(), errb.String())
		}
	}
}
