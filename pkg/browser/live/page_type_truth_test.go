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
  trimmed: (l) => l.join('\n').replace(/^\n+|\n+$/g, '').split('\n'),
  onelost: (l) => l.slice(-2).join('') === '' ? l.slice(0, -1) : l,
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
			// The field shows something: typing again could double it.
			var fills int
			h.mainEval("window.fills.rich", &fills)
			if fills != 1 || res["retry_trusted"] == true {
				t.Errorf("a %s field was typed into %d times, retry_trusted %v: want once and no retry", mangle, fills, res["retry_trusted"])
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

// Blank lines at the start or end are part of the text: kept, they read as
// typed; lost, the reply says so and the guard's verdict is a mismatch.
func TestPageTypeBlankLinesAtTheEdges(t *testing.T) {
	h := newPageHarness(t, map[string]string{"/e": editorFixture})
	for _, id := range []string{"rich", "plain"} {
		for _, text := range []string{"OK\n", "OK\n\n", "\nOK", "\n\nOK\n\n", "one\n\ntwo\n\n", "\n\n"} {
			t.Run(fmt.Sprintf("%s keeps %q", id, text), func(t *testing.T) {
				h.open("/e")
				res := h.call("type", map[string]any{"selector": "#" + id, "text": text})
				if res["content"] != "typed" || !strings.Contains(fmt.Sprint(res["data"]), `"how":"editing"`) {
					var html string
					h.mainEval(fmt.Sprintf("document.getElementById(%q).innerHTML", id), &html)
					t.Fatalf("a correct fill was reported as %v\n%s", res, html)
				}
				if v := h.call("guardVerify", map[string]any{"selector": "#" + id, "text": text}); v["verified"] != "match" {
					t.Fatalf("guardVerify = %v", v)
				}
			})
		}
	}
	for _, tc := range []struct{ mangle, text, want string }{
		{"trimmed", "OK\n\n", "2 of 2 blank line(s) at the end"},
		{"trimmed", "\nOK", "1 of 1 blank line(s) at the start"},
		{"trimmed", "\n\n", "did not stick"},
		{"onelost", "OK\n\n", "1 of 2 blank line(s) at the end"},
		{"onelost", "OK\n\n\n", "1 of 3 blank line(s) at the end"},
	} {
		t.Run(fmt.Sprintf("%s %q", tc.mangle, tc.text), func(t *testing.T) {
			h.open("/e?mangle=" + tc.mangle)
			res := h.call("type", map[string]any{"selector": "#rich", "text": tc.text})
			if said := fmt.Sprint(res["content"], res["error"]); !strings.Contains(said, tc.want) {
				t.Errorf("lost blank lines were reported as %v", res)
			}
			if v := h.call("guardVerify", map[string]any{"selector": "#rich", "text": tc.text}); v["verified"] != "mismatch" {
				t.Errorf("guardVerify = %v, want mismatch", v)
			}
		})
	}
}

// lateFixture: fields that answer the input late, or go away with it.
//   - late: keeps its own model, puts the old rendering back at once and
//     draws the new one after ?delay= ms. Typing it twice doubles the text.
//   - loud: shows the text in upper case, and counts its input events.
//   - swap, keep, gone, secret: replaced on change by an empty clone, by a
//     clone with the value, by nothing, by a password field with a value.
//   - reject: throws the text away and moves focus to other, which already
//     holds it. unfocusable: hands focus on as soon as it gets it.
const lateFixture = `<!doctype html><html><body>
<div id="late" role="textbox" contenteditable="true" style="min-height:30px"></div>
<input id="loud"><input id="swap" name="swap"><input id="keep" name="keep"><input id="gone" name="gone"><input id="secret" name="secret">
<div id="deaf" role="textbox" contenteditable="true" style="min-height:30px"></div>
<input id="short" maxlength="5" value="12345"><textarea id="shortarea" maxlength="5"></textarea><input id="number" type="number" maxlength="2">
<input id="reject"><input id="unfocusable"><input id="other" value="post">
<script>
const $ = (id) => document.getElementById(id);
const late = $('late'), delay = Number(new URLSearchParams(location.search).get('delay') || 0);
let model = '', drawn = '';
late.addEventListener('input', (e) => {
  model += e.data || '';
  late.textContent = drawn;
  setTimeout(() => { drawn = model; late.textContent = drawn; }, delay);
});
// deaf: ignores the first input for good, as an editor that wants another
// kind of input does, and takes the next.
let heard = 0, deaf = '';
$('deaf').addEventListener('input', (e) => { if (++heard > 1) deaf = e.data; $('deaf').textContent = deaf; });
window.inputs = 0;
$('loud').addEventListener('input', (e) => { window.inputs++; e.target.value = e.target.value.toUpperCase(); });
const swap = (id, make) => $(id).addEventListener('change', (e) => {
  const c = e.target.cloneNode(); make(c, e.target.value); e.target.replaceWith(c);
});
swap('swap', (c) => { c.value = ''; });
swap('keep', (c, v) => { c.value = v; });
swap('secret', (c) => { c.type = 'password'; c.value = 'HUNTER2'; });
$('gone').addEventListener('change', (e) => e.target.remove());
$('reject').addEventListener('input', (e) => { e.target.value = ''; $('other').focus(); });
$('unfocusable').addEventListener('focus', () => $('other').focus());
</script></body></html>`

func TestPageTypeWaitsForALateEditor(t *testing.T) {
	h := newPageHarness(t, map[string]string{"/l": lateFixture})
	for _, delay := range []int{120, 600} {
		t.Run(fmt.Sprint(delay, "ms"), func(t *testing.T) {
			h.open(fmt.Sprint("/l?delay=", delay))
			res := h.call("type", map[string]any{"selector": "#late", "text": "post"})
			time.Sleep(time.Duration(delay+100) * time.Millisecond)
			var got string
			h.mainEval("document.getElementById('late').textContent", &got)
			if got != "post" || res["content"] != "typed" || res["retry_trusted"] == true {
				t.Errorf("editor holds %q, reply %v; want post, once, typed", got, res)
			}
		})
	}
	h.open("/l")
	res := h.call("type", map[string]any{"selector": "#loud", "text": "post"})
	var inputs int
	h.mainEval("window.inputs", &inputs)
	if msg, _ := res["error"].(string); inputs != 1 || res["retry_trusted"] == true || !strings.Contains(msg, `field shows "POST"`) {
		t.Errorf("a field that shows something else: %d inputs, reply %v; want one input, an error with what it shows, no retry", inputs, res)
	}
}

func TestPageTypeReadsTheLiveField(t *testing.T) {
	h := newPageHarness(t, map[string]string{"/l": lateFixture})
	byIndex := func(name string) map[string]any {
		for _, r := range extractElements(t, h.call("extract", map[string]any{})) {
			if r["name"] == name {
				return map[string]any{"element_id": r["index"], "text": "post"}
			}
		}
		t.Fatalf("extract did not list %s", name)
		return nil
	}
	for _, indexed := range []bool{false, true} {
		for id, want := range map[string]string{
			"swap":   `field shows ""`,
			"gone":   "could not be found again",
			"secret": "guard",
			"keep":   "",
		} {
			h.open("/l")
			params := map[string]any{"selector": "#" + id, "text": "post"}
			if indexed {
				params = byIndex(id)
			}
			res := h.call("type", params)
			msg, _ := res["error"].(string)
			if want == "" && res["content"] != "typed" {
				t.Errorf("#%s (index %v) kept the value in the new field: %v", id, indexed, res)
			}
			if want != "" && (!strings.Contains(msg, want) || strings.Contains(fmt.Sprint(res), "HUNTER2")) {
				t.Errorf("#%s (index %v) = %v, want an error with %q", id, indexed, res, want)
			}
		}
	}
}

func TestExtensionE2ETypeChecksTheAddressedField(t *testing.T) {
	svc, tab := startExtensionE2E(t, map[string]string{"/l": lateFixture}, "/l")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	for _, id := range []string{"reject", "unfocusable"} {
		for _, text := range []string{"post", "abc"} {
			if err := chromedp.Run(tab, chromedp.Evaluate(`document.getElementById('other').value = 'post'; document.getElementById('unfocusable').value = ''`, nil)); err != nil {
				t.Fatal(err)
			}
			res, err := svc.Execute(ctx, wire.Action{Type: wire.ActionType, Selector: "#" + id, Text: text})
			var field, other string
			if err := chromedp.Run(tab, chromedp.Evaluate(fmt.Sprintf("document.getElementById(%q).value", id), &field),
				chromedp.Evaluate("document.getElementById('other').value", &other)); err != nil {
				t.Fatal(err)
			}
			if other != "post" {
				t.Errorf("type #%s %q went into the other field, now %q", id, text, other)
			}
			if err == nil && res.Success && field != text {
				t.Errorf("type #%s %q was reported as %q; the field holds %q", id, text, res.Content, field)
			}
		}
	}
	// A late editor and a replaced field through the whole path, trusted retry included.
	var page string
	if err := chromedp.Run(tab, chromedp.Evaluate("location.origin", &page)); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(tab, chromedp.Navigate(page+"/l?delay=600")); err != nil {
		t.Fatal(err)
	}
	for id, read := range map[string]string{"late": "textContent", "swap": "value"} {
		res, err := svc.Execute(ctx, wire.Action{Type: wire.ActionType, Selector: "#" + id, Text: "post"})
		time.Sleep(700 * time.Millisecond)
		var got string
		if err := chromedp.Run(tab, chromedp.Evaluate(fmt.Sprintf("document.getElementById(%q).%s", id, read), &got)); err != nil {
			t.Fatal(err)
		}
		if got != "post" || err != nil || !res.Success {
			t.Errorf("type #%s: field holds %q, reply %+v, %v; want post once", id, got, res, err)
		}
	}
}

const secondAttempt = "typed on a second attempt: the first showed nothing for 1 s, so check for doubled text"

// A rich editor may have taken an input it does not show. Typing again is then
// a risk: the reply says that it was done, and doubled text is an error.
func TestPageTypeSaysItTypedTwice(t *testing.T) {
	h := newPageHarness(t, map[string]string{"/l": lateFixture, "/e": editorFixture})
	h.open("/l")
	res := h.call("type", map[string]any{"selector": "#deaf", "text": "post"})
	if res["content"] != secondAttempt || !strings.Contains(fmt.Sprint(res["data"]), `"attempts":2`) {
		t.Errorf("a second attempt was reported as %v", res)
	}
	h.open("/l")
	if res := h.call("guardFill", map[string]any{"selector": "#deaf", "text": "post"}); res["verified"] != "mismatch" {
		t.Errorf("guardFill on a second attempt = %v, want no plain match", res)
	}
	if res := h.call("guardVerify", map[string]any{"selector": "#deaf", "text": "post"}); res["verified"] != "mismatch" {
		t.Errorf("guardVerify after a second attempt = %v, want no plain match", res)
	}
	for delay, want := range map[int]string{1200: "stands twice", 3000: "two attempts"} {
		h.open(fmt.Sprint("/l?delay=", delay))
		res := h.call("type", map[string]any{"selector": "#late", "text": "post"})
		if msg, _ := res["error"].(string); !strings.Contains(msg, want) || res["retry_trusted"] == true {
			t.Errorf("an editor that renders after %d ms = %v; want an error with %q and no third attempt", delay, res, want)
		}
	}
}

func TestPageTypeKeepsToTheMaxlength(t *testing.T) {
	h := newPageHarness(t, map[string]string{"/l": lateFixture})
	h.open("/l")
	for id, before := range map[string]string{"short": "12345", "shortarea": ""} {
		res := h.call("type", map[string]any{"selector": "#" + id, "text": "1234567"})
		var got string
		h.mainEval(fmt.Sprintf("document.getElementById(%q).value", id), &got)
		msg, _ := res["error"].(string)
		if got != before || !strings.Contains(msg, "maxlength 5") || !strings.Contains(msg, "7 characters") || res["retry_trusted"] == true {
			t.Errorf("#%s holds %q, reply %v; want it unchanged and an error with both lengths", id, got, res)
		}
		if res := h.call("type", map[string]any{"selector": "#" + id, "text": "54321"}); res["content"] != "typed" {
			t.Errorf("#%s refused a text that fits: %v", id, res)
		}
	}
	if res := h.call("type", map[string]any{"selector": "#number", "text": "1234"}); res["content"] != "typed" {
		t.Errorf("maxlength does not apply to a number field: %v", res)
	}
}

func TestExtensionE2ETypeSaysItTypedTwice(t *testing.T) {
	svc, tab := startExtensionE2E(t, map[string]string{"/l": lateFixture, "/e": editorFixture}, "/e")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var origin string
	if err := chromedp.Run(tab, chromedp.Evaluate("location.origin", &origin)); err != nil {
		t.Fatal(err)
	}
	// Takes trusted input only.
	res, err := svc.Execute(ctx, wire.Action{Type: wire.ActionType, Selector: "#gated", Text: "post"})
	if err != nil || res.Content != secondAttempt || !strings.Contains(res.Data, `"attempts":2`) {
		t.Errorf("type #gated = %+v, %v", res, err)
	}
	for _, delay := range []int{1200, 3000} {
		if err := chromedp.Run(tab, chromedp.Navigate(fmt.Sprint(origin, "/l?delay=", delay))); err != nil {
			t.Fatal(err)
		}
		res, err := svc.Execute(ctx, wire.Action{Type: wire.ActionType, Selector: "#late", Text: "post"})
		time.Sleep(time.Duration(delay+200) * time.Millisecond)
		var got string
		if rerr := chromedp.Run(tab, chromedp.Evaluate("document.getElementById('late').textContent", &got)); rerr != nil {
			t.Fatal(rerr)
		}
		// The editor may win the race against the second attempt; then once is right.
		if got == "post" && err == nil && res.Content == "typed" {
			continue
		}
		if err == nil && (res.Success || !strings.Contains(res.Error, "twice") && !strings.Contains(res.Error, "two attempts")) {
			t.Errorf("render after %d ms: field ends as %q, reply %+v; want an error that says it was typed twice", delay, got, res)
		}
	}
}
