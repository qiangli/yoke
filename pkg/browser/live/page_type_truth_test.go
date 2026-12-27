package live

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/qiangli/yoke/pkg/browser/wire"
)

// Todo f78d06e20d45: a rich-text editor lays lines out as blocks, so its
// rendered text has more newlines than the plain input. A correct fill must
// read as typed, and must not be typed over by the fallback; a truncated,
// changed or doubled one must still fail.

// The editors under test:
//   - plain: a bare contenteditable, Chrome's own editing.
//   - rich: the shape on the story — the editor keeps a model, fed by input
//     events, and renders <p> blocks a moment later (blank line = <p><br></p>).
//     An input event it did not need adds its text again: typed twice.
//   - gated: rich, but only for input announced by beforeinput. Chrome does
//     not announce execCommand, so only trusted (debugger) input reaches it.
//
// ?mangle= makes the rendering really wrong.
const editorFixture = `<!doctype html><html><body>
<div id="plain" contenteditable="true" style="min-height:30px"></div>
<div id="rich" role="textbox" contenteditable="true" style="min-height:30px"></div>
<div id="gated" role="textbox" contenteditable="true" style="min-height:30px"></div>
<textarea id="area"></textarea>
<script>
const mangle = {
  '': (l) => l,
  truncated: (l) => l.slice(0, -1),
  cut: (l) => l.map((s, i) => i === l.length - 1 ? s.slice(0, -2) : s),
  changed: (l) => l.map((s) => s.replace('second', 'sceond')),
  doubled: (l) => l.concat(l),
  joined: (l) => [l.filter(Boolean).join(' ')],
  spread: (l) => l.flatMap((s) => s ? [s] : ['', '', '']),
}[new URLSearchParams(location.search).get('mangle') || ''];
window.fills = {rich: 0, gated: 0};
function editor(id, gated) {
  const el = document.getElementById(id);
  let model = '', timer = 0, announced = !gated;
  el.addEventListener('beforeinput', () => { announced = true; });
  el.addEventListener('input', (e) => {
    if (announced && e.inputType.startsWith('insert')) model += e.data === null ? '\n' : e.data;
    clearTimeout(timer);
    timer = setTimeout(() => {
      announced = !gated;
      window.fills[id]++;
      el.replaceChildren(...mangle(model.split('\n')).map((s) => {
        const p = document.createElement('p');
        if (s) p.textContent = s; else p.append(document.createElement('br'));
        return p;
      }));
    }, 20);
  });
}
editor('rich', false);
editor('gated', true);
</script></body></html>`

const threeParagraphs = "The first paragraph.\n\nThe second one, longer.\n\nThe third."

func paragraphsOf(id string) string {
	return fmt.Sprintf(`Array.from(document.getElementById(%q).children).map((p) => p.textContent).join('|')`, id)
}

func TestPageTypeAcceptsParagraphsInRichEditors(t *testing.T) {
	h := newPageHarness(t, map[string]string{"/e": editorFixture})
	for _, tc := range []struct{ name, id, text string }{
		{"three paragraphs", "rich", threeParagraphs},
		{"single line break", "rich", "one\ntwo"},
		{"one line", "rich", "just one line"},
		{"plain three paragraphs", "plain", threeParagraphs},
		{"plain CRLF", "plain", "one\r\n\r\ntwo"},
		{"plain spaces", "plain", "Two  spaces. \n\nNext"},
		{"textarea CRLF", "area", "one\r\n\r\ntwo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h.open("/e")
			res := h.call("type", map[string]any{"selector": "#" + tc.id, "text": tc.text})
			if res["error"] != nil {
				t.Errorf("a correct fill was reported as failed: %v", res["error"])
			}
			var data struct{ How string }
			_ = json.Unmarshal([]byte(fmt.Sprint(res["data"])), &data)
			if data.How != "editing" {
				t.Errorf("how = %q: the fallback ran over a correct fill", data.How)
			}
			if tc.id == "rich" {
				var got string
				h.mainEval(paragraphsOf("rich"), &got)
				if want := strings.ReplaceAll(tc.text, "\n", "|"); got != want {
					t.Errorf("editor holds %q, want %q once", got, want)
				}
			}
		})
	}
	// The operator's answer is judged by the same rule as an agent's text.
	h.open("/e")
	res := h.call("guardFill", map[string]any{"selector": "#rich", "text": threeParagraphs})
	if res["verified"] != "match" {
		t.Errorf("guardFill of a correct multi-paragraph answer = %v, want match", res)
	}
}

