//go:build verifydom && !windows

package webconsole

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/creack/pty"
	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/webterm"
	"golang.org/x/term"
)

// Observe xterm through its public API. The app has no test-only hooks.
const observeTerminal = `
let XTermClass;
Object.defineProperty(window,'Terminal',{configurable:true,
 get(){return XTermClass},
 set(value){XTermClass=new Proxy(value,{construct(T,args){return window.viewer=new T(...args)}})}
});
window.termText=()=>{const a=viewer.buffer.active;return Array.from({length:a.length},(_,i)=>a.getLine(i).translateToString(true)).join('\n')};
window.received=[];
const NativeSocket=window.WebSocket;
window.WebSocket=class extends NativeSocket {
 constructor(...args){
  super(...args);
  if(new URL(this.url).pathname==='/api/today/terminal'){
   window.received=[];
   this.addEventListener('message',e=>{if(e.data instanceof ArrayBuffer)received.push(...new Uint8Array(e.data))});
  }
 }
};
`

// The browser still runs the shipped xterm, pane and keyboard handlers. Only
// the terminal wire is synthetic so a test can split queries across frames.
const fakeTerminalWire = `
const RealSocket=window.WebSocket;
window.keys=[];
window.opens=[];
window.WebSocket=class extends EventTarget {
 static OPEN=1;
 constructor(url,...args){
  super();
  const u=new URL(url,location.href);
  if(u.pathname!='/api/today/terminal')return new RealSocket(url,...args);
  this.url=u.href; this.readyState=0; this.bufferedAmount=0;
  opens.push(u.searchParams.get("key"));
  window.wire=this;
  setTimeout(()=>{
   this.readyState=1;
   this.emit(new Event('open'));
   this.status({type:'screen',cols:80,rows:24,partial:false,...window.screenCaps});
   this.output('READY');
  },0);
 }
 emit(event){this.dispatchEvent(event);this['on'+event.type]?.(event)}
 output(text){this.emit(new MessageEvent('message',{data:new TextEncoder().encode(text).buffer}))}
 status(obj){this.emit(new MessageEvent('message',{data:JSON.stringify(obj)}))}
 send(data){
  if(typeof data!='string'){keys.push(...new Uint8Array(data));return}
  const {type}=JSON.parse(data);
  if(type==='take'||type==='release')setTimeout(()=>this.status({type:type==='take'?'held':'watch'}),0);
 }
 close(){this.readyState=3;this.emit(new CloseEvent('close'))}
};
`

func terminalProbe(script string) chromedp.Action {
	return chromedp.ActionFunc(func(ctx context.Context) error {
		_, err := page.AddScriptToEvaluateOnNewDocument(observeTerminal + script).Do(ctx)
		return err
	})
}

func requireTerminalButton(t *testing.T, ctx context.Context) {
	t.Helper()
	useChat(t, ctx, chromedp.WaitVisible("#today-chat-input", chromedp.ByQuery))
	if err := chromedp.Run(ctx, waitNoGesture(`[...document.querySelectorAll('#today-chat-slot button')].some(b=>b.offsetWidth&&b.innerText.trim()==='Terminal')`, time.Second)); err != nil {
		t.Fatalf("running agent has no visible Terminal button: %v", err)
	}
}

func mockTerminalPage(t *testing.T, watch, control bool, reason string) context.Context {
	t.Helper()
	caps := map[string]any{"watch": watch, "control": control, "reason": reason}
	raw, _ := json.Marshal(caps)
	base, ctx, _ := todayDOMEnv(t, "<p>feed</p>", func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/today/chat/messages" {
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]any{"can_terminal": true, "messages": []any{}, "seats": []any{
					map[string]any{"id": "session:one", "session_key": "opaque-launch", "agent_key": "one", "name": "Sam <b id=hostile>name</b>", "live": true, "terminal": caps},
				}})
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	if err := chromedp.Run(ctx); err != nil {
		t.Fatal(err)
	}
	useChat(t, ctx, terminalProbe(fakeTerminalWire+"window.screenCaps="+string(raw)), chromedp.EmulateViewport(1320, 820), chromedp.Navigate(base+"/today/"))
	requireTerminalButton(t, ctx)
	if watch {
		useChat(t, ctx, clickChat("Terminal"), chromedp.Poll(`!!window.viewer&&termText().includes("READY")&&opens.join()==="opaque-launch"`, nil))
	}
	return ctx
}

