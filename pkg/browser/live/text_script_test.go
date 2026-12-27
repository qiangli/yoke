package live

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/browser/wire"
)

// Todo ac46e1b3892b: `text` returned inline script source. An element that is
// not rendered answers innerText with its raw text, scripts included, and
// nothing in a frame the page around it hides is rendered.
var scriptTextFixtures = map[string]string{
	"/p": `<!doctype html><title>Home</title><body>
<script>var td_page = 'SCRIPT-SOURCE';</script><style>.x{content:'STYLE-SOURCE'}</style><noscript>NOSCRIPT-SOURCE</noscript>
<p>Visible words</p>
<svg id="icon" width="99" height="20"><style>.y{fill:STYLE-SOURCE}</style><script>var td_svg = 'SCRIPT-SOURCE';</script><text y="15">svg words</text></svg>
<iframe src="/hidden" style="display:none"></iframe>
<div style="display:none"><iframe src="/hidden"></iframe></div>
<iframe src="/shown"></iframe></body>`,
	"/hidden": `<!doctype html><body><p>hidden frame words</p><script>var td_frame = 'SCRIPT-SOURCE';</script></body>`,
	"/shown":  `<!doctype html><body><p>Shown frame words</p><script>var td_shown = 'SCRIPT-SOURCE';</script></body>`,
}

func checkNoSource(t *testing.T, what, got string, want ...string) {
	t.Helper()
	for _, leak := range []string{"SCRIPT-SOURCE", "STYLE-SOURCE", "hidden frame words"} {
		if strings.Contains(got, leak) {
			t.Errorf("%s has %q:\n%s", what, leak, got)
		}
	}
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("%s lost %q:\n%s", what, w, got)
		}
	}
}

func TestPageTextHasNoScriptSource(t *testing.T) {
	h := newPageHarness(t, scriptTextFixtures)
	h.open("/p")
	wants := []string{"Visible words", "", "", "Shown frame words"}
	frames := h.frames()
	if len(frames) != len(wants) {
		t.Fatalf("frames = %d, want %d", len(frames), len(wants))
	}
	for i, f := range frames {
		for _, fn := range []string{"text", "extract"} {
			res := h.callIn(f, fn, map[string]any{})
			got, _ := res["content"].(string)
			if res["error"] != nil {
				t.Errorf("%s in frame %d failed: %v", fn, i, res["error"])
			}
			checkNoSource(t, fn, got, wants[i])
			// Nothing of a hidden frame is on the page, so nothing is its text.
			if wants[i] == "" && strings.TrimSpace(got) != "" {
				t.Errorf("%s of hidden frame %d = %q, want nothing", fn, i, got)
			}
		}
	}
	got, _ := h.call("text", map[string]any{"selector": "#icon"})["content"].(string)
	checkNoSource(t, "text #icon", got, "svg words")
}

func TestExtensionE2ETextHasNoScriptSource(t *testing.T) {
	svc, _ := startExtensionE2E(t, scriptTextFixtures, "/p")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, a := range []wire.Action{{Type: wire.ActionText}, {Type: wire.ActionExtract}} {
		res, err := svc.Execute(ctx, a)
		if err != nil || !res.Success {
			t.Fatalf("%s: %+v, %v", a.Type, res, err)
		}
		checkNoSource(t, string(a.Type), res.Content, "Visible words", "Shown frame words")
	}
}
