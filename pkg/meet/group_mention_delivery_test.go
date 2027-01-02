package meet

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/room"
)

// Joined check of A-274 (@name) and A-275/A-279 (group delivery): the
// members an @name calls are exactly the ones the group delivery reaches.
// A running agent named with @name gets the message once in its session;
// a To member left out by the @name gets no steer, no copy and no unread
// mail. The next message without @name reaches the whole To line again.
// The relay path (a page post through a gateway) carries the same @name
// line and a message id like a direct post.
func TestGroupMentionAndDeliveryAgree(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)

	cardA := liveCardFor(t, fixtureToA, "join-sock-a")
	setupGroupRealCards(t, []room.Card{cardA})
	steers, steerMu := captureGroupSteers(t, nil)

	var copyMu sync.Mutex
	var copied []string
	oldRunner := apiRunner
	apiRunner = func() chat.Runner {
		return fakeRunnerFunc(func(agent string) string {
			copyMu.Lock()
			copied = append(copied, runnerAgent(agent))
			copyMu.Unlock()
			return "copy answer from " + runnerAgent(agent)
		})
	}
	t.Cleanup(func() { apiRunner = oldRunner })

	srv := serveTest(t)
	st := createChatRoomForTest(t, srv, "Mention and delivery", []string{fixtureToA, fixtureToB}, []string{fixtureCc})
	post := func(text string) Event {
		t.Helper()
		resp, raw := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": text})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("post %q: %d (%s)", text, resp.StatusCode, raw)
		}
		var ev Event
		if err := json.Unmarshal(raw, &ev); err != nil {
			t.Fatal(err)
		}
		awaitAnswers(t, &st)
		return ev
	}
	counts := func() (int, []string) {
		steerMu.Lock()
		n := len(*steers)
		for _, s := range *steers {
			if s.Card.ID != fixtureToA {
				t.Fatalf("steer to %s, want only %s", s.Card.ID, fixtureToA)
			}
		}
		steerMu.Unlock()
		copyMu.Lock()
		defer copyMu.Unlock()
		return n, append([]string(nil), copied...)
	}
	unread := func(who string) int {
		t.Helper()
		recs, _, _, _, err := UnreadRecords(st.ID, who, 0)
		if err != nil {
			t.Fatal(err)
		}
		return len(recs)
	}

	// @B only: the running A is not steered, only B's copy answers.
	ev := post("@" + fixtureToB + " only you, please.")
	if ev.ID == "" || ev.To != fixtureToB || len(ev.AlsoTo) != 0 {
		t.Fatalf("@B post = id %q to %q also %v", ev.ID, ev.To, ev.AlsoTo)
	}
	if n, c := counts(); n != 0 || len(c) != 1 {
		t.Fatalf("@B: steers %d copies %v, want 0 and one copy", n, c)
	}
	if unread(fixtureToA) != 0 {
		t.Fatalf("@B: %s has unread mail it was never sent", fixtureToA)
	}

	// @A only: one delivery into A's running session, no copy, A unread 1.
	ev = post("@" + fixtureToA + " and now you.")
	if ev.ID == "" || ev.To != fixtureToA || len(ev.AlsoTo) != 0 {
		t.Fatalf("@A post = id %q to %q also %v", ev.ID, ev.To, ev.AlsoTo)
	}
	if n, c := counts(); n != 1 || len(c) != 1 {
		t.Fatalf("@A: steers %d copies %v, want 1 and still one copy", n, c)
	}
	if unread(fixtureToA) != 1 || unread(fixtureToB) != 0 {
		t.Fatalf("@A: unread A=%d B=%d, want 1 and 0", unread(fixtureToA), unread(fixtureToB))
	}

	// Without @name the whole To line is reached again; Cc never.
	post("Back to everyone.")
	if n, c := counts(); n != 2 || len(c) != 2 {
		t.Fatalf("everyone: steers %d copies %v, want 2 and two copies", n, c)
	}
	if len(turnsBy(t, st.ID, fixtureCc)) != 0 {
		t.Fatalf("Cc agent got turns")
	}

	// The relay path addresses by the same @name line and ids the message.
	rel, err := PostRoomRelay(st.ID, st.Human, "@"+strings.ToUpper(fixtureToB)+" via the relay",
		RoomRelayOrigin{Source: RoomRelayWeb, RequestID: "join-mention"})
	if err != nil {
		t.Fatal(err)
	}
	if rel.ID == "" || rel.To != fixtureToB || len(rel.AlsoTo) != 0 {
		t.Fatalf("relay post = id %q to %q also %v, want an id and only %s", rel.ID, rel.To, rel.AlsoTo, fixtureToB)
	}
	awaitAnswers(t, &st)
	if n, _ := counts(); n != 2 {
		t.Fatalf("relay @B steered the running %s", fixtureToA)
	}
}