const terminalInput = ".xterm-helper-textarea"

func TestStandaloneTerminalBrowser(t *testing.T) {
	base, ctx, _ := domEnv(t, Options{Terminal: webterm.Options{Shell: []string{"/bin/sh", "-c", `echo READY; while IFS= read -r line; do printf 'shell-%s ' "$line"; stty size; done`}}})
	if err := chromedp.Run(ctx, terminalProbe(""), chromedp.EmulateViewport(1150, 800), chromedp.Navigate(base+"/term/")); err != nil {
		t.Fatal(err)
	}
	useChat(t, ctx, chromedp.Poll(`!!window.viewer&&termText().includes('READY')`, nil), chromedp.Evaluate("window.beforeCols=viewer.cols", nil),
		chromedp.EmulateViewport(810, 640), chromedp.Poll("viewer.cols<beforeCols", nil), chromedp.Evaluate("viewer.paste('probe\\r')", nil),
		chromedp.Poll(`termText().includes('shell-probe '+viewer.rows+' '+viewer.cols)`, nil))
}

func TestTodayTerminalQueries(t *testing.T) {
	ctx := mockTerminalPage(t, true, true, "")
	useChat(t, ctx, chromedp.Focus(terminalInput, chromedp.ByQuery), chromedp.KeyEvent("w"),
		clickChat("Take the keyboard"), seeChat("Give it back"), chromedp.Evaluate(`(()=>{
 const qs=['\x1b[c','\x1b[>c','\x1b[6n','\x1b[?u','\x1b]4;1;?\x07','\x1b]10;?\x07','\x1b]11;?\x07','\x1b[>q','\x1b[?25$p','\x1bP$qm\x1b\\','\x1bP+q544e\x1b\\','\x1b[?1004h'];
 for(let replay=0;replay<2;++replay)for(const q of qs){wire.output(q.slice(0,-1));wire.output(q.slice(-1))}
 wire.output('QUERIES-DONE')
 })()`, nil), chromedp.Poll(`termText().includes("QUERIES-DONE")`, nil),
		chromedp.Focus(terminalInput, chromedp.ByQuery), chromedp.Evaluate(`viewer.blur();viewer.focus()`, nil))
	var sent []int
	useChat(t, ctx, chromedp.Evaluate("keys", &sent))
	if len(sent) > 0 {
		t.Fatalf("watch, query or focus generated keys %v", sent)
	}
	useChat(t, ctx, chromedp.KeyEvent("x"), chromedp.KeyEvent("é"), input.ImeSetComposition("文", 1, 1), input.InsertText("文"),
		chromedp.Poll("keys.length>=6", nil), chromedp.Evaluate("keys", &sent))
	if fmt.Sprint(sent) != fmt.Sprint([]byte("xé文")) {
		t.Fatalf("want one printable key, one accented key and one composition, got %v", sent)
	}
	// Mouse tracking is opt-in from the program, and only real clicks and
	// wheel events may contribute reports while the viewer has control.
	var xy []float64
	useChat(t, ctx,
		chromedp.Evaluate(`keys.length=0;wire.output('\x1b[?1000h\x1b[?1006h')`, nil),
		chromedp.Poll(`viewer.modes.mouseTrackingMode==='vt200'`, nil),
		chromedp.Evaluate(`(()=>{const r=document.querySelector('.xterm-screen').getBoundingClientRect();return [r.left+12,r.top+16]})()`, &xy))
	useChat(t, ctx, chromedp.MouseClickXY(xy[0], xy[1]),
		input.DispatchMouseEvent(input.MouseWheel, xy[0], xy[1]).WithDeltaY(64),
		chromedp.Poll(`String.fromCharCode(...keys).startsWith('\x1b[<0;') && String.fromCharCode(...keys).includes('\x1b[<65;')`, nil))

}

