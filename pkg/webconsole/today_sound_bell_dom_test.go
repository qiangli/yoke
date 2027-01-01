// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"fmt"
	"testing"

	"github.com/chromedp/chromedp"
)

// A-253: In chat a bell means sound is on and a crossed-out bell means off.
// The button keeps the accessible name Sound, title, pressed state, stored
// preference and arrival behavior, and is at least 44x44 pixels on a phone.
// Checks both states at 390 and 1280 pixels, click toggling, and persistence.
func TestChatSoundBell(t *testing.T) {
	fx := &alertFixture{}
	base, ctx, errs := todayDOMEnv(t, "<p>Today feed</p>", fx.wrap)
	t.Cleanup(func() { assertNoJSErrors(t, t.Name(), errs()) })

	if err := chromedp.Run(ctx,
		chromedp.EmulateViewport(1280, 844),
		chromedp.Navigate(base+"/today/"),
		chromedp.WaitVisible("#today-chat-card", chromedp.ByQuery),
		chromedp.WaitVisible("#today-chat-sound", chromedp.ByQuery),
		alertPoll(`!!document.querySelector('#today-chat-input')`),
	); err != nil {
		t.Fatal(err)
	}

	checkBellState := func(wantOn bool, width int64) string {
		t.Helper()
		focusChatCardAtViewport(t, ctx, width, 844)
		var out struct {
			Problem string `json:"problem"`
			Markup  string `json:"markup"`
		}
		minSide := 36
		if width <= 640 {
			minSide = 44
		}
		useChat(t, ctx, chromedp.Evaluate(fmt.Sprintf(`(()=>{
			const bad=[];
			const btn=document.querySelector('#today-chat-sound');
			const head=document.querySelector('#today-chat-head');
			const card=document.querySelector('#today-chat-card');
			if(!btn||btn.hidden||!head||!card)return {problem:'missing sound button or header',markup:''};
			if(btn.getAttribute('aria-label')!=='Sound')
				bad.push('aria-label='+btn.getAttribute('aria-label'));
			if(btn.title!=='Arrival sound for a new question')
				bad.push('title='+btn.title);
			if(btn.getAttribute('aria-pressed')!==%q)
				bad.push('aria-pressed='+btn.getAttribute('aria-pressed'));
			if(btn.textContent!=='')
				bad.push('unexpected textContent='+JSON.stringify(btn.textContent));
			const svgs=btn.querySelectorAll('svg');
			if(svgs.length!==1)
				bad.push('svg count='+svgs.length);
			const svg=svgs[0];
			if(svg){
				if(svg.namespaceURI!=='http://www.w3.org/2000/svg')
					bad.push('svg namespace='+svg.namespaceURI);
				if(svg.getAttribute('viewBox')!=='0 0 24 24')
					bad.push('viewBox='+svg.getAttribute('viewBox'));
				if(svg.getAttribute('aria-hidden')!=='true')
					bad.push('aria-hidden='+svg.getAttribute('aria-hidden'));
				const scs=getComputedStyle(svg);
				if(scs.width!=='18px'||scs.height!=='18px')
					bad.push('svg size='+scs.width+'x'+scs.height);
				const paths=[...svg.querySelectorAll('path')].map(p=>p.getAttribute('d')||'');
				const hasSlash=paths.some(d=>d==='M3 3l18 18');
				if(%t){
					if(paths.length!==1||hasSlash)bad.push('expected plain bell paths, got '+JSON.stringify(paths));
				}else{
					if(paths.length<2||!hasSlash)bad.push('expected crossed-out bell paths, got '+JSON.stringify(paths));
				}
			}
			const bcs=getComputedStyle(btn);
			if(bcs.borderTopWidth!=='0px')
				bad.push('expected header-icon borderless style, got border '+bcs.borderTopWidth);
			const br=btn.getBoundingClientRect(),hr=head.getBoundingClientRect(),cr=card.getBoundingClientRect();
			if(br.width<%d-0.5||br.height<%d-0.5)
				bad.push('button size '+br.width+'x'+br.height+' < %dx%d');
			if(br.left<hr.left-0.5||br.right>hr.right+0.5||br.top<hr.top-0.5||br.bottom>hr.bottom+0.5)
				bad.push('button outside header '+JSON.stringify([br.left,br.right,br.top,br.bottom,hr.left,hr.right,hr.top,hr.bottom]));
			if(cr.left<0||cr.right>window.innerWidth+1||document.documentElement.scrollWidth>window.innerWidth+1)
				bad.push('horizontal overflow at width '+window.innerWidth);
			return {problem:bad.join('; '),markup:svg?svg.innerHTML:''};
		})()`, fmt.Sprintf("%t", wantOn), wantOn, minSide, minSide, minSide, minSide), &out))
		if out.Problem != "" {
			t.Fatalf("sound=%t at %dpx: %s", wantOn, width, out.Problem)
		}
		return out.Markup
	}

	// 1) Initial ON state (bell) at 1280 and 390.
	onMarkup1280 := checkBellState(true, 1280)
	maybeCaptureChatmailShot(t, ctx, "bell-on-1280.png")
	onMarkup390 := checkBellState(true, 390)
	maybeCaptureChatmailShot(t, ctx, "bell-on-390.png")
	if onMarkup1280 == "" || onMarkup1280 != onMarkup390 {
		t.Fatalf("unexpected on-bell SVG markup mismatch: %q vs %q", onMarkup1280, onMarkup390)
	}

	// Verify arrival sound behavior while sound is ON.
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`window.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true})); navigator.vibrate = () => { window.__bellVib = (window.__bellVib || 0) + 1; return true; }; true`, nil),
	); err != nil {
		t.Fatal(err)
	}
	fx.phase.Store(1)
	if err := chromedp.Run(ctx,
		alertPoll(`(() => { const a = document.querySelector('#today-chat-alert'); return !!a && !a.hidden && a.innerText.includes('Ship the fix?') && Number(a.dataset.sounds || 0) === 1; })()`),
	); err != nil {
		t.Fatalf("arrival sound while on: %v", err)
	}

	// 2) Click to turn sound OFF (crossed-out bell) and check at 390 and 1280.
	useChat(t, ctx,
		clickStill("#today-chat-sound"),
		alertPoll(`localStorage.getItem('today.chat.sound') === 'off' && document.querySelector('#today-chat-sound')?.getAttribute('aria-pressed') === 'false'`),
	)
	offMarkup390 := checkBellState(false, 390)
	maybeCaptureChatmailShot(t, ctx, "bell-off-390.png")
	offMarkup1280 := checkBellState(false, 1280)
	maybeCaptureChatmailShot(t, ctx, "bell-off-1280.png")
	if offMarkup1280 == "" || offMarkup1280 != offMarkup390 || offMarkup1280 == onMarkup1280 {
		t.Fatalf("off-bell SVG must match across viewports and differ from on-bell: on=%q off=%q", onMarkup1280, offMarkup1280)
	}

	// 3) Persistence across reload + muted arrival behavior while OFF.
	if err := chromedp.Run(ctx,
		chromedp.Reload(),
		chromedp.WaitVisible("#today-chat-sound", chromedp.ByQuery),
		alertPoll(`!!document.querySelector('#today-chat-input') && localStorage.getItem('today.chat.sound') === 'off'`),
	); err != nil {
		t.Fatal(err)
	}
	checkBellState(false, 1280)
	checkBellState(false, 390)

	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`window.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true})); window.__mutedVib = 0; navigator.vibrate = () => { window.__mutedVib++; return true; }; true`, nil),
	); err != nil {
		t.Fatal(err)
	}
	fx.phase.Store(4)
	var soundsAfterMute, vibAfterMute int
	if err := chromedp.Run(ctx,
		alertPoll(`(() => { const a = document.querySelector('#today-chat-alert'); return !!a && !a.hidden && a.innerText.includes('Book the room?'); })()`),
		chromedp.Evaluate(`Number(document.querySelector('#today-chat-alert')?.dataset.sounds || 0)`, &soundsAfterMute),
		chromedp.Evaluate(`window.__mutedVib || 0`, &vibAfterMute),
	); err != nil {
		t.Fatal(err)
	}
	if soundsAfterMute != 0 || vibAfterMute != 0 {
		t.Fatalf("expected silent arrival when persisted off, got sounds=%d vibrations=%d", soundsAfterMute, vibAfterMute)
	}

	// 4) Click again to turn back ON and verify persistence across reload.
	useChat(t, ctx,
		clickStill("#today-chat-sound"),
		alertPoll(`localStorage.getItem('today.chat.sound') === 'on' && document.querySelector('#today-chat-sound')?.getAttribute('aria-pressed') === 'true'`),
	)
	checkBellState(true, 390)
	if err := chromedp.Run(ctx,
		chromedp.Reload(),
		chromedp.WaitVisible("#today-chat-sound", chromedp.ByQuery),
		alertPoll(`localStorage.getItem('today.chat.sound') === 'on'`),
	); err != nil {
		t.Fatal(err)
	}
	checkBellState(true, 1280)
}
