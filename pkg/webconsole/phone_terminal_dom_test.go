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
	run(phoneClick("#today-chat-terminal"), chromedp.Poll(`!!window.viewer&&termText().includes('READY')`, nil, chromedp.WithPollingTimeout(4*time.Second)))
	run(chromedp.Focus(terminalInput, chromedp.ByQuery), chromedp.KeyEvent("w"), clickChat("Take the keyboard"), seeChat("Give it back"), chromedp.Focus(terminalInput, chromedp.ByQuery), chromedp.KeyEvent("x"), chromedp.KeyEvent(kb.Enter))
	viewerWait(t, "missing input", func() bool { return pt.input() != "" })
	if strings.TrimPrefix(pt.input(), "\f") != "x\n" {
		t.Fatalf("unexpected input %q", pt.input())
	}
	run(clickChat("Give it back"), clickChat("Chat"))
	f.post("/api/phone", fmt.Sprintf(`{"device":%q,"terminal":false}`, d.ID), 200)
	run(chromedp.Reload(), seeChat("Allow Terminal for this phone"))
	f.post("/api/phone", fmt.Sprintf(`{"device":%q,"terminal":true}`, d.ID), 200)
	f.post("/api/phone", `{"terminal":false}`, 200)
	run(chromedp.Reload(), seeChat("Orchid"), chromedp.Poll(`document.querySelector("#today-chat-terminal").hidden`, nil))
}
