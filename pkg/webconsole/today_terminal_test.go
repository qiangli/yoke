//go:build verifydom && !windows

package webconsole

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/atlas"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
)

func terminalSeats(time.Time) ([]role.SprintSeat, error) {
	return []role.SprintSeat{{Number: 17, Open: true, Title: "fixtures", Holder: "manager", Reviewer: "supervisor"}}, nil
}

func TestTodayTerminalAgent(t *testing.T) {
	name := os.Getenv("TEST_TODAY_TERMINAL")
	if name == "" {
		return
	}
	role.SprintSeats = terminalSeats
	if err := room.Join(room.Card{ID: name, PID: os.Getpid(), CtlSock: os.Getenv("TEST_TODAY_SOCKET"), Mode: "interactive", Tool: "fixture"}); err != nil {
		t.Fatal(err)
	}
	defer room.Leave(name)
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "Owner mail for "+name+":17.") || !strings.HasSuffix(strings.TrimRight(line, "\r\n"), "Message: exact  words!") {
		t.Fatal(line, err)
	}
	_, rest, ok := strings.Cut(line, "assistant reply ")
	if !ok {
		t.Fatal(line)
	}
	cmd := meet.NewMeetCmd()
	cmd.SetArgs([]string{"dm", "assistant", "reply", strings.Fields(rest)[0], "--json", "--", "received by " + name})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
}

func TestTodayTerminalRoundTrip(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_MEET_DIR", filepath.Join(home, "meet"))
	t.Setenv("BASHY_ROOM_DIR", filepath.Join(home, "room"))
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	t.Setenv("USER", currentOSUser())
	prev := role.SprintSeats
	role.SprintSeats = terminalSeats
	t.Cleanup(func() { role.SprintSeats = prev })
	feed := newFakeTodayFeed(t, "<p>feed</p>")
	s, h, closer, err := newHandler(Options{Ctx: t.Context(), Names: []string{"127.0.0.1"}, Panels: []Panel{{Name: "today", Label: "Today", Path: "/today/", Mode: atlas.WebProxy, Port: feed.port, Available: true}}})
	if err != nil {
		t.Fatal(err)
	}
	defer closer()
	s.initLoginSessions()
	srv := httptest.NewServer(h)
	defer srv.Close()
	token, err := s.sessions.Mint(currentOSUser())
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(srv.URL)
	alloc, stop := chromedp.NewExecAllocator(t.Context(), browserOpts()...)
	defer stop()
	browser, closeBrowser := chromedp.NewContext(alloc)
	defer closeBrowser()
	ctx, cancel := context.WithTimeout(browser, 40*time.Second)
	defer cancel()
	if err := chromedp.Run(ctx, network.SetCookie(sessionCookie, token).WithDomain(u.Hostname()).WithPath("/"), chromedp.Navigate(srv.URL+"/today/"), chromedp.WaitReady("#today-chat-people .tc-agent", chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"manager", "supervisor"} {
		dir, err := os.MkdirTemp("/tmp", "today-")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dir)
		socket := filepath.Join(dir, "ctl")
		cmd := exec.Command(os.Args[0], "-test.run=^TestTodayTerminalAgent$")
		cmd.Env = append(os.Environ(), "TEST_TODAY_TERMINAL="+name, "TEST_TODAY_SOCKET="+socket)
		done := make(chan error, 1)
		go func() {
			var log bytes.Buffer
			code, _, err := agentpty.Run(cmd, &log, agentpty.Options{CtlSock: socket, MaxRuntime: 20 * time.Second})
			if err != nil || code != 0 {
				done <- fmt.Errorf("agent %d: %v %s", code, err, log.String())
				return
			}
			done <- nil
		}()
		for end := time.Now().Add(8 * time.Second); ; time.Sleep(25 * time.Millisecond) {
			_, live, _ := room.Find(name)
			if _, err := os.Stat(socket); live && err == nil {
				break
			}
			select {
			case err := <-done:
				t.Fatal("early exit", err)
			default:
			}
			if time.Now().After(end) {
				t.Fatal("terminal did not join")
			}
		}
		if name == "supervisor" {
			if err := chromedp.Run(ctx, chromedp.Click("#today-chat-agent", chromedp.ByQuery)); err != nil {
				t.Fatal(err)
			}
		}
		if err := chromedp.Run(ctx, chromedp.Click(`//button[.//strong[text()="`+name+`"]]`, chromedp.BySearch), chromedp.SendKeys("#today-chat-input", "exact  words!", chromedp.ByQuery), chromedp.Click("#today-chat-send", chromedp.ByQuery)); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if err := chromedp.Run(ctx, chromedp.Poll(fmt.Sprintf("document.querySelector('#today-chat-list').innerText.includes(%q)", "received by "+name), nil, chromedp.WithPollingTimeout(18*time.Second))); err != nil {
			t.Fatal(err)
		}
	}
}