func TestTodayTerminalPaste(t *testing.T) {
	ctx := mockTerminalPage(t, true, true, "")
	useChat(t, ctx, clickChat("Take the keyboard"), seeChat("Give it back"), chromedp.Evaluate(`(()=>{
 window.prompts=0;
 window.confirm=()=>{prompts++;return true};
 window.testPaste=text=>{
   const clip=new DataTransfer();
   clip.setData("text/plain",text);
   viewer.textarea.dispatchEvent(new ClipboardEvent("paste",{clipboardData:clip,bubbles:true,cancelable:true}));
 };
 testPaste("文".repeat(22000));
 })()`, nil), seeChat("64 KiB"), chromedp.Poll("keys.length===0", nil),
		chromedp.Evaluate(`testPaste('one\ntwo');wire.output('\x1b[?2004h')`, nil),
		chromedp.Poll("viewer.modes.bracketedPasteMode", nil), chromedp.Evaluate(`testPaste("a\x1b\n\u009bb")`, nil),
		chromedp.Poll(`prompts===1&&new TextDecoder().decode(new Uint8Array(keys))==="one\rtwo\x1b[200~a\rb\x1b[201~"`, nil),
		chromedp.Evaluate(`wire.status({type:"screen",cols:80,rows:24,partial:true,control:true})`, nil),
		seeChat("Give it back"), seeChat("Showing recent output. Parts of the picture may be missing."),
		chromedp.Evaluate(`wire.output('\x1b[2J\x1b[HUPDATED')`, nil),
		chromedp.Poll(`termText().includes("UPDATED")&&!document.body.innerText.includes("Showing recent output")`, nil),
		clickChat("Give it back"), seeChat("Take the keyboard"))
}

func TestTodayTerminalUntrustedOutput(t *testing.T) {
	ctx := mockTerminalPage(t, true, true, "")
	useChat(t, ctx, chromedp.Evaluate(`(()=>{
 window.titleBefore=document.title;
 window.effects=[];
 window.open=(...args)=>{effects.push(args);return null};
 navigator.clipboard.writeText=()=>effects.push('clipboard');
 Notification.requestPermission=()=>effects.push('permission');
 document.execCommand=cmd=>effects.push(cmd);
 window.confirm=msg=>{window.linkPrompt=msg;return true};
 wire.status({type:"refused",message:"holder <b id=hostile>unsafe</b>"});
 wire.output('\x1b]52;c;U0VDUkVU\x07\x1b]0;BADTITLE\x07\x07\r\n<b id=hostile>SCREEN-MARKER</b>\r\n');
 wire.output('\x1b]8;;https://example.invalid/real\x1b\\label\x1b]8;;\x1b\\');
 })()`, nil), waitNoGesture(`termText().includes("label")&&termText().includes("SCREEN-MARKER")`, 3*time.Second))
	var clean bool
	useChat(t, ctx, chromedp.Evaluate(`!effects.length&&!document.querySelector('#hostile')&&document.title===titleBefore&&
 !JSON.stringify([localStorage,sessionStorage,document.cookie,performance.getEntriesByType('resource').map(e=>e.name)]).includes('SCREEN-MARKER')`, &clean))
	if !clean {
		t.Fatal("terminal content caused a side effect or leaked into storage or a request")
	}
	useChat(t, ctx, chromedp.Evaluate(`(()=>{
 const h=viewer.options.linkHandler;
 if(!h)throw Error('no explicit terminal link handler');
 for(const target of ['javascript:void(0)','file:///tmp/fixture','data:,unsafe','https://example.invalid/real','http://example.invalid/real']){
 h.activate(new MouseEvent('click',{ctrlKey:true,metaKey:true}),target)
 }
 })()`, nil), chromedp.Evaluate(`effects.length===2&&effects.every(([uri,_,flags])=>/^https?:\/\/example\.invalid\/real$/.test(uri)&&flags.includes('noopener'))&&
 (window.linkPrompt||document.body.innerText).includes('http://example.invalid/real')`, &clean))
	if !clean {
		t.Fatal("unsafe link opened, destination hidden or noopener missing")
	}
}

