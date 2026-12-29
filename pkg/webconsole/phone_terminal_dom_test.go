//go:build verifydom && !windows

package webconsole

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/qiangli/yoke/pkg/room"
)

// tapTerminal waits until the chat has opened and its Terminal button has kept
// its place for a moment: the messages arrive just after the page and move it.
func tapTerminal() chromedp.Action {
	return chromedp.Tasks{
		chromedp.WaitVisible("#today-chat-terminal", chromedp.ByQuery),
		chromedp.Poll(`(()=>{
			const b=document.querySelector('#today-chat-terminal').getBoundingClientRect(),now=performance.now(),at=[b.x,b.y,b.width,b.height].join();
			if(window.tapAt!==at||!document.querySelector('#today-chat-list')?.children.length){window.tapAt=at;window.tapSince=now}
			return now-window.tapSince>300})()`, nil, chromedp.WithPollingTimeout(6*time.Second)),
		phoneClick("#today-chat-terminal"),
	}
}

func TestPhoneTerminalBrowser(t *testing.T) {
	pt := newPTYSuite(t)
	pt.c.Nick = "Orchid"
	if err := room.Join(pt.c); err != nil {
		t.Fatal(err)
	}
	f, run := phoneBrowser(t)
	run(network.SetCookie(sessionCookie, f.owner.Value).WithURL(f.local.URL+"/"), chromedp.EmulateViewport(390, 844), chromedp.Navigate(f.local.URL+"/today/"), phoneClick("#today-phone"), chromedp.WaitVisible("#phone-allow", chromedp.ByQuery))
	var text string
	run(chromedp.Text("body", &text, chromedp.ByQuery))
	if !strings.Contains(text, "Terminal on phones") || !strings.Contains(text, "permission questions") {
		t.Fatal("missing keyboard warning")
	}

	d, cookie := terminalPhone(t, f)
	run(chromedp.Reload(), phoneClick("#today-phone"), seeChat("Orchid Phone"), seeChat("Remove Terminal"))
	base := fmt.Sprintf("http://127.0.0.1:%d", f.p.port)
	run(terminalProbe(""), network.SetCookie(cookie.Name, cookie.Value).WithURL(base+"/"), chromedp.Navigate(base+"/today/"))
	run(chromedp.Poll(`document.body.innerText.includes('Orchid')`, nil, chromedp.WithPollingTimeout(4*time.Second)))
	run(tapTerminal(), chromedp.Poll(`!!window.viewer&&termText().includes('READY')`, nil, chromedp.WithPollingTimeout(4*time.Second)))
	run(chromedp.Focus(terminalInput, chromedp.ByQuery), chromedp.KeyEvent("w"), clickChat("Take the keyboard"), seeChat("Give it back"), chromedp.Focus(terminalInput, chromedp.ByQuery), chromedp.KeyEvent("x"), chromedp.KeyEvent(kb.Enter))
	viewerWait(t, "missing input", func() bool { return pt.input() != "" })
	if strings.TrimPrefix(pt.input(), "\f") != "x\n" {
		t.Fatalf("unexpected input %q", pt.input())
	}
	run(clickChat("Give it back"))

	// A real phone: the keyboard only opens when a visible field takes the
	// focus inside the tap itself, and it has no Esc or arrow keys.
	var opened, gone bool
	const line = `document.querySelector('.tc-type input')`
	run(chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile, chromedp.EmulateTouch), chromedp.Navigate(base+"/today/"), seeChat("Orchid"), tapTerminal(), seeChat("Take the keyboard"),
		chromedp.Poll(`!document.querySelector('#today-chat-keyboard').disabled`, nil),
		chromedp.Evaluate(`(()=>{document.querySelector('#today-chat-keyboard').click();const f=`+line+`;return !!f&&f.offsetHeight>0&&document.activeElement===f})()`, &opened))
	if !opened {
		t.Fatal("taking the keyboard on a phone does not open a field inside the tap")
	}
	before := pt.input()
	run(seeChat("Give it back"), chromedp.SendKeys(".tc-type input", "from phone", chromedp.ByQuery), chromedp.KeyEvent(kb.Enter))
	viewerWait(t, "missing phone line", func() bool { return strings.HasSuffix(pt.input(), "from phone\n") })
	if got := strings.ReplaceAll(strings.TrimPrefix(pt.input(), before), "\f", ""); got != "from phone\n" {
		t.Fatalf("phone line typed %q", got)
	}
	run(chromedp.Poll(line+`.value===''`, nil))
	before = pt.input()
	run(clickChat("Esc"), clickChat("↓"), clickChat("Enter"))
	viewerWait(t, "missing phone keys", func() bool { return strings.HasSuffix(pt.input(), "\n") && pt.input() != before })
	if got := strings.TrimPrefix(pt.input(), before); got != "\x1b\x1b[B\n" {
		t.Fatalf("phone keys typed %q", got)
	}
	run(chromedp.Evaluate(`document.activeElement===`+line, &opened))
	if !opened {
		t.Fatal("a key button closed the phone keyboard")
	}
	run(clickChat("Give it back"), seeChat("Take the keyboard"), chromedp.Evaluate(`document.querySelector('.tc-type').offsetHeight===0`, &gone))
	if !gone {
		t.Fatal("the typing line stays after giving the keyboard back")
	}
	run(clickChat("Chat"))
	f.post("/api/phone", fmt.Sprintf(`{"device":%q,"terminal":false}`, d.ID), 200)
	run(chromedp.Reload(), seeChat("Allow Terminal for this phone"))
	f.post("/api/phone", fmt.Sprintf(`{"device":%q,"terminal":true}`, d.ID), 200)
	f.post("/api/phone", `{"terminal":false}`, 200)
	run(chromedp.Reload(), seeChat("Orchid"), chromedp.Poll(`document.querySelector("#today-chat-terminal").hidden`, nil))
}
