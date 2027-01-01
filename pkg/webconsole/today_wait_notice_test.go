//go:build !windows

package webconsole

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/room"
)

type noticeFixture struct {
	t      *testing.T
	s      *server
	base   string
	cookie *http.Cookie
	screen string
	now    time.Time
	sent   []string
	held   bool
	fail   error
	log    bytes.Buffer
}

const noticeQuestion = "Bash command\n rm SECRETFILE\nDo you want to proceed?\n❯ 1. Yes\n  2. No\nEsc to cancel\n"

func newNoticeFixture(t *testing.T) *noticeFixture {
	isolateNeedsStore(t)
	h, s, cookie := newTodayChatTestServer(t)
	dir := t.TempDir()
	f := &noticeFixture{t: t, s: s, cookie: cookie, screen: filepath.Join(dir, "screen"), now: time.Now()}
	f.write("working\n")
	card := room.Card{ID: "wait-notice", Nick: "Ada", Mode: "interactive", Tool: "claude", PID: os.Getpid(),
		CtlSock: filepath.Join(dir, "ctl"), LogPath: f.screen, Cols: 80, Rows: 24, Caps: []string{room.CapKeyboardControl}}
	if err := room.Join(card); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	f.base = srv.URL
	old := WaitNotice
	WaitNotice = func(_ context.Context, text string) error {
		if f.held {
			return ErrWaitNoticeHeld
		}
		f.sent = append(f.sent, text)
		return f.fail
	}
	t.Cleanup(func() { WaitNotice = old; srv.Close(); room.Leave(card.ID) })
	return f
}

