package live

import (
	"context"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/qiangli/yoke/pkg/browser/wire"
)

// Todo f7c2549815c6: a click whose only effect is a control's state (a
// property, no DOM mutation) or a client-side route change was reported as
// no-effect. A click that really does nothing must still say so.
const clickTruthFixture = `<!doctype html><html><body>
<input type="checkbox" id="terms">
<label id="termslabel" for="terms2">Terms</label><input type="checkbox" id="terms2">
<input type="radio" id="radio" name="r">
<label id="wraps"><span id="inlabel">Wrapped</span><input type="checkbox" id="wrapped"></label>
<input type="radio" id="r1" name="group" checked><input type="radio" id="r2" name="group">
<button id="timed" type="button">Nothing, but a clock runs</button><input id="clock">
<button id="fill" type="button">Fill the field</button><input id="filled">
<a id="route" href="/programs">Programs</a>
<a id="lateroute" href="/programs">Programs, after its data</a>
<div id="host"></div>
<iframe id="menu" src="/menu" style="width:300px;height:60px"></iframe>
<input type="checkbox" id="refused">
<input type="checkbox" id="snapback">
<button id="inert" type="button">Nothing</button>
<a id="sameroute" href="/e">Here already</a>
<input id="field">
<script>
const on = (id, f) => document.getElementById(id).addEventListener('click', f);
const go = (e) => { e.preventDefault(); history.pushState({}, '', '/programs'); };
on('fill', () => { document.getElementById('filled').value = 'x'; });
on('route', go);
on('lateroute', (e) => { e.preventDefault(); setTimeout(() => go(e), 600); });
on('refused', (e) => e.preventDefault());
on('snapback', (e) => setTimeout(() => { e.target.checked = false; }, 120));
on('sameroute', (e) => { e.preventDefault(); history.replaceState({}, '', location.href); });
on('timed', () => setTimeout(() => { document.getElementById('clock').value = 'tick'; }, 200));
window.addEventListener('message', () => history.pushState({}, '', '/programs'));
const root = document.getElementById('host').attachShadow({mode: 'open'});
root.innerHTML = '<button id="inshadow">Open</button><p>shut</p>';
root.querySelector('button').addEventListener('click', () => { root.querySelector('p').textContent = 'open'; });
</script></body></html>`

const clickMenuFixture = `<!doctype html><a id="framed" href="#" onclick="event.preventDefault(); parent.postMessage('go', '*')">Programs</a>`

var clickTruthCases = []struct{ selector, effect, check string }{
	{"#terms", "dom-changed", "document.getElementById('terms').checked"},
	{"#termslabel", "dom-changed", "document.getElementById('terms2').checked"},
	{"#radio", "dom-changed", "document.getElementById('radio').checked"},
	{"#inlabel", "dom-changed", "document.getElementById('wrapped').checked"},
	{"#r2", "dom-changed", "document.getElementById('r2').checked"},
	// Another control's value is not this click's: it may have changed by itself.
	{"#timed", "no-effect", "document.getElementById('clock').value === 'tick'"},
	{"#fill", "no-effect", "document.getElementById('filled').value === 'x'"},
	{"#route", "navigated", "location.pathname === '/programs'"},
	{"#lateroute", "navigated", "location.pathname === '/programs'"},
	{"#inshadow", "dom-changed", "document.getElementById('host').shadowRoot.querySelector('p').textContent === 'open'"},
	{"#refused", "no-effect", "!document.getElementById('refused').checked"},
	{"#snapback", "no-effect", "!document.getElementById('snapback').checked"},
	{"#inert", "no-effect", "location.pathname === '/e'"},
	{"#field", "no-effect", "document.getElementById('field').value === ''"},
}

func TestPageClickSeesStateAndRouteChanges(t *testing.T) {
	h := newPageHarness(t, map[string]string{"/e": clickTruthFixture, "/menu": clickMenuFixture})
	// Page only: Chrome's tab event for this one looks like a reload, which the
	// worker reports as navigated.
	cases := append(clickTruthCases[:len(clickTruthCases):len(clickTruthCases)],
		struct{ selector, effect, check string }{"#sameroute", "no-effect", "location.pathname === '/e'"})
	for _, c := range cases {
		t.Run(c.selector, func(t *testing.T) {
			h.open("/e")
			res := h.call("click", map[string]any{"selector": c.selector})
			if res["content"] != "clicked: "+c.effect {
				t.Errorf("click %s = %v, want clicked: %s", c.selector, res, c.effect)
			}
			var ok bool
			if h.mainEval(c.check, &ok); !ok {
				t.Errorf("click %s: the page is not in the expected state (%s)", c.selector, c.check)
			}
		})
	}
}

func TestExtensionE2EClickSeesStateAndRouteChanges(t *testing.T) {
	svc, tab := startExtensionE2E(t, map[string]string{"/e": clickTruthFixture, "/menu": clickMenuFixture}, "/e")
	var origin string
	if err := chromedp.Run(tab, chromedp.Evaluate("location.origin", &origin)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	// Only the worker can see this one: the click is in a frame, the route
	// change is in the page around it.
	cases := append(clickTruthCases[:len(clickTruthCases):len(clickTruthCases)],
		struct{ selector, effect, check string }{"#framed", "navigated", "location.pathname === '/programs'"})
	for _, c := range cases {
		t.Run(c.selector, func(t *testing.T) {
			if err := chromedp.Run(tab, chromedp.Navigate(origin+"/e")); err != nil {
				t.Fatal(err)
			}
			res, err := svc.Execute(ctx, wire.Action{Type: wire.ActionClick, Selector: c.selector})
			if err != nil || res.Content != "clicked: "+c.effect {
				t.Errorf("click %s = %+v, %v; want clicked: %s", c.selector, res, err, c.effect)
			}
			var ok bool
			if err := chromedp.Run(tab, chromedp.Evaluate(c.check, &ok)); err != nil || !ok {
				t.Errorf("click %s: the page is not in the expected state (%s, %v)", c.selector, c.check, err)
			}
		})
	}
}
