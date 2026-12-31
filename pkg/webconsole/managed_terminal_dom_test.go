//go:build verifydom && !windows

package webconsole

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/atlas"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
	"golang.org/x/term"
)

func TestManagedTerminalProcess(t *testing.T) {
	if os.Getenv("YOKE_MANAGED_FIXTURE") != "1" {
		return
	}
	if _, err := term.MakeRaw(int(os.Stdin.Fd())); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("CHILD-%d\r\n", os.Getpid())
	var b [1]byte
	for {
		if _, err := os.Stdin.Read(b[:]); err != nil || b[0] == 'q' {
			return
		}
		fmt.Printf("child-key-%d-%c\r\n", os.Getpid(), b[0])
	}
}

func TestManagedTerminalBrowser(t *testing.T) {
	h, _, cookie := newTodayChatTestServer(t)
	home, err := os.MkdirTemp("/tmp", "managed-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_FLEET_DIR", filepath.Join(home, "fleet"))
	t.Setenv("BASHY_ROOM_DIR", filepath.Join(home, "room"))
	t.Setenv("BASHY_MEET_DIR", filepath.Join(home, "meet"))
	t.Setenv("BASHY_FORCE_AGENT_SHELL", "0")
	t.Setenv("YOKE_MANAGED_FIXTURE", "1")
	isolateAssistantMeter(t, home)
	cat := fleet.New()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err = cat.SaveTool(fleet.Tool{Name: "managed-screen-fixture", Kind: fleet.ToolKindCLI, CLI: fleet.ToolCLI{Binary: self, Launch: fleet.ToolLaunch{Exec: "managed-screen-fixture {prompt}", SteerExec: "managed-screen-fixture -test.run=^TestManagedTerminalProcess$"}}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s, err := chat.Start(ctx, "managed-screen-fixture", chat.SessionOptions{Mode: "foreman", Cwd: home, Catalog: cat})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	viewerWait(t, "fixture did not start", func() bool { return strings.Contains(s.Output(), "CHILD-") })
	c, ok := room.PeekMember(s.Card())
	if !ok || c.LogPath == "" {
		t.Fatal("missing launch")
	}
	var pid int
	if _, err = fmt.Sscanf(s.Output(), "CHILD-%d", &pid); err != nil {
		t.Fatal(err, s.Output())
	}
	base, b := terminalDOMServer(t, h)
	useChat(t, b, terminalProbe(""), network.SetCookie(cookie.Name, cookie.Value).WithURL(base).WithPath("/"), chromedp.Navigate(base+"/today/?seat=window:"+team.WindowKey(c)), chromedp.WaitVisible(`//button[normalize-space(.)="Terminal"]`, chromedp.BySearch), clickChat("Terminal"), seeChat("Interactive terminal"), chromedp.Poll(fmt.Sprintf(`!!window.viewer&&termText().includes("CHILD-%d")`, pid), nil))
	for _, letter := range []string{"x", "y"} {
		useChat(t, b, clickChat("Take the keyboard"), seeChat("Give it back"), chromedp.Focus(terminalInput, chromedp.ByQuery), chromedp.KeyEvent(letter), chromedp.Poll(fmt.Sprintf(`termText().includes("child-key-%d-%s")`, pid, letter), nil), chromedp.Click(`//button[normalize-space(.)="Chat"]`, chromedp.BySearch))
		if !s.Live() {
			t.Fatal("detaching stopped the session")
		}
		useChat(t, b, chromedp.WaitVisible(`//button[normalize-space(.)="Terminal"]`, chromedp.BySearch), clickChat("Terminal"), seeChat("Interactive terminal"))
	}
	useChat(t, b, clickChat("Take the keyboard"), seeChat("Give it back"), chromedp.Focus(terminalInput, chromedp.ByQuery), chromedp.KeyEvent("q"))
	viewerWait(t, "child did not finish", func() bool { return !s.Live() })
	if _, err = os.Stat(c.LogPath); !os.IsNotExist(err) {
		t.Fatal("capture survived child")
	}
}

func TestChildTerminalBrowser(t *testing.T) {
	for _, kind := range []string{"Live output only", "Reply text only", "Unavailable", "Denied"} {
		t.Run(kind, func(t *testing.T) {
			h, _, owner, _ := setupTeamTestEnv(t)
			t.Setenv("BASHY_ROOM_DIR", t.TempDir())
			t.Setenv("BASHY_MEET_DIR", t.TempDir())
			isolateNeedsStore(t)
			dir := t.TempDir()
			join := func(c room.Card) room.Card {
				c.PID = os.Getpid()
				if err := room.Join(c); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { room.Leave(c.ID) })
				live, ok := room.PeekMember(c.ID)
				if !ok {
					t.Fatal(c.ID)
				}
				return live
			}
			capture := func(name string) string {
				p := filepath.Join(dir, name)
				if err := os.WriteFile(p, []byte(name), 0600); err != nil {
					t.Fatal(err)
				}
				return p
			}
			parent := join(room.Card{ID: "silas-tm", Mode: "interactive", Nick: "Silas", CtlSock: "parent", LogPath: capture("PARENT")})
			c := room.Card{ID: "child-launch", Mode: "oneshot", Member: "yara-tm", Nick: "Yara", Tool: "fixture", LaunchedBy: parent.ID, LaunchStart: parent.HolderStart, LogPath: capture("CHILD")}
			if kind == "Reply text only" {
				c.Mode = "session"
				c.CtlSock = "answers"
				c.Caps = []string{room.CapReplyText}
			}
			if kind == "Unavailable" {
				c.LogPath = ""
			}
			child := join(c)
			key := team.WindowKey(child)
			base, b, _ := todayDOMEnv(t, "<p>feed</p>", func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if strings.HasPrefix(r.URL.Path, "/api/today/") || r.URL.Path == "/api/team" {
						h.ServeHTTP(w, r)
						return
					}
					next.ServeHTTP(w, r)
				})
			})
			if err := chromedp.Run(b); err != nil {
				t.Fatal(err)
			}
			if kind == "Denied" {
				useChat(t, b, chromedp.Navigate(base+"/today/"), chromedp.Evaluate(fmt.Sprintf(`(()=>{window.denied=false;const ws=new WebSocket("ws://"+location.host+"/api/today/terminal?key=%s");ws.onerror=()=>window.denied=true;ws.onopen=()=>window.opened=true})()`, key), nil), chromedp.Poll("window.denied&&!window.opened", nil))
				return
			}
			useChat(t, b, terminalProbe(""), network.SetCookie(owner.Name, owner.Value).WithURL(base).WithPath("/"), chromedp.Navigate(base+"/today/?seat=window:"+key))
			if kind == "Unavailable" {
				useChat(t, b, seeChat("Unavailable."), chromedp.Poll(`!window.viewer&&[...document.querySelectorAll("button")].some(x=>x.innerText==="Terminal"&&x.disabled)`, nil))
				return
			}
			useChat(t, b, chromedp.WaitVisible(`//button[normalize-space(.)="Terminal"]`, chromedp.BySearch), clickChat("Terminal"), seeChat(kind), chromedp.Poll(`!!window.viewer&&termText().includes("CHILD")&&!termText().includes("PARENT")&&!Array.from(document.querySelectorAll("button")).some(x=>x.innerText==="Take the keyboard"&&!x.disabled)`, nil))
			f, err := os.OpenFile(c.LogPath, os.O_APPEND|os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.WriteString("-UPDATE")
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
			useChat(t, b, chromedp.Poll(`termText().includes("CHILD-UPDATE")`, nil), chromedp.Click(`//button[normalize-space(.)="Chat"]`, chromedp.BySearch))
			if live, ok := room.PeekMember(c.ID); !ok || team.WindowKey(live) != key {
				t.Fatal("detaching lost child")
			}
			useChat(t, b, chromedp.WaitVisible(`//button[normalize-space(.)="Terminal"]`, chromedp.BySearch), clickChat("Terminal"), seeChat(kind))
			room.Leave(c.ID)
			useChat(t, b, chromedp.Poll(`/ended/i.test(document.body.innerText)&&!termText().includes("PARENT")`, nil, chromedp.WithPollingTimeout(3*time.Second)))
		})
	}
}