// The assistant answers without a terminal, so its row has no session. A member
// started from Today must keep its own screen when it becomes the assistant.
func TestTodayAssistantKeepsTerminal(t *testing.T) {
	var assigned atomic.Bool
	base, ctx, _ := todayDOMEnv(t, "<p>feed</p>", func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/team":
				writeJSON(w, 200, map[string]any{"members": []any{map[string]any{"name": "sam", "nick": "Sam", "agent_key": "sam-key"}}})
			case "/api/today/chat/messages":
				assistant := map[string]any{"id": "assistant", "name": "Assistant", "live": false}
				if assigned.Load() {
					assistant = map[string]any{"id": "assistant", "name": "Sam", "agent_key": "sam-key", "live": true}
				}
				writeJSON(w, 200, map[string]any{"can_terminal": true, "can_start": true, "needs_assistant": !assigned.Load(), "messages": []any{}, "seats": []any{
					assistant,
					map[string]any{"id": "member:sam", "session_key": "opaque-launch", "agent_key": "sam-key", "name": "sam", "live": true, "terminal": map[string]any{"watch": true, "control": true}},
				}})
			default:
				next.ServeHTTP(w, r)
			}
		})
	})
	if err := chromedp.Run(ctx); err != nil {
		t.Fatal(err)
	}
	useChat(t, ctx, terminalProbe(fakeTerminalWire+`window.screenCaps={"watch":true,"control":true}`), chromedp.EmulateViewport(1320, 820), chromedp.Navigate(base+"/today/"),
		seeChat("Choose an agent to talk to."), chromedp.Click("#today-chat-people [data-agent=sam-key]", chromedp.ByQuery))
	requireTerminalButton(t, ctx)
	assigned.Store(true) // on the Team page
	useChat(t, ctx, chromedp.Reload(), seeChat("Sam"), chromedp.Click("#today-chat-agent", chromedp.ByQuery),
		chromedp.Poll(`document.querySelector("#today-chat-people .tc-agent")?.textContent.includes("your assistant")`, nil))
	requireTerminalButton(t, ctx)
	useChat(t, ctx, clickChat("Terminal"), chromedp.Poll(`opens.join()==="opaque-launch"`, nil))
}

func TestTodayTerminalAvailability(t *testing.T) {
	t.Run("unanswered", todayUnansweredMail)
	ctx := mockTerminalPage(t, false, false, "No capture is available")
	useChat(t, ctx, chromedp.Poll(`[...document.querySelectorAll('button')].some(b=>b.innerText==='Terminal'&&b.disabled&&(b.title||document.body.innerText).includes('No capture'))&&!opens.length`, nil))
	for _, why := range []string{"This agent has no keyboard control", "Keyboard control is not yet available on Windows"} {
		ctx := mockTerminalPage(t, true, false, why)
		useChat(t, ctx, seeChat(why), chromedp.Poll(`![...document.querySelectorAll('button')].some(b=>b.innerText==='Take the keyboard'&&!b.disabled)&&opens.length===1`, nil))
	}
}