func TestPageTypeStillReportsWrongRichText(t *testing.T) {
	h := newPageHarness(t, map[string]string{"/e": editorFixture})
	for _, mangle := range []string{"truncated", "cut", "changed", "doubled", "joined", "spread"} {
		t.Run(mangle, func(t *testing.T) {
			h.open("/e?mangle=" + mangle)
			res := h.call("type", map[string]any{"selector": "#rich", "text": threeParagraphs})
			if msg, _ := res["error"].(string); !strings.Contains(msg, "did not stick") {
				t.Fatalf("a %s fill was reported as %v", mangle, res)
			}
			if res := h.call("guardVerify", map[string]any{"selector": "#rich", "text": threeParagraphs}); res["verified"] != "mismatch" {
				t.Fatalf("guardVerify of a %s fill = %v", mangle, res)
			}
		})
	}
	// A plain field holds exactly what it was given: no leniency there.
	h.open("/e")
	h.mainEval(`document.getElementById('area').addEventListener('input', (e) => { e.target.value = e.target.value.replace(/\n+/g, '\n\n\n'); })`, nil)
	res := h.call("type", map[string]any{"selector": "#area", "text": threeParagraphs})
	h.mainEval(`document.getElementById('plain').style.whiteSpace = 'pre-wrap'; document.getElementById('plain').addEventListener('input', (e) => { e.target.textContent = e.target.textContent.replace('  ', ' '); })`, nil)
	if res := h.call("type", map[string]any{"selector": "#plain", "text": "two  spaces"}); res["error"] == nil {
		t.Fatalf("a pre-wrap editor that dropped a space was reported as %v", res)
	}
	if msg, _ := res["error"].(string); !strings.Contains(msg, "did not stick") {
		t.Fatalf("a textarea that added blank lines was reported as %v", res)
	}
}

// Through the real extension: the ordinary fill, and the trusted retry that
// background.js judges after the page's own attempt is rejected.
func TestExtensionE2ETypeParagraphs(t *testing.T) {
	svc, tab := startExtensionE2E(t, map[string]string{"/e": editorFixture}, "/e")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	for _, id := range []string{"rich", "gated"} {
		res, err := svc.Execute(ctx, wire.Action{Type: wire.ActionType, Selector: "#" + id, Text: threeParagraphs})
		if err != nil || !res.Success {
			t.Errorf("type #%s: %+v, %v", id, res, err)
		}
		var got string
		if err := chromedp.Run(tab, chromedp.Evaluate(paragraphsOf(id), &got)); err != nil {
			t.Fatal(err)
		}
		if want := strings.ReplaceAll(threeParagraphs, "\n", "|"); got != want {
			t.Errorf("#%s holds %q, want %q once", id, got, want)
		}
	}
	for _, mangle := range []string{"truncated", "doubled"} {
		if err := chromedp.Run(tab, chromedp.Evaluate(`location.search = '?mangle=`+mangle+`'`, nil), chromedp.WaitReady("#gated"),
			chromedp.Poll(`location.search.includes('`+mangle+`') && !!window.fills`, nil)); err != nil {
			t.Fatal(err)
		}
		res, err := svc.Execute(ctx, wire.Action{Type: wire.ActionType, Selector: "#gated", Text: threeParagraphs})
		if err == nil && res.Success {
			t.Errorf("a %s fill was reported as typed: %+v", mangle, res)
		}
	}
}