func TestTerminalWaitingWindowBrowser(t *testing.T) {
	h, _, owner, _ := setupTeamTestEnv(t)
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	isolateNeedsStore(t)
	now := time.Now().UTC()
	var key string
	for i, id := range []string{"wait-launch", "new-launch"} {
		c := room.Card{ID: id, Mode: "interactive", Tool: "fixture", Member: "yara-tm", Nick: "Yara", PID: os.Getpid(), Joined: now.Add(time.Duration(i-2) * time.Minute).Format(time.RFC3339), CtlSock: id, LogPath: filepath.Join(t.TempDir(), "capture"), Sprint: 27, Task: "Check flowers"}
		body := "NEWER"
		if i == 0 {
			body = "WAITING\r\nContinue? (y/n)"
		}
		if err := os.WriteFile(c.LogPath, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		old := now.Add(-time.Minute)
		if err := os.Chtimes(c.LogPath, old, old); err != nil {
			t.Fatal(err)
		}
		if err := room.Join(c); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { room.Leave(id) })
		if i == 0 {
			live, _ := room.PeekMember(id)
			key = team.WindowKey(live)
		}
	}
	feed := newFakeTodayFeed(t, "<p>feed</p>")
	base, b, _ := domEnvWrapped(t, Options{Panels: []Panel{{Name: "today", Label: "Today", Path: "/today/", Mode: atlas.WebProxy, Port: feed.port, Available: true}, {Name: "team", Label: "Team", Path: "/team/", Available: true}}}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/api/today/") || r.URL.Path == "/api/team" {
				h.ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	if err := chromedp.Run(b); err != nil {
		t.Fatal(err)
	}
	const link = `#team-work .tm-work[data-state="waiting_owner"] a[aria-label="Open chat with Yara"]`
	useChat(t, b, terminalProbe(""), network.SetCookie(owner.Name, owner.Value).WithURL(base).WithPath("/"), chromedp.Navigate(base+"/team/"), chromedp.WaitReady(link, chromedp.ByQuery), chromedp.Poll(fmt.Sprintf(`new URL(document.querySelector('%s').href).searchParams.get("seat")==="window:%s"`, link, key), nil))
	useChat(t, b, chromedp.Click(link, chromedp.ByQuery), chromedp.WaitVisible(`//button[normalize-space(.)="Terminal"]`, chromedp.BySearch), clickChat("Terminal"), chromedp.Poll(`!!window.viewer&&termText().includes("WAITING")&&!termText().includes("NEWER")`, nil))
}