// A minimal full-screen child records the actual input bytes on its slave.
// An alternate screen, cursor motion and raw mode exercise terminal semantics
// without depending on an editor's configuration or key bindings.
func TestTodayTerminalFullScreen(t *testing.T) {
	path := os.Getenv("TEST_FULLSCREEN_KEYS")
	if path == "" {
		return
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := term.MakeRaw(0); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("\x1b[?1049h\x1b[2J\x1b[HSCREEN-%d", os.Getpid())
	buf := make([]byte, 256)
	for {
		n, err := os.Stdin.Read(buf)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write(buf[:n]); err != nil {
			t.Fatal(err)
		}
		fmt.Printf("\x1b[3;1HINPUT-%x", buf[:n])
		if bytes.Contains(buf[:n], []byte{'q'}) {
			fmt.Print("\x1b[4;1HFINISHED")
			return
		}
	}
}

func terminalDOMServer(t *testing.T, h http.Handler) (string, context.Context) {
	t.Helper()
	base, ctx, _ := todayDOMEnv(t, "<p>feed</p>", func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/api/today/") {
				h.ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	if err := chromedp.Run(ctx); err != nil {
		t.Fatal(err)
	}
	return base, ctx
}

func terminalTwoTabs(t *testing.T) {
	f := newPTYSuite(t)
	base, first := terminalDOMServer(t, f.h)
	visit := func(ctx context.Context) {
		t.Helper()
		useChat(t, ctx, page.BringToFront(), terminalProbe(""), network.SetCookie(f.cookie.Name, f.cookie.Value).WithURL(base).WithPath("/"), chromedp.Navigate(base+"/today/"), chromedp.Click("#today-chat-people .tc-agent", chromedp.ByQuery))
		requireTerminalButton(t, ctx)
		useChat(t, ctx, clickChat("Terminal"), waitNoGesture(`!!window.viewer&&termText().includes("READY")`, 4*time.Second))
	}
	visit(first)
	second, closeTab := chromedp.NewContext(first)
	defer closeTab()
	if err := chromedp.Run(second); err != nil {
		t.Fatal(err)
	}
	visit(second)
	useChat(t, second, clickChat("Take the keyboard"), seeChat("Give it back"))
	useChat(t, first, page.BringToFront(), clickChat("Take the keyboard"), chromedp.Poll(`/owner on the Brief page/i.test(document.body.innerText)`, nil))
	// Close the holding tab without clicking Give it back.
	closeTab()
	useChat(t, first, clickChat("Take the keyboard"), seeChat("Give it back"))
	if _, err := f.outer.WriteString("L"); err != nil {
		t.Fatal(err)
	}
	useChat(t, first, seeChat("Take the keyboard"), chromedp.Poll(`!document.body.innerText.includes("Give it back")`, nil),
		chromedp.Evaluate("viewer.focus()", nil), chromedp.KeyEvent("x"), chromedp.KeyEvent(kb.Enter))
	if _, err := f.outer.WriteString("!\r"); err != nil {
		t.Fatal(err)
	}
	viewerWait(t, "keystrokes accepted after local reclaim", func() bool { return f.input() == "L!\n" })

	// Kill only this fixture's disposable browser, without any pagehide or
	// WebSocket close callback. Its keyboard must promptly become available.
	useChat(t, first, clickChat("Take the keyboard"), seeChat("Give it back"))
	browser := chromedp.FromContext(first).Browser.Process()
	if browser == nil {
		t.Fatal("missing disposable browser process")
	}
	if err := browser.Kill(); err != nil {
		t.Fatal(err)
	}
	viewerWait(t, "lease remained after browser process was killed", func() bool {
		client, err := agentpty.DialKeyboard(f.c.CtlSock, "next")
		if err != nil {
			return false
		}
		client.Close()
		return true
	})
}

func TestTodayTerminalEndToEnd(t *testing.T) {
	t.Run("TwoTabs", terminalTwoTabs)
	h, _, owner := newTodayChatTestServer(t)
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	dir, err := os.MkdirTemp("/tmp", "tviewer-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock, path := filepath.Join(dir, "ctl"), filepath.Join(dir, "keys")
	log, err := os.Create(filepath.Join(dir, "capture"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { log.Close() })
	child, cancel := context.WithCancel(t.Context())
	cmd := exec.CommandContext(child, os.Args[0], "-test.run=^TestTodayTerminalFullScreen$")
	cmd.Env = append(os.Environ(), "TEST_FULLSCREEN_KEYS="+path)
	tty := make(chan string, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		agentpty.Run(cmd, log, agentpty.Options{CtlSock: sock, Capture: true, OnStart: func(name string) error { tty <- name; return nil }})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("PTY did not close")
		}
	})
	var name string
	select {
	case name = <-tty:
	case <-done:
		t.Fatal("PTY failed to start")
	case <-time.After(5 * time.Second):
		t.Fatal("waiting for PTY")
	}
	device, err := os.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer device.Close()
	size, err := pty.GetsizeFull(device)
	if err != nil {
		t.Fatal(err)
	}
	card := room.Card{ID: "fixture-screen", Nick: "Orchid", Tool: "fixture", Mode: "interactive", PID: cmd.Process.Pid, Cols: int(size.Cols), Rows: int(size.Rows), CtlSock: sock, LogPath: log.Name(), Caps: []string{room.CapKeyboardControl}}
	if err := room.Join(card); err != nil {
		t.Fatal(err)
	}
	defer room.Leave(card.ID)
	banner := fmt.Sprintf("SCREEN-%d", card.PID)
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(15 * time.Millisecond) {
		b, _ := os.ReadFile(log.Name())
		if _, err := os.Stat(sock); err == nil && bytes.Contains(b, []byte(banner)) {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("PTY not ready: %q", b)
		}
	}
	base, ctx := terminalDOMServer(t, h)
	useChat(t, ctx, terminalProbe(""), network.SetCookie(owner.Name, owner.Value).WithURL(base).WithPath("/"), chromedp.EmulateViewport(1300, 820), chromedp.Navigate(base+"/today/"), clickChat("Orchid"))
	requireTerminalButton(t, ctx)
	open := func() {
		t.Helper()
		useChat(t, ctx, clickChat("Terminal"), chromedp.Poll(fmt.Sprintf(`!!window.viewer&&termText().includes(%q)&&viewer.cols===%d&&viewer.rows===%d`, banner, card.Cols, card.Rows), nil))
	}
	open()
	var received string
	useChat(t, ctx, chromedp.Evaluate(`new TextDecoder().decode(new Uint8Array(received))`, &received))
	if b, err := os.ReadFile(log.Name()); err != nil || string(b) != received {
		t.Fatalf("initial capture %q, viewer %q: %v", b, received, err)
	}
	useChat(t, ctx, chromedp.Focus("[role=separator]", chromedp.ByQuery), chromedp.KeyEvent(kb.ArrowRight), layoutWait(`bar.getAttribute('aria-valuenow')==='59'`),
		chromedp.Click("[aria-label='Close page']", chromedp.ByQuery), clickChat("Show brief"),
		chromedp.Click("[aria-label='Close chat']", chromedp.ByQuery), chromedp.Click("#chat-btn", chromedp.ByQuery),
		chromedp.Click(`//button[normalize-space(.)="Chat"]`, chromedp.BySearch), chromedp.Reload(), clickChat("Orchid"))
	open()
	if b, err := os.ReadFile(path); err != nil || len(b) != 0 {
		t.Fatalf("watch typed %q: %v", b, err)
	}
	if sz, err := pty.GetsizeFull(device); err != nil || sz.Rows != size.Rows || sz.Cols != size.Cols {
		t.Fatalf("view resized the PTY: %v %v", sz, err)
	}
	card.Cols, card.Rows = 94, 31
	if err := pty.Setsize(device, &pty.Winsize{Cols: 94, Rows: 31}); err != nil {
		t.Fatal(err)
	}
	device.Close()
	if err := room.Join(card); err != nil {
		t.Fatal(err)
	}
	useChat(t, ctx, chromedp.Poll(`viewer.cols===94&&viewer.rows===31&&!termText().includes("SCREEN-")`, nil), clickChat("Take the keyboard"), seeChat("Give it back"),
		chromedp.Focus(terminalInput, chromedp.ByQuery), chromedp.KeyEvent(kb.Escape), chromedp.KeyEvent(kb.ArrowUp), chromedp.KeyEvent("c", chromedp.KeyModifiers(input.ModifierCtrl)),
		chromedp.Evaluate(`(()=>{const clip=new DataTransfer();clip.setData('text/plain','PASTED');document.activeElement.dispatchEvent(new ClipboardEvent('paste',{clipboardData:clip,bubbles:true,cancelable:true}))})()`, nil))
	for end := time.Now().Add(4 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		b, err := os.ReadFile(path)
		if err == nil && bytes.Equal(bytes.TrimPrefix(b, []byte{12}), []byte("\x1b\x1b[A\x03PASTED")) {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("wrong input on original process %d: %q %v", card.PID, b, err)
		}
	}
	useChat(t, ctx, chromedp.KeyEvent("q"), chromedp.Poll(`termText().includes("FINISHED")&&/ended/i.test(document.body.innerText)&&document.querySelector('#today-chat-to').innerText.includes('not running')&&viewer.element.offsetWidth>0`, nil))
}

func todayUnansweredMail(t *testing.T) {
	for _, mode := range []string{"local", "phone", "authorized phone", "unsigned", "no capture", "answered", "working", "ended"} {
		t.Run(mode, func(t *testing.T) {
			sent := time.Now().UTC().Add(-2 * time.Minute)
			if mode == "local" {
				sent = time.Now().UTC()
			}
			var still atomic.Bool
			status := "waiting"
			if mode == "answered" {
				status = "answered"
			}
			base, ctx, _ := todayDOMEnv(t, "<p>feed</p>", func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != "/api/today/chat/messages" {
						next.ServeHTTP(w, r)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					json.NewEncoder(w).Encode(map[string]any{
						"can_terminal": mode != "unsigned" && mode != "phone", "phone": mode == "phone" || mode == "authorized phone",
						"seats":    []any{map[string]any{"id": "session:one", "session_key": "opaque-launch", "name": "Sam", "live": mode != "ended", "active": mode == "working" && !still.Load(), "terminal": map[string]bool{"watch": mode != "no capture"}}},
						"messages": []any{map[string]any{"seat": "session:one", "role": "owner", "ts": sent, "text": "Check progress", "status": status, "delivery": "Waiting for the session's next turn"}},
					})
				})
			})
			if err := chromedp.Run(ctx); err != nil {
				t.Fatal(err)
			}
			useChat(t, ctx, terminalProbe(fakeTerminalWire+"window.screenCaps={control:true}"), chromedp.EmulateViewport(1300, 820), chromedp.Navigate(base+"/today/"), seeChat("Check progress"))
			if mode == "local" {
				var early bool
				useChat(t, ctx, chromedp.Evaluate(`document.body.innerText.includes("No reply yet")`, &early))
				if early {
					t.Fatal("premature wait notice")
				}
				useChat(t, ctx, chromedp.Evaluate(`(()=>{const now=Date.now; Date.now=()=>now()+61000})()`, nil), seeChat("No reply yet"))
			}
			if mode == "working" {
				var body string
				useChat(t, ctx, seeChat("Sam is still working (2 min)"), chromedp.Evaluate(`document.body.innerText`, &body))
				if strings.Contains(body, "No reply yet") || strings.Contains(body, "View terminal") || strings.Contains(body, "next turn") {
					t.Fatalf("a working agent looks like no reply: %s", body)
				}
				still.Store(true) // its terminal stops without an answer
				useChat(t, ctx, seeChat("No reply yet"), seeChat("View terminal"),
					chromedp.Poll(`document.querySelector("#today-chat-title").parentElement.querySelector(".tc-state").innerText==="ready"`, nil))
				return
			}
			if mode == "ended" {
				useChat(t, ctx, seeChat("session has ended"))
			}
			var note, link bool
			useChat(t, ctx, chromedp.Evaluate(`document.body.innerText.includes('No reply yet')`, &note), chromedp.Evaluate(`document.body.innerText.includes('View terminal')`, &link))
			if note != (mode != "answered" && mode != "ended") || link != (mode == "local" || mode == "authorized phone") {
				t.Fatalf("notice=%t link=%t", note, link)
			}
			if link {
				useChat(t, ctx, clickChat("View terminal"), chromedp.Poll(`opens.length===1&&termText().includes("READY")&&document.body.innerText.includes("Take the keyboard")`, nil))
			}
		})
	}
}

