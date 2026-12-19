package chat

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/room"
)

// Sprint 938, story 13ce8497: an answered request continues its requester's
// live session with one fixed-format line. End to end with a stand-in
// session: the request is raised by the session's agent, answered by the
// person through ask.Decide, and the line arrives on the session's control
// socket through the steer of `bashy chat steer`.

const answerSecrets = "TITLE-SECRET LABEL-SECRET REASON-SECRET"

// answerEnv isolates the room, the bus and the approvals queue, captures the
// frames typed into stand-in sessions, and puts a requester session on the
// room. It returns the frames and the requester's card.
func answerEnv(t *testing.T, card room.Card) *[]string {
	t.Helper()
	setTestHome(t, t.TempDir())
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_MB_DIR", t.TempDir())
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	t.Setenv(ask.DirEnv, t.TempDir())
	t.Setenv("BASHY_SPRINT", "")
	t.Setenv("WEAVE_STORY", "")
	for _, k := range []string{"BASHY_AGENT_ID", "WEAVE_AGENT", "BASHY_INSTANCE"} {
		t.Setenv(k, "")
	}
	t.Setenv("BASHY_PRINCIPAL", "olivia")
	var frames []string
	oldSend, oldFirst := steerSend, steerInterruptFirst
	t.Cleanup(func() { steerSend, steerInterruptFirst = oldSend, oldFirst })
	steerInterruptFirst = func(string) bool { return false }
	steerSend = func(sock, frame string) error {
		frames = append(frames, sock+"|"+frame)
		return nil
	}
	card.PID = os.Getpid()
	if card.Mode == "" {
		card.Mode = "interactive"
	}
	if err := room.Join(card); err != nil {
		t.Fatal(err)
	}
	return &frames
}

// raiseAndAnswer raises a needs request as the session's agent and answers it
// as the person, with free text in every field a person or a request writes.
func raiseAndAnswer(t *testing.T, requester, verdict string) ask.Request {
	t.Helper()
	t.Setenv("BASHY_AGENT", requester)
	r, err := ask.RaiseNeed(ask.NeedSpec{
		Kind:    "approval",
		Title:   "Ship it? TITLE-SECRET",
		Options: []ask.ApprovalOption{{ID: "yes", Name: "LABEL-SECRET"}, {ID: "hold"}},
		Key:     "s938-" + verdict,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASHY_AGENT", "")
	option := "yes"
	if verdict == ask.VerdictDeny {
		option = "hold"
	}
	if _, err := ask.Decide(r.ID, ask.Decision{Verdict: verdict, OptionID: option, Reason: "REASON-SECRET"},
		ask.DecideOpts{Caller: ask.Caller{Human: "olivia"}, Via: ask.ViaBoard}); err != nil {
		t.Fatalf("the person's answer must succeed: %v", err)
	}
	return r
}

func deliveryRecord(t *testing.T, id string) ask.Delivery {
	t.Helper()
	rec, ok := ask.LoadDelivery(id)
	if !ok {
		t.Fatalf("request %s has no delivery record", id)
	}
	return rec
}

func wantOneLine(t *testing.T, frames []string, sock, line string) {
	t.Helper()
	if len(frames) != 1 || frames[0] != sock+"|"+agentpty.TextFrame(line) {
		t.Fatalf("frames = %q, want the one line %q on %s", frames, line, sock)
	}
	for _, secret := range strings.Fields(answerSecrets) {
		if strings.Contains(frames[0], secret) {
			t.Fatalf("steer frame carries free text %q: %q", secret, frames[0])
		}
	}
}

func TestNeedAnswerSteersRequesterSession(t *testing.T) {
	frames := answerEnv(t, room.Card{ID: "codex-048a683b", Tool: "codex", CtlSock: "ctl-codex"})
	r := raiseAndAnswer(t, "codex-048a683b", ask.VerdictAllow)
	wantOneLine(t, *frames, "ctl-codex",
		"bashy approve: request "+r.ID+" answered allow, option yes; details: bashy approve show "+r.ID)
	if rec := deliveryRecord(t, r.ID); rec.To != "codex-048a683b" || rec.Steer != "delivered" || rec.Notice == "" {
		t.Fatalf("delivery = %+v, want the notice attempted and the steer delivered", rec)
	}
}

func TestNeedDenyIsSteeredLikeAllow(t *testing.T) {
	frames := answerEnv(t, room.Card{ID: "codex-048a683b", Tool: "codex", CtlSock: "ctl-codex"})
	r := raiseAndAnswer(t, "codex-048a683b", ask.VerdictDeny)
	wantOneLine(t, *frames, "ctl-codex",
		"bashy approve: request "+r.ID+" answered deny, option hold; details: bashy approve show "+r.ID)
	if rec := deliveryRecord(t, r.ID); rec.Steer != "delivered" {
		t.Fatalf("delivery = %+v, want the deny steered", rec)
	}
}

// A log-only session (no control socket, no steer inbox) only reads its mail.
func TestNeedNonSteerableSessionKeepsInboxNotice(t *testing.T) {
	frames := answerEnv(t, room.Card{ID: "codex-048a683b", Tool: "codex"})
	r := raiseAndAnswer(t, "codex-048a683b", ask.VerdictAllow)
	if len(*frames) != 0 {
		t.Fatalf("a session that is not steerable was typed into: %q", *frames)
	}
	rec := deliveryRecord(t, r.ID)
	if rec.Notice != "sent" && rec.Notice != "undeliverable" {
		t.Fatalf("delivery = %+v, want the inbox notice attempted and recorded", rec)
	}
	if rec.Steer != "not made" || !strings.Contains(rec.SteerCause, "no live steerable session") {
		t.Fatalf("delivery = %+v, want the steer recorded as not made with its reason", rec)
	}
}

// A visible trust prompt refuses the steer, as `bashy chat steer` does.
func TestNeedSteerRefusedAtVisiblePrompt(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "codex-session.log")
	if err := os.WriteFile(logPath, []byte(
		"Folder access\r\nTrust this folder? Continue only if you trust these files.\r\n› 1. Trust and continue\r\n  2. Back\r\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	frames := answerEnv(t, room.Card{ID: "codex-048a683b", Tool: "codex", CtlSock: "ctl-codex", LogPath: logPath})
	r := raiseAndAnswer(t, "codex-048a683b", ask.VerdictAllow)
	if len(*frames) != 0 {
		t.Fatalf("a session showing a trust prompt was typed into: %q", *frames)
	}
	rec := deliveryRecord(t, r.ID)
	if rec.Notice == "" || rec.Steer != "refused" || !strings.Contains(rec.SteerCause, "prompt visible") {
		t.Fatalf("delivery = %+v, want the notice attempted and the steer refused at the prompt", rec)
	}
}
