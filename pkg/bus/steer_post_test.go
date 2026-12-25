package bus

import (
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/agentpty"
)

// A steer inbox is typed into a terminal, so mail never enters one.
func TestSteerInboxTakesNoMail(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_MB_DIR", t.TempDir())
	for _, to := range []string{"chat-steer-x", "@chat-steer-x", " Weave-Steer-3-9 "} {
		if _, err := Send(SendRequest{From: "worker", To: to, Body: "/exit"}); err == nil || !strings.Contains(err.Error(), "bashy mb send SESSION") {
			t.Errorf("Send to %q: %v", to, err)
		}
		if _, err := PostMessageSeq(Post{From: "worker", To: to, Body: "/exit"}); err == nil {
			t.Errorf("a post to %q was accepted", to)
		}
	}
	if err := PostSteer(Post{From: "boss", To: "worker", Body: "x"}); err == nil {
		t.Error("a steer went to an ordinary inbox")
	}
	if err := PostSteer(Post{From: "boss", To: "chat-steer-x", Body: "/compact"}); err != nil {
		t.Fatal(err)
	}
	posts, err := Posts()
	if err != nil || len(posts) != 1 || !posts[0].Steer {
		t.Fatalf("%+v %v", posts, err)
	}
}

// A line of mail is never a command of the terminal it is typed into.
func TestMailIsNoCommand(t *testing.T) {
	for in, want := range map[string]string{
		"/exit": "[message] /exit", " \n/exit": "[message] /exit", "!rm x": "[message] !rm x", "\x1b/exit": "[message] /exit",
		"[mb] from a: hi": "[mb] from a: hi", "hello": "hello", "": "",
	} {
		if got := agentpty.TextFrame(mailLine(in)); got != want+"\r\n" {
			t.Errorf("%q is typed as %q", in, got)
		}
	}
}