func TestTodayWaitClaudeFromBoard(t *testing.T) {
	fx := &waitFixture{}
	fx.phase.Store(8)
	base, ctx, errs := todayDOMEnv(t, "<html></html>", fx.wrap)
	useChat(t, ctx, terminalProbe(fakeTerminalWire), chromedp.EmulateViewport(390, 844), chromedp.Navigate(base+"/today/"),
		alertPoll(`!!document.querySelector('#today-chat-alert [data-wait-open]')`),
		chromedp.Evaluate(`(async()=>{
 const host=document.body.appendChild(document.createElement('div'));
 const board=await (await fetch('/api/sprint')).json();
 window.bashyBoard.renderNeeds(board,host);
 const buttons=host.querySelectorAll('button[data-wait-open]');
 if(buttons.length!==1 || !host.innerText.includes('Do you want to proceed?')) throw Error('missing permission');
 setTimeout(()=>buttons[0].click(),50);
 return true;
 })()`, nil, chromedp.EvalAsValue, func(p *runtime.EvaluateParams) *runtime.EvaluateParams { return p.WithAwaitPromise(true) }),
		chromedp.Sleep(500*time.Millisecond),
		alertPoll(`window.opens?.length===1 && opens[0]==='key1' && window.viewer && termText().includes('READY') && keys.length===0`))
	assertNoJSErrors(t, "permission from Needs you", errs())
}