func (f *noticeFixture) write(screen string) {
	if err := os.WriteFile(f.screen, []byte(screen), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

// pass lets the watch run for d.
func (f *noticeFixture) pass(d time.Duration) {
	for end := f.now.Add(d); f.now.Before(end); {
		f.now = f.now.Add(waitNoticeTick)
		// The test may run in a terminal somebody types in.
		if q, ok := f.s.notices.due(f.s.openQuestions(f.now), f.now, func(int) bool { return false }); ok {
			f.s.sendWaitNotice(context.Background(), &f.log, q, f.now)
		}
	}
}

func (f *noticeFixture) read(query string) {
	req, _ := http.NewRequest("GET", f.base+"/api/sprint/needs"+query, nil)
	req.AddCookie(f.cookie)
	res, err := http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != http.StatusOK {
		f.t.Fatalf("%v %v", res, err)
	}
	res.Body.Close()
}

func (f *noticeFixture) want(step string, n int) {
	f.t.Helper()
	if len(f.sent) != n {
		f.t.Fatalf("%s: notices %q, want %d", step, f.sent, n)
	}
}

func TestWaitNoticeOncePerQuestion(t *testing.T) {
	f := newNoticeFixture(t)
	f.pass(5 * time.Minute)
	f.want("a quiet terminal", 0)
	f.write(noticeQuestion)
	f.pass(8 * time.Second)
	f.want("a person may still answer", 0)
	f.pass(2 * time.Minute)
	f.want("nobody answered", 1)
	if !strings.HasSuffix(f.sent[0], " waits for your answer") || strings.Contains(f.sent[0], "SECRETFILE") || strings.Contains(f.sent[0], "proceed") {
		t.Fatalf("the notice must name the agent only: %q", f.sent[0])
	}
	f.write("working again\n")
	f.pass(10 * time.Second)
	f.write(noticeQuestion)
	f.fail = errors.New("no desktop")
	f.pass(time.Minute)
	f.want("asked again", 2)
	if strings.Count(f.log.String(), "no desktop") != 1 {
		t.Fatalf("a failed notice is reported once: %q", f.log.String())
	}
}

func TestWaitNoticeNotWhenAnswered(t *testing.T) {
	f := newNoticeFixture(t)
	f.write(noticeQuestion)
	f.pass(8 * time.Second)
	f.write("working again\n")
	f.pass(time.Minute)
	f.want("answered in time", 0)
}

// Only a chat that has drawn the question counts, not a read of the number.
func TestWaitNoticeNotWhenTheChatShowedIt(t *testing.T) {
	f := newNoticeFixture(t)
	f.write(noticeQuestion)
	f.pass(6 * time.Second)
	open := f.s.openQuestions(f.now)
	if len(open) != 1 {
		t.Fatalf("open questions: %+v", open)
	}
	f.read("")
	if len(f.s.notices.told) != 0 {
		t.Fatal("reading the number counted as shown")
	}
	f.read("?shown=other," + url.QueryEscape(open[0].ids[0]))
	f.pass(2 * time.Minute)
	f.want("shown in the chat", 0)
}

func handOver(t *testing.T, key string) {
	t.Helper()
	t.Setenv("BASHY_AGENT", "wait-notice")
	if _, err := ask.RaiseNeed(ask.NeedSpec{Kind: "approval", Title: "rm SECRETFILE " + key, Key: key, Risk: []string{"access"}, Labels: []string{"terminal-question"}}); err != nil {
		t.Fatal(err)
	}
}

func TestWaitNoticeHandedOverQuestionOnce(t *testing.T) {
	f := newNoticeFixture(t)
	handOver(t, "first")
	f.write(noticeQuestion)
	f.pass(time.Minute)
	f.want("handed over", 1)
	if strings.Contains(f.sent[0], "SECRETFILE") || strings.HasPrefix(f.sent[0], "An agent") {
		t.Fatalf("notice %q", f.sent[0])
	}
	// The request ends without an answer; the question still stands there.
	if err := os.RemoveAll(os.Getenv(ask.DirEnv)); err != nil {
		t.Fatal(err)
	}
	f.pass(3 * time.Minute)
	f.want("the same question on the screen", 1)
	f.write("working again\n")
	f.pass(10 * time.Second)
	f.write(noticeQuestion)
	f.pass(time.Minute)
	f.want("a new question", 2)
	// Handed over only after the notice: still the same question.
	handOver(t, "late")
	f.pass(3 * time.Minute)
	f.want("handed over late", 2)
	// Another question of the same session is its own.
	handOver(t, "second")
	f.pass(time.Minute)
	f.want("a second question", 3)
}

func TestWaitNoticeSharedAndMissedReads(t *testing.T) {
	var n waitNotices
	now, nobody := time.Now(), func(int) bool { return false }
	q := waitQuestion{ids: []string{"a"}, agent: "Ada"}
	n.due([]waitQuestion{q, q}, now, nobody)
	now = now.Add(waitNoticeAfter)
	got, ok := n.due([]waitQuestion{q, q}, now, nobody)
	if !ok {
		t.Fatal("no notice for a terminal with two seats")
	}
	n.shown(got.ids, now)
	if _, ok := n.due([]waitQuestion{q, q}, now, nobody); ok {
		t.Fatal("two seats on one terminal: announced twice")
	}
	n.due(nil, now.Add(waitNoticeTick), nobody) // one read misses the terminal
	for i := range 10 {
		if _, ok := n.due([]waitQuestion{q}, now.Add(time.Duration(i+2)*waitNoticeTick), nobody); ok {
			t.Fatal("announced again after a missed read")
		}
	}
	// Two are due: the second waits a round and leaves when it is answered.
	var two waitNotices
	c, d := waitQuestion{ids: []string{"c"}}, waitQuestion{ids: []string{"d"}}
	two.due([]waitQuestion{c, d}, now, nobody)
	if got, ok := two.due([]waitQuestion{c, d}, now.Add(waitNoticeAfter), nobody); !ok || got.ids[0] != "c" {
		t.Fatalf("first of two: %+v", got)
	} else {
		two.shown(got.ids, now.Add(waitNoticeAfter))
	}
	if _, ok := two.due([]waitQuestion{c}, now.Add(waitNoticeAfter+waitNoticeTick), nobody); ok {
		t.Fatal("announced a question that had been answered")
	}
	// The chat draws a question while a read that began earlier ends.
	b := waitQuestion{ids: []string{"b"}, agent: "Bo"}
	n.shown([]string{"b"}, now)
	n.due(nil, now, nobody)
	n.due([]waitQuestion{b}, now.Add(waitNoticeTick), nobody)
	if _, ok := n.due([]waitQuestion{b}, now.Add(2*waitNoticeAfter), nobody); ok {
		t.Fatal("a late read forgot what the chat had drawn")
	}
}

func TestWaitNoticeWaitsWhileThePersonTypes(t *testing.T) {
	var n waitNotices
	now := time.Now()
	q := []waitQuestion{{ids: []string{"a"}, agent: "Ada", pid: 7}}
	typing := true
	for i := range 20 {
		if _, ok := n.due(q, now.Add(time.Duration(i)*waitNoticeTick), func(pid int) bool { return pid == 7 && typing }); ok {
			t.Fatal("a person at the terminal got a notice")
		}
	}
	typing = false
	if _, ok := n.due(q, now.Add(time.Minute), func(int) bool { return typing }); !ok {
		t.Fatal("no notice after the person left")
	}

	// A process in a terminal of its own, like a session a person opened.
	cmd := exec.Command("cat")
	master, err := pty.Start(cmd)
	if err != nil {
		t.Skip(err)
	}
	defer func() { master.Close(); cmd.Process.Kill(); cmd.Wait() }()
	if typedWithin(cmd.Process.Pid, time.Now().Add(time.Hour), waitNoticeIdle) {
		t.Fatal("an idle terminal counted as typed in")
	}
	// Linux moves a terminal's access time only when a new 8-second step begins
	// (whole seconds), so there one key may stay unseen: type across a full step.
	window, limit := 800*time.Millisecond, 3*time.Second
	if runtime.GOOS == "linux" {
		window, limit = 2*time.Second, 12*time.Second
	}
	typed := func() bool { return typedWithin(cmd.Process.Pid, time.Now(), window) }
	time.Sleep(window + 400*time.Millisecond)
	if typed() {
		t.Fatal("nobody typed yet")
	}
	var next time.Time // when to type again
	for end := time.Now().Add(limit); !typed(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("a key in the terminal was not seen")
		}
		if next.IsZero() || runtime.GOOS == "linux" && time.Now().After(next) {
			if _, err := master.Write([]byte("y\n")); err != nil {
				t.Fatal(err)
			}
			next = time.Now().Add(200 * time.Millisecond)
		}
	}
}

func TestWaitNoticeQuietTimeFixedClock(t *testing.T) {
	// 1. Same open question, quiet then awake: none before end, exactly one after,
	//    and staying open for many ticks produces no second notice.
	t.Run("quiet then awake and many ticks", func(t *testing.T) {
		f := newNoticeFixture(t)
		f.now = time.Date(2027, 1, 5, 22, 30, 0, 0, time.UTC)
		f.held = true
		f.write(noticeQuestion)
		f.pass(2 * time.Minute)
		f.want("held during quiet time", 0)
		if f.log.Len() != 0 {
			t.Fatalf("held notice must not log failure: %q", f.log.String())
		}

		// Quiet time ends at 07:00 next morning; same question is still open.
		f.now = time.Date(2027, 1, 6, 7, 0, 0, 0, time.UTC)
		f.held = false
		f.pass(waitNoticeTick)
		f.want("exactly one notice after quiet time ends", 1)

		// Question stays open for many ticks (> waitNoticeKeep): no second notice.
		f.pass(3 * time.Minute)
		f.want("no second notice while still open", 1)
	})

	// 2. Answered during quiet time: none at all (neither during quiet nor after).
	t.Run("answered during quiet time", func(t *testing.T) {
		f := newNoticeFixture(t)
		f.now = time.Date(2027, 1, 5, 22, 30, 0, 0, time.UTC)
		f.held = true
		f.write(noticeQuestion)
		f.pass(2 * time.Minute)
		f.want("held during quiet time", 0)

		f.write("working again\n")
		f.pass(2 * time.Minute)
		f.now = time.Date(2027, 1, 6, 7, 0, 0, 0, time.UTC)
		f.held = false
		f.pass(2 * time.Minute)
		f.want("none after quiet time when answered during quiet", 0)
	})

	// 3. No quiet time set: announced at once (after waitNoticeAfter).
	t.Run("no quiet time set", func(t *testing.T) {
		f := newNoticeFixture(t)
		f.now = time.Date(2027, 1, 5, 23, 30, 0, 0, time.UTC)
		f.held = false
		f.write(noticeQuestion)
		f.pass(30 * time.Second)
		f.want("announced at once without quiet time", 1)
	})
}
