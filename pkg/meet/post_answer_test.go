package meet

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/chat"
)

func awaitAnswers(t *testing.T, st *State) {
	t.Helper()
	if done, ok := pendingAnswers.Load(st.ID); ok {
		select {
		case <-done.(chan struct{}):
		case <-time.After(12 * time.Second):
			t.Fatal("room did not finish answering")
		}
	}
}

type concurrentSeats struct {
	started chan string
	release chan struct{}
}

func (r concurrentSeats) Run(ctx context.Context, name string, _ []string, _ string) (string, int, error) {
	r.started <- name
	select {
	case <-r.release:
		return "ready", 0, nil
	case <-ctx.Done():
		return "", 1, ctx.Err()
	}
}

func TestPersonPostsStartAnswers(t *testing.T) {
	st := newRoom(t)
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	seatEverything(t)
	st.Participants = []string{"codex", "claude"}
	st.Human = "organizer"
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	withFakeAgent(t, "answer")
	srv := serveTest(t)
	post := func(text string) {
		resp, body := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": text, "author": st.Human})
		if resp.StatusCode != 200 {
			t.Fatalf("%d %s", resp.StatusCode, body)
		}
	}
	post("@codex status?")
	awaitAnswers(t, st)
	if len(turnsBy(t, st.ID, "codex")) != 1 || len(turnsBy(t, st.ID, "claude")) != 0 {
		t.Fatal("directed page post did not reach just one seat")
	}
	if _, err := GatewayRoom(st.Human, "Duet", "fixture", "room_post", st.ID, "@claude ready?", 0); err != nil {
		t.Fatal(err)
	}
	awaitAnswers(t, st)
	events := mustTranscript(t, st.ID)
	if len(events) != 4 || events[2].OAuthClient == nil || events[3].Speaker != "claude" {
		t.Fatalf("expected one attributed question and one reply per post: %+v", events)
	}
	for _, gateway := range []bool{false, true} {
		r := concurrentSeats{make(chan string, 2), make(chan struct{})}
		apiRunner = func() chat.Runner { return r }
		if gateway {
			if _, err := GatewayRoom(st.Human, "Duet", "fixture", "room_post", st.ID, "everyone?", 0); err != nil {
				t.Fatal(err)
			}
		} else {
			post("everyone?")
		}
		for range 2 {
			select {
			case <-r.started:
			case <-time.After(5 * time.Second):
				close(r.release)
				awaitAnswers(t, st)
				t.Fatal("both seats must start before either finishes")
			}
		}
		close(r.release)
		awaitAnswers(t, st)
	}
	for _, seat := range st.Participants {
		if len(turnsBy(t, st.ID, seat)) != 3 {
			t.Errorf("expected three answers from %s", seat)
		}
	}
}

func TestBoardPostNamesFix(t *testing.T) {
	st := newRoom(t)
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	st.Board = true
	if _, err := postAs(st, "", "", "hello", nil); err == nil || !strings.Contains(err.Error(), "set author") {
		t.Fatalf("missing repair: %v", err)
	}
}

func TestBoardPersonAndRelayRetry(t *testing.T) {
	st := newRoom(t)
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	st.Board = true
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	withFakeAgent(t, "hello")
	srv := serveTest(t)
	resp, body := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"author": st.Human, "to": AllSeats, "text": "from page"})
	if resp.StatusCode != 200 {
		t.Fatalf("page: %d %s", resp.StatusCode, body)
	}
	awaitAnswers(t, st)
	if len(turnsBy(t, st.ID, "codex")) != 1 {
		t.Fatal("no board answer")
	}
	for range 2 {
		if _, err := PostRoomRelay(st.ID, st.Human, "from relay", RoomRelayOrigin{Source: RoomRelayWeb, RequestID: "retry"}); err != nil {
			t.Fatal(err)
		}
	}
	awaitAnswers(t, st)
	if len(turnsBy(t, st.ID, "codex")) != 2 {
		t.Fatal("relay must start exactly one turn")
	}
}

func TestEveryoneStartsColdSeatAlongsideLiveSeat(t *testing.T) {
	st := newRoom(t)
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	seatEverything(t)
	st.Participants = []string{"codex", "claude"}
	st.Human = "organizer"
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	claimSeat(t, "codex", "interactive", "test.sock")
	pushed := captureSteer(t)
	withFakeAgent(t, "ready")
	r := concurrentSeats{make(chan string, 2), make(chan struct{})}
	apiRunner = func() chat.Runner { return r }
	resp, body := doJSON(t, serveTest(t), "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": "everyone?", "to": AllSeats, "author": st.Human})
	if resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	select {
	case <-r.started:
		visible := false
		for _, ev := range mustTranscript(t, st.ID) {
			if ev.Kind == "note" && ev.Text == "starting a turn for claude" {
				visible = true
			}
		}
		if !visible {
			t.Error("missing cold seat acknowledgement while turn is running")
		}
	case <-time.After(5 * time.Second):
		t.Error("cold seat never started")
	}
	close(r.release)
	awaitAnswers(t, st)
	if len(*pushed) != 1 || !strings.Contains((*pushed)[0], "everyone?") || len(turnsBy(t, st.ID, "codex")) != 0 || len(turnsBy(t, st.ID, "claude")) != 1 {
		t.Fatal("expected one live push and one cold answer")
	}
}
