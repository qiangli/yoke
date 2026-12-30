// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
)

// The sky stays light in dark mode, where words are light too. So no words
// stand on it: each has a card under it, also in the panel Plan with me opens.
func TestNoWordsOnTheBackground(t *testing.T) {
	base, ctx, _ := domEnvWrapped(t, Options{}, nil)
	const bare = `(()=>{
const c=document.createElement('canvas').getContext('2d',{willReadFrequently:true});
const alpha=e=>{c.clearRect(0,0,1,1);c.fillStyle='#0000';c.fillStyle=getComputedStyle(e).backgroundColor;c.fillRect(0,0,1,1);return c.getImageData(0,0,1,1).data[3]/255};
const out=new Set(),w=document.createTreeWalker(document.body,NodeFilter.SHOW_TEXT);
while(w.nextNode()){const n=w.currentNode,p=n.parentElement;if(!n.data.trim()||!p.checkVisibility({visibilityProperty:true,opacityProperty:true})||p.closest('script,style'))continue;
let through=1;for(let e=p;e&&e!==document.body;e=e.parentElement)through*=1-alpha(e);
if(through>.3)out.add((p.closest('[id]')?.id||p.tagName)+': '+n.data.trim().slice(0,40))}
return document.body.classList.contains('has-bg')?[...out]:['no background on this page']})()`
	// The lowest contrast of the panel's words, with the light sky behind it.
	const contrast = `(()=>{
const c=document.createElement('canvas').getContext('2d',{willReadFrequently:true});
const on=(under,over)=>{c.fillStyle=under;c.fillRect(0,0,1,1);for(const o of over){c.fillStyle=o;c.fillRect(0,0,1,1)}return [...c.getImageData(0,0,1,1).data].slice(0,3)};
const lum=v=>{const [r,g,b]=v.map(x=>(x/=255)<=.04045?x/12.92:((x+.055)/1.055)**2.4);return .2126*r+.7152*g+.0722*b};
let low=21;const w=document.createTreeWalker(document.querySelector('#bd-plan'),NodeFilter.SHOW_TEXT);
while(w.nextNode()){const p=w.currentNode.parentElement;if(!w.currentNode.data.trim()||!p.checkVisibility())continue;
const cards=[];for(let e=p;e&&e!==document.body;e=e.parentElement)cards.unshift(getComputedStyle(e).backgroundColor);
const a=lum(on('#cfe6f7',cards)),b=lum(on('#cfe6f7',[...cards,getComputedStyle(p).color]));low=Math.min(low,(Math.max(a,b)+.05)/(Math.min(a,b)+.05))}
return matchMedia('(prefers-color-scheme: dark)').matches&&getComputedStyle(document.documentElement).colorScheme==='dark'?low:0})()`
	for _, page := range []string{"sprint", "team"} {
		var got []string
		steps := []chromedp.Action{chromedp.EmulateViewport(1280, 900),
			emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: "dark"}}),
			chromedp.Navigate(base + "/" + page + "/"), chromedp.WaitVisible("#app-foot", chromedp.ByQuery)}
		if page == "sprint" {
			steps = append(steps, chromedp.Evaluate(`document.dispatchEvent(new Event('bashy-plan'))`, nil),
				chromedp.WaitVisible("#bd-plan-talk h3", chromedp.ByQuery))
		}
		if err := chromedp.Run(ctx, append(steps, chromedp.Evaluate(bare, &got))...); err != nil {
			t.Fatalf("%s: %v", page, err)
		}
		if page == "sprint" {
			var low float64
			if err := chromedp.Run(ctx, chromedp.Evaluate(contrast, &low)); err != nil {
				t.Fatal(err)
			}
			if low < 4.5 {
				t.Errorf("Plan with me: contrast %.1f, want 4.5 or more (0: the page is not dark)", low)
			}
		}
		if len(got) != 0 {
			t.Errorf("%s: words stand on the background: %q", page, got)
		}
		if dir := os.Getenv("BASHY_TEST_SHOTS"); dir != "" {
			var buf []byte
			if chromedp.Run(ctx, chromedp.Sleep(400*time.Millisecond), chromedp.CaptureScreenshot(&buf)) == nil {
				_ = os.WriteFile(filepath.Join(dir, "dark-"+page+".png"), buf, 0o644)
			}
		}
	}
}
