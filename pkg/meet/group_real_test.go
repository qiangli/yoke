package meet

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
)

type steerCall struct {
	Card room.Card
	From string
	Line string
}

func setupGroupRealCards(t *testing.T, initial []room.Card) *[]room.Card {
	t.Helper()
	cards := append([]room.Card(nil), initial...)
	oldCards, oldSteer, oldBrief := todayCards, todaySteer, briefSteer
	oldOwner := todayLocalOwner
	todayCards = func() ([]room.Card, error) { return append([]room.Card(nil), cards...), nil }
	todayLocalOwner = func(room.Card) bool { return true }
	t.Cleanup(func() {
		todayCards, todaySteer, briefSteer = oldCards, oldSteer, oldBrief
		todayLocalOwner = oldOwner
	})
	return &cards
}

func liveCardFor(t *testing.T, agent, sock string) room.Card {
	t.Helper()
	start, ok := room.PIDStart(os.Getpid())
	if !ok || start == "" {
		start = "1"
	}
	return room.Card{
		ID:          agent,
		Member:      agent,
		Nick:        agent,
		Tool:        "codex",
		Mode:        "interactive",
		PID:         os.Getpid(),
		HolderStart: start,
		CtlSock:     sock,
	}
}

func captureGroupSteers(t *testing.T, errFn func(room.Card) error) (*[]steerCall, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var calls []steerCall
	fn := func(c room.Card, from, line string) (chat.SteerReceipt, error) {
		mu.Lock()
		calls = append(calls, steerCall{Card: c, From: from, Line: line})
		mu.Unlock()
		if errFn != nil {
			if err := errFn(c); err != nil {
				return chat.SteerReceipt{}, err
			}
		}
		return chat.SteerReceipt{Queued: true}, nil
	}
	todaySteer = fn
	briefSteer = fn
	return &calls, &mu
}

func signGroupVouchedReq(method, urlStr, body, user, rel, secret string) *http.Request {
	r := httptest.NewRequest(method, urlStr, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.RemoteAddr = "127.0.0.1:1234"
	prefix := "/h/demo/meet"
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	r.Header.Set(coopauth.HdrForwardedPrefix, prefix)
	r.Header.Set(coopauth.HdrRemoteUser, user)
	r.Header.Set(coopauth.HdrRemoteEmail, user)
	r.Header.Set(coopauth.HdrIdentityTs, ts)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(user + "\n\n" + prefix + "\n" + ts))
	r.Header.Set(coopauth.HdrIdentitySig, hex.EncodeToString(mac.Sum(nil)))
	r.Header.Set(coopauth.HdrRelationship, rel)
	mac = hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("v2\n" + rel + "\n\n\n\n" + user + "\n" + prefix + "\n" + ts))
	r.Header.Set(coopauth.HdrRelationshipSig, hex.EncodeToString(mac.Sum(nil)))
	return r
}

// A-275: Addressed agent with a running session receives the group message
// once through 1:1 mail delivery, naming the group and answer command. No
// second copy is started, and its answer appears under its name.
func TestGroupRunningSessionGetsMessageOnce(t *testing.T) {
	t.Run("dedup-multiple-seats", func(t *testing.T) {
		chatRoomEnv(t)
		seatEverything(t)
		t.Setenv("BASHY_PRINCIPAL", "dhnt:person/"+fixtureHuman)
		// Also seat fixtureToA as assistant so TodaySeats lists two seats for the same card.
		cmd := team.NewTeamCmd()
		cmd.SetArgs([]string{"assign", "assistant", "--to", fixtureToA})
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}

		card := liveCardFor(t, fixtureToA, "groupreal-sock-a")
		setupGroupRealCards(t, []room.Card{card})
		steers, steerMu := captureGroupSteers(t, nil)

		oldRunner := apiRunner
		apiRunner = func() chat.Runner {
			t.Error("started a second copy for an agent with a running session")
			return fakeRunner{reply: "unexpected copy"}
		}
		t.Cleanup(func() { apiRunner = oldRunner })

		srv := serveTest(t)
		st := createChatRoomForTest(t, srv, "Release check", []string{fixtureToA}, []string{fixtureCc})

		resp, raw := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": "status check and eta"})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("post: %d (%s)", resp.StatusCode, raw)
		}
		awaitAnswers(t, &st)

		steerMu.Lock()
		gotSteers := append([]steerCall(nil), *steers...)
		steerMu.Unlock()
		if len(gotSteers) != 1 {
			t.Fatalf("running session received %d deliveries, want 1: %+v", len(gotSteers), gotSteers)
		}
		line := gotSteers[0].Line
		if !strings.Contains(line, "Release check") || !strings.Contains(line, st.ID) {
			t.Errorf("delivered message does not name the group: %q", line)
		}
		if !strings.Contains(strings.ToLower(line), "not approval") {
			t.Errorf("delivered message missing non-approval guard: %q", line)
		}
		wantCmd := "bashy meet tell " + st.ID + " --as " + fixtureToA + " --reply-to "
		if !strings.Contains(line, wantCmd) {
			t.Errorf("delivered message missing answer command %q: %q", wantCmd, line)
		}
		if !strings.Contains(line, "do not put anything from private chats into the group") {
			t.Errorf("delivered message missing private-chat boundary: %q", line)
		}
		if !strings.Contains(line, "do not agree to work without a record") {
			t.Errorf("delivered message missing no-unrecorded-work boundary: %q", line)
		}
		if !strings.Contains(line, "status check and eta") {
			t.Errorf("delivered message missing question text: %q", line)
		}

		// No note should clear roomWriters while waiting, and the message stays unread.
		for _, e := range mustTranscript(t, st.ID) {
			if e.Kind == "note" {
				t.Errorf("unexpected room note while waiting for running session: %+v", e)
			}
		}
		directed, _, _, _, err := UnreadRecords(st.ID, fixtureToA, 0)
		if err != nil || len(directed) != 1 || directed[0].Event.Text != "status check and eta" {
			t.Fatalf("unread mail while waiting = %+v, err=%v", directed, err)
		}
		qID := directed[0].Event.ID
		if qID == "" || !strings.Contains(line, "--reply-to "+qID) {
			t.Fatalf("expected message ID %q in delivered reply command %q", qID, line)
		}

		// Running session answers into the group under its name naming the message.
		ans, err := PostAsReply(st.ID, fixtureToA, "", qID, "ETA is 14:00")
		if err != nil {
			t.Fatalf("agent answer PostAs: %v", err)
		}
		if ans.Speaker != fixtureToA || ans.Kind != "message" || ans.Text != "ETA is 14:00" {
			t.Fatalf("recorded answer = %+v", ans)
		}
		directed, _, _, _, err = UnreadRecords(st.ID, fixtureToA, 0)
		if err != nil || len(directed) != 0 {
			t.Fatalf("unread mail after answering = %+v, err=%v (want 0)", directed, err)
		}
	})
	// Also verify the real 1:1 transport (chat.SteerAsPerson / bus.PostSteer)
	// without stubbing todaySteer/briefSteer delivers once to the live card.
	t.Run("real-steer-inbox", func(t *testing.T) {
		chatRoomEnv(t)
		seatEverything(t)
		t.Setenv("BASHY_PRINCIPAL", "dhnt:person/"+fixtureHuman)
		start, ok := room.PIDStart(os.Getpid())
		if !ok || start == "" {
			t.Skip("no process start time")
		}
		if err := room.Join(room.Card{
			ID:          "fixture-session-real",
			Member:      fixtureToA,
			Nick:        "Rilke",
			Tool:        "codex",
			Mode:        "interactive",
			PID:         os.Getpid(),
			HolderStart: start,
			CtlSock:     "fixture",
			Caps:        []string{chat.SteerInboxPrefix + "chat-steer-groupreal"},
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { room.Leave("fixture-session-real") })
		oldRunner := apiRunner
		apiRunner = func() chat.Runner {
			t.Error("started a copy when live steer inbox session was running")
			return fakeRunner{reply: "unexpected"}
		}
		t.Cleanup(func() { apiRunner = oldRunner })

		srv := serveTest(t)
		st := createChatRoomForTest(t, srv, "Real steer check", []string{fixtureToA}, []string{fixtureCc})
		resp, raw := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": "ping live inbox"})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("post: %d (%s)", resp.StatusCode, raw)
		}
		awaitAnswers(t, &st)

		posts, _, _, err := bus.Unseen("chat-steer-groupreal", 10)
		if err != nil || len(posts) != 1 || !posts[0].Steer {
			t.Fatalf("expected 1 steered message in bus inbox, got %d: %+v err=%v", len(posts), posts, err)
		}
		if !strings.Contains(posts[0].Body, "Real steer check") ||
			!strings.Contains(posts[0].Body, "bashy meet tell "+st.ID+" --as "+fixtureToA) ||
			!strings.Contains(posts[0].Body, "ping live inbox") {
			t.Fatalf("unexpected steered body: %q", posts[0].Body)
		}
	})
}

// A-277: Agent text in a group starts nobody (neither copies nor running
// sessions), a Cc reader cannot answer, and a session's reply room is fixed.
func TestGroupAgentTextStartsNobody(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)

	cardB := liveCardFor(t, fixtureToB, "groupreal-sock-b")
	setupGroupRealCards(t, []room.Card{cardB})
	steers, steerMu := captureGroupSteers(t, nil)

	var copyMu sync.Mutex
	var copies []string
	oldRunner := apiRunner
	apiRunner = func() chat.Runner {
		return fakeRunnerFunc(func(agent string) string {
			copyMu.Lock()
			copies = append(copies, agent)
			copyMu.Unlock()
			return "noted; @" + fixtureToB + ", please take over"
		})
	}
	t.Cleanup(func() { apiRunner = oldRunner })

	srv := serveTest(t)
	st := createChatRoomForTest(t, srv, "No loops", []string{fixtureToA, fixtureToB}, []string{fixtureCc})
	otherRoom := createChatRoomForTest(t, srv, "Other room", []string{fixtureToB}, []string{fixtureCc})

	// Person's post reaches A (copy) and B (running session) once each.
	resp, raw := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": "initial question"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post: %d (%s)", resp.StatusCode, raw)
	}
	awaitAnswers(t, &st)

	// Agent posts into the group with an @mention and explicit To -> starts nobody.
	resp, raw = doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{
		"author": fixtureToA,
		"to":     fixtureToB,
		"text":   "@" + fixtureToB + ", please run deploy",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("agent post: %d (%s)", resp.StatusCode, raw)
	}
	awaitAnswers(t, &st)

	steerMu.Lock()
	steerCount := len(*steers)
	steerMu.Unlock()
	if steerCount != 1 {
		t.Fatalf("running session steered %d times, want 1 (agent post must not steer)", steerCount)
	}
	copyMu.Lock()
	copyCount := len(copies)
	copyMu.Unlock()
	if copyCount != 1 {
		t.Fatalf("copy ran %d times, want 1", copyCount)
	}

	// Agent cannot answer into another group where it is not in ChatTo.
	if _, err := PostAs(otherRoom.ID, fixtureToA, "", "cross-room reply"); err == nil {
		t.Fatal("agent answered into a group where it is not in To")
	}
	// Cc reader cannot answer.
	if _, err := PostAs(st.ID, fixtureCc, "", "cc reply"); err == nil {
		t.Fatal("Cc agent answer was accepted")
	}
}

// A-278: Only the computer's owner reaches running sessions; another member or
// a visitor keeps read-only fresh copies and never reaches the running session.
func TestGroupNonOwnerNeverReachesRunningSession(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)

	const ssoSecret = "groupreal-test-sso-secret"
	t.Setenv("BASHY_MEET_SSO_SECRET", ssoSecret)

	cardA := liveCardFor(t, fixtureToA, "groupreal-sock-a")
	setupGroupRealCards(t, []room.Card{cardA})
	steers, steerMu := captureGroupSteers(t, nil)

	var copyMu sync.Mutex
	var copyCount int
	oldRunner := apiRunner
	apiRunner = func() chat.Runner {
		return fakeRunnerFunc(func(string) string {
			copyMu.Lock()
			copyCount++
			copyMu.Unlock()
			return "read-only copy reply"
		})
	}
	t.Cleanup(func() { apiRunner = oldRunner })

	// 1. A room owned by another member on the host.
	memberSt, err := Create(CreateOptions{
		Topic:     "Member room",
		ChatTo:    []string{fixtureToA},
		ChatCc:    []string{fixtureCc},
		Human:     "other-member",
		Initiator: "other-member",
	})
	if err != nil {
		t.Fatal(err)
	}
	h := Handler(context.Background())
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "http://localhost/api/rooms/"+memberSt.ID+"/post", strings.NewReader(`{"author":"other-member","text":"hello from member"}`))
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("other-member post = %d (%s)", rec.Code, rec.Body.String())
	}
	awaitAnswers(t, memberSt)

	// 2. A vouched non-owner (RelMember and RelAccount) on an owner room, even if
	// admitted as an observer.
	ownerSt, err := Create(CreateOptions{
		Topic:     "Shared check",
		ChatTo:    []string{fixtureToA},
		ChatCc:    []string{fixtureCc},
		Human:     fixtureHuman,
		Initiator: fixtureHuman,
	})
	if err != nil {
		t.Fatal(err)
	}
	ownerSt.Observers = append(ownerSt.Observers, "guest@example.com")
	if err := ownerSt.save(); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{coopauth.RelMember, coopauth.RelAccount} {
		vRec := httptest.NewRecorder()
		vReq := signGroupVouchedReq(http.MethodPost, "http://localhost/api/rooms/"+ownerSt.ID+"/post", `{"text":"hello from `+rel+`"}`, "guest@example.com", rel, ssoSecret)
		h.ServeHTTP(vRec, vReq)
		if vRec.Code != http.StatusOK {
			t.Fatalf("vouched %s post = %d (%s)", rel, vRec.Code, vRec.Body.String())
		}
		awaitAnswers(t, ownerSt)
	}

	steerMu.Lock()
	gotSteers := len(*steers)
	steerMu.Unlock()
	if gotSteers != 0 {
		t.Fatalf("non-owner/visitor steered running session %d times, want 0: %+v", gotSteers, *steers)
	}
	// 3. A vouched RelOwner request on the owner's room reaches the running session.
	vOwnerRec := httptest.NewRecorder()
	vOwnerReq := signGroupVouchedReq(http.MethodPost, "http://localhost/api/rooms/"+ownerSt.ID+"/post", `{"text":"hello from owner"}`, fixtureHuman, coopauth.RelOwner, ssoSecret)
	h.ServeHTTP(vOwnerRec, vOwnerReq)
	if vOwnerRec.Code != http.StatusOK {
		t.Fatalf("vouched RelOwner post = %d (%s)", vOwnerRec.Code, vOwnerRec.Body.String())
	}
	awaitAnswers(t, ownerSt)
	steerMu.Lock()
	afterOwnerSteers := len(*steers)
	steerMu.Unlock()
	if afterOwnerSteers != 1 {
		t.Fatalf("vouched RelOwner steered running session %d times, want 1", afterOwnerSteers)
	}
	copyMu.Lock()
	afterOwnerCopies := copyCount
	copyMu.Unlock()
	if afterOwnerCopies != 3 {
		t.Fatalf("vouched RelOwner started a copy (%d total, want 3)", afterOwnerCopies)
	}
}

// A-279: Two addressed agents — one running and one not running — each get
// the message once, keep unread mail until answered, and answer under their names.
func TestGroupTwoAddressedAgents(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)

	cardA := liveCardFor(t, fixtureToA, "groupreal-sock-a")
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
	st := createChatRoomForTest(t, srv, "Two agents", []string{fixtureToA, fixtureToB}, []string{fixtureCc})
	resp, raw := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": "both please check"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post: %d (%s)", resp.StatusCode, raw)
	}
	awaitAnswers(t, &st)

	steerMu.Lock()
	gotSteers := append([]steerCall(nil), *steers...)
	steerMu.Unlock()
	if len(gotSteers) != 1 || gotSteers[0].Card.ID != fixtureToA {
		t.Fatalf("steers = %+v, want 1 delivery to %s", gotSteers, fixtureToA)
	}
	copyMu.Lock()
	gotCopied := append([]string(nil), copied...)
	copyMu.Unlock()
	if len(gotCopied) != 1 || gotCopied[0] != "claude" {
		t.Fatalf("copied = %v, want [claude]", gotCopied)
	}

	// Running agent keeps unread mail until it answers; answered copy is marked seen.
	dirA, _, _, _, err := UnreadRecords(st.ID, fixtureToA, 0)
	if err != nil || len(dirA) != 1 {
		t.Fatalf("%s unread = %+v (err=%v), want 1", fixtureToA, dirA, err)
	}
	dirB, _, _, _, err := UnreadRecords(st.ID, fixtureToB, 0)
	if err != nil || len(dirB) != 0 {
		t.Fatalf("%s unread = %+v (err=%v), want 0", fixtureToB, dirB, err)
	}
	// Cc still gets no turn or steer.
	if len(turnsBy(t, st.ID, fixtureCc)) != 0 {
		t.Fatalf("Cc agent got turns")
	}

	if _, err := PostAsReply(st.ID, fixtureToA, "", dirA[0].Event.ID, "live answer from A"); err != nil {
		t.Fatal(err)
	}
	dirA, _, _, _, err = UnreadRecords(st.ID, fixtureToA, 0)
	if err != nil || len(dirA) != 0 {
		t.Fatalf("%s unread after answering = %+v (err=%v), want 0", fixtureToA, dirA, err)
	}
}

// A-280: When a running session ends before answering, no second copy is
// started and the message stays unread mail for that agent.
func TestGroupAgentEndsBeforeAnswering(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)

	cardA := liveCardFor(t, fixtureToA, "groupreal-sock-a")
	cards := setupGroupRealCards(t, []room.Card{cardA})
	captureGroupSteers(t, nil)

	oldRunner := apiRunner
	apiRunner = func() chat.Runner {
		t.Error("started a copy when running session ended before answering")
		return fakeRunner{reply: "unexpected copy"}
	}
	t.Cleanup(func() { apiRunner = oldRunner })

	srv := serveTest(t)
	st := createChatRoomForTest(t, srv, "Ended session", []string{fixtureToA}, []string{fixtureCc})
	resp, raw := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": "keep this unread"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post: %d (%s)", resp.StatusCode, raw)
	}
	awaitAnswers(t, &st)

	// Session ends before answering.
	*cards = nil

	directed, _, _, _, err := UnreadRecords(st.ID, fixtureToA, 0)
	if err != nil || len(directed) != 1 || directed[0].Event.Text != "keep this unread" {
		t.Fatalf("unread after session ended = %+v (err=%v), want message kept unread", directed, err)
	}

	// Also if steer fails because the session died right at delivery, no copy runs and mail stays unread.
	cardB := liveCardFor(t, fixtureToB, "groupreal-sock-b")
	*cards = []room.Card{cardB}
	captureGroupSteers(t, func(c room.Card) error {
		if c.ID == fixtureToB {
			return errors.New("broken pipe")
		}
		return nil
	})
	st2 := createChatRoomForTest(t, srv, "Died at steer", []string{fixtureToB}, []string{fixtureCc})
	resp, raw = doJSON(t, srv, "POST", "/api/rooms/"+st2.ID+"/post", map[string]string{"text": "still unread on error"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post st2: %d (%s)", resp.StatusCode, raw)
	}
	awaitAnswers(t, &st2)
	directed2, _, _, _, err := UnreadRecords(st2.ID, fixtureToB, 0)
	if err != nil || len(directed2) != 1 || directed2[0].Event.Text != "still unread on error" {
		t.Fatalf("unread after steer error = %+v (err=%v), want message kept unread", directed2, err)
	}
}

type fakeRunnerFunc func(agent string) string

func (f fakeRunnerFunc) Run(_ context.Context, agent string, _ []string, _ string) (string, int, error) {
	return f(agent), 0, nil
}

// Gita point 1: An answer is tied to the room, the agent, and the exact message
// it answers. Answering one question never clears another, also not newer mail.
func TestGroupTwoQuestionsReplyTiedToMessage(t *testing.T) {
	t.Run("two-questions-and-out-of-order", func(t *testing.T) {
		chatRoomEnv(t)
		seatEverything(t)
		t.Setenv("BASHY_PRINCIPAL", "dhnt:person/"+fixtureHuman)

		cardA := liveCardFor(t, fixtureToA, "groupreal-sock-a")
		setupGroupRealCards(t, []room.Card{cardA})
		steers, steerMu := captureGroupSteers(t, nil)

		srv := serveTest(t)
		st := createChatRoomForTest(t, srv, "Two questions", []string{fixtureToA}, []string{fixtureCc})
		other := createChatRoomForTest(t, srv, "Other group", []string{fixtureToA}, []string{fixtureCc})

		resp, raw := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": "first question ETA?"})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("post 1: %d (%s)", resp.StatusCode, raw)
		}
		awaitAnswers(t, &st)

		resp, raw = doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": "second question tests?"})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("post 2: %d (%s)", resp.StatusCode, raw)
		}
		awaitAnswers(t, &st)

		directed, _, _, _, err := UnreadRecords(st.ID, fixtureToA, 0)
		if err != nil || len(directed) != 2 {
			t.Fatalf("unread before reply = %d (%+v), err=%v, want 2", len(directed), directed, err)
		}
		q1ID, q1Seq := directed[0].Event.ID, directed[0].Seq
		q2ID, q2Seq := directed[1].Event.ID, directed[1].Seq
		if q1ID == "" || q2ID == "" || q1ID == q2ID {
			t.Fatalf("distinct message IDs required: q1=%q q2=%q", q1ID, q2ID)
		}
		if got := SeenSeq(st.ID, fixtureToA); got != 0 {
			t.Fatalf("SeenSeq = %d, want 0", got)
		}
		steerMu.Lock()
		gotSteers := append([]steerCall(nil), *steers...)
		steerMu.Unlock()
		if len(gotSteers) != 2 ||
			!strings.Contains(gotSteers[0].Line, "--reply-to "+q1ID) ||
			!strings.Contains(gotSteers[1].Line, "--reply-to "+q2ID) {
			t.Fatalf("expected --reply-to IDs in steers: %+v", gotSteers)
		}

		// Untargeted post (no reply-to) must not clear either question.
		if _, err := PostAs(st.ID, fixtureToA, "", "untargeted note"); err != nil {
			t.Fatal(err)
		}
		directed, _, _, _, err = UnreadRecords(st.ID, fixtureToA, 0)
		if err != nil || len(directed) != 2 {
			t.Fatalf("untargeted post cleared unread mail: len=%d", len(directed))
		}

		// Wrong room or wrong agent cannot use q1ID.
		if _, err := PostAsReply(other.ID, fixtureToA, "", q1ID, "wrong room"); err == nil {
			t.Fatal("accepted reply-to from a different room")
		}
		if _, err := PostAsReply(st.ID, fixtureCc, "", q1ID, "cc reply"); err == nil {
			t.Fatal("accepted reply-to from Cc agent")
		}

		// Reply to Q1 via CLI `meet tell --as ... --reply-to q1ID`: Q2 must stay unread,
		// while HistoryRecords keeps both Q1 and Q2 with original IDs/sequences,
		// excludes delivery receipts and own posts, and preserves recipient filtering.
		tell := newTellCmd()
		tell.SetArgs([]string{st.ID, "--as", fixtureToA, "--reply-to", q1ID, "ETA is 14:00"})
		if err := tell.Execute(); err != nil {
			t.Fatalf("meet tell --reply-to: %v", err)
		}
		directed, _, _, _, err = UnreadRecords(st.ID, fixtureToA, 0)
		if err != nil || len(directed) != 1 || directed[0].Event.ID != q2ID || directed[0].Seq != q2Seq {
			t.Fatalf("unread after replying Q1 = %+v (err=%v), want only Q2 (%s, seq=%d)", directed, err, q2ID, q2Seq)
		}
		h, hOther, _, err := HistoryRecords(st.ID, fixtureToA, 0)
		if err != nil || len(h) != 2 {
			t.Fatalf("history=%d want 2, err=%v (%+v)", len(h), err, h)
		}
		if len(hOther) != 0 {
			t.Fatalf("history other=%+v, want empty (receipts/own replies excluded)", hOther)
		}
		if h[0].Event.ID != q1ID || h[0].Seq != q1Seq || h[1].Event.ID != q2ID || h[1].Seq != q2Seq {
			t.Fatalf("history altered IDs/seqs after Q1 reply: got (%s:%d, %s:%d), want (%s:%d, %s:%d)",
				h[0].Event.ID, h[0].Seq, h[1].Event.ID, h[1].Seq, q1ID, q1Seq, q2ID, q2Seq)
		}
		ccHistDir, ccHistOther, _, err := HistoryRecords(st.ID, fixtureCc, 0)
		if err != nil || len(ccHistDir) != 0 {
			t.Fatalf("Cc history leaked directed records: dir=%+v err=%v", ccHistDir, err)
		}
		for _, r := range ccHistOther {
			if r.Event.Kind == "delivery" || addressedEvent(r.Event) {
				t.Fatalf("Cc history other leaked addressed/receipt record: %+v", r)
			}
		}

		// Post Q3, then reply to Q3 out of order -> Q2 must STILL remain unread,
		// and HistoryRecords keeps Q1, Q2, Q3 with their original IDs and sequences!
		resp, raw = doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": "third question deploy?"})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("post 3: %d (%s)", resp.StatusCode, raw)
		}
		awaitAnswers(t, &st)
		directed, _, _, _, err = UnreadRecords(st.ID, fixtureToA, 0)
		if err != nil || len(directed) != 2 {
			t.Fatalf("unread with Q2+Q3 = %+v, want 2", directed)
		}
		q3ID, q3Seq := directed[1].Event.ID, directed[1].Seq
		if _, err := PostAsReply(st.ID, fixtureToA, "", q3ID, "deploy ready"); err != nil {
			t.Fatal(err)
		}
		directed, _, _, _, err = UnreadRecords(st.ID, fixtureToA, 0)
		if err != nil || len(directed) != 1 || directed[0].Event.ID != q2ID || directed[0].Seq != q2Seq {
			t.Fatalf("out-of-order reply to Q3 cleared Q2: %+v, err=%v", directed, err)
		}
		h, _, _, err = HistoryRecords(st.ID, fixtureToA, 0)
		if err != nil || len(h) != 3 ||
			h[0].Event.ID != q1ID || h[0].Seq != q1Seq ||
			h[1].Event.ID != q2ID || h[1].Seq != q2Seq ||
			h[2].Event.ID != q3ID || h[2].Seq != q3Seq {
			t.Fatalf("history after out-of-order Q3 reply = %+v err=%v", h, err)
		}

		// Finally reply to Q2 -> 0 unread, all 3 remain in HistoryRecords.
		if _, err := PostAsReply(st.ID, fixtureToA, "", q2ID, "tests pass"); err != nil {
			t.Fatal(err)
		}
		directed, _, _, _, err = UnreadRecords(st.ID, fixtureToA, 0)
		if err != nil || len(directed) != 0 {
			t.Fatalf("unread after answering all = %+v, err=%v, want 0", directed, err)
		}
		h, _, _, err = HistoryRecords(st.ID, fixtureToA, 0)
		if err != nil || len(h) != 3 ||
			h[0].Event.ID != q1ID || h[0].Seq != q1Seq ||
			h[1].Event.ID != q2ID || h[1].Seq != q2Seq ||
			h[2].Event.ID != q3ID || h[2].Seq != q3Seq {
			t.Fatalf("history after answering all = %+v err=%v", h, err)
		}
	})

	t.Run("copy-reply-does-not-clear-newer-mail", func(t *testing.T) {
		chatRoomEnv(t)
		seatEverything(t)
		setupGroupRealCards(t, nil)

		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		var calls int
		oldRunner := apiRunner
		apiRunner = func() chat.Runner {
			return concurrentCopyRunner{onRun: func() string {
				calls++
				if calls == 1 {
					entered <- struct{}{}
					<-release
				}
				return "copy answer"
			}}
		}
		t.Cleanup(func() { apiRunner = oldRunner })

		srv := serveTest(t)
		st := createChatRoomForTest(t, srv, "Concurrent copy", []string{fixtureToB}, []string{fixtureCc})

		resp, raw := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": "first copy question"})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("post 1: %d (%s)", resp.StatusCode, raw)
		}
		<-entered

		// Post a second question directly while the first copy turn is in flight
		// (without running a second turn yet, simulating newer mail arriving before reply).
		q2, err := PostAs(st.ID, st.Human, "", "newer mail while copy runs")
		if err != nil {
			t.Fatal(err)
		}
		close(release)
		awaitAnswers(t, &st)

		directed, _, _, _, err := UnreadRecords(st.ID, fixtureToB, 0)
		if err != nil || len(directed) != 1 || directed[0].Event.ID != q2.ID {
			t.Fatalf("completed copy cleared newer mail: unread=%+v err=%v, want only %s", directed, err, q2.ID)
		}
		h, _, _, err := HistoryRecords(st.ID, fixtureToB, 0)
		if err != nil || len(h) != 2 || h[1].Event.ID != q2.ID || h[1].Seq != directed[0].Seq {
			t.Fatalf("copy HistoryRecords=%+v err=%v, want both questions with original IDs/seqs", h, err)
		}
	})
}

type concurrentCopyRunner struct {
	onRun func() string
}

func (b concurrentCopyRunner) Run(_ context.Context, _ string, _ []string, _ string) (string, int, error) {
	return b.onRun(), 0, nil
}

// Gita point 3: queued, handed over but not confirmed, answered, and failed are
// distinct states using SteerReceipt; one failed agent never hides another
// that is still waiting, and a late answer still arrives.
func TestGroupDeliveryStatesAndMixedFailureLateAnswer(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)
	t.Setenv("BASHY_PRINCIPAL", "dhnt:person/"+fixtureHuman)

	cardA := liveCardFor(t, fixtureToA, "groupreal-sock-a")
	cardB := liveCardFor(t, fixtureToB, "groupreal-sock-b")
	setupGroupRealCards(t, []room.Card{cardA, cardB})

	receipts := map[string]chat.SteerReceipt{
		fixtureToA: {ID: fixtureToA, Queued: true},
		fixtureToB: {ID: fixtureToB}, // handed over, not confirmed
	}
	errs := map[string]error{}
	todaySteer = func(c room.Card, _ string, _ string) (chat.SteerReceipt, error) {
		if e := errs[c.ID]; e != nil {
			return chat.SteerReceipt{}, e
		}
		return receipts[c.ID], nil
	}
	briefSteer = todaySteer

	srv := serveTest(t)
	st := createChatRoomForTest(t, srv, "States check", []string{fixtureToA, fixtureToB}, []string{fixtureCc})
	resp, raw := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": "check states"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post: %d (%s)", resp.StatusCode, raw)
	}
	awaitAnswers(t, &st)

	var dA, dB Event
	for _, e := range mustTranscript(t, st.ID) {
		if e.Kind == "delivery" && e.Speaker == fixtureToA {
			dA = e
		}
		if e.Kind == "delivery" && e.Speaker == fixtureToB {
			dB = e
		}
	}
	if dA.Status != "queued" {
		t.Fatalf("queued steer receipt recorded status %q, want %q", dA.Status, "queued")
	}
	if dB.Status != "unconfirmed" {
		t.Fatalf("unconfirmed steer receipt recorded status %q, want %q", dB.Status, "unconfirmed")
	}

	// Mixed failure + late answer: B fails, A stays queued, note names only B,
	// and A's late answer still arrives and clears only A's unread mail.
	errs[fixtureToB] = errors.New("broken pipe")
	stMix := createChatRoomForTest(t, srv, "Mixed failure", []string{fixtureToA, fixtureToB}, []string{fixtureCc})
	resp, raw = doJSON(t, srv, "POST", "/api/rooms/"+stMix.ID+"/post", map[string]string{"text": "mixed check"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post mixed: %d (%s)", resp.StatusCode, raw)
	}
	awaitAnswers(t, &stMix)

	var mixA, mixB Event
	var notes []Event
	for _, e := range mustTranscript(t, stMix.ID) {
		if e.Kind == "delivery" && e.Speaker == fixtureToA {
			mixA = e
		}
		if e.Kind == "delivery" && e.Speaker == fixtureToB {
			mixB = e
		}
		if e.Kind == "note" {
			notes = append(notes, e)
		}
	}
	if mixA.Status != "queued" || mixB.Status != "failed" {
		t.Fatalf("mixed delivery states: A=%q B=%q, want A=queued B=failed", mixA.Status, mixB.Status)
	}
	if len(notes) != 1 || !strings.Contains(notes[0].Text, fixtureToB) || strings.Contains(notes[0].Text, fixtureToA) {
		t.Fatalf("mixed failure note = %+v, want note naming only %s", notes, fixtureToB)
	}

	dirA, _, _, _, err := UnreadRecords(stMix.ID, fixtureToA, 0)
	if err != nil || len(dirA) != 1 {
		t.Fatalf("A unread before late answer = %+v err=%v", dirA, err)
	}
	ans, err := PostAsReply(stMix.ID, fixtureToA, "", dirA[0].Event.ID, "late answer from A")
	if err != nil {
		t.Fatalf("late answer PostAsReply: %v", err)
	}
	if ans.Status != "answered" {
		t.Fatalf("late answer status = %q, want answered", ans.Status)
	}
	dirA, _, _, _, err = UnreadRecords(stMix.ID, fixtureToA, 0)
	if err != nil || len(dirA) != 0 {
		t.Fatalf("A unread after late answer = %+v err=%v", dirA, err)
	}
	dirB, _, _, _, err := UnreadRecords(stMix.ID, fixtureToB, 0)
	if err != nil || len(dirB) != 1 {
		t.Fatalf("B unread after A answered = %+v err=%v, want 1", dirB, err)
	}
	// Failure notes carry reply_to of the human question they belong to.
	var qMixID string
	for _, e := range mustTranscript(t, stMix.ID) {
		if e.Kind == "human" {
			qMixID = e.ID
			break
		}
	}
	if qMixID == "" || notes[0].ReplyTo != qMixID {
		t.Fatalf("failure note ReplyTo = %q, want %q", notes[0].ReplyTo, qMixID)
	}
	// HistoryRecords for both A (answered) and B (unanswered) preserves the
	// human question and excludes delivery receipts.
	hA, hAOther, _, err := HistoryRecords(stMix.ID, fixtureToA, 0)
	if err != nil || len(hA) != 1 || hA[0].Event.ID != qMixID {
		t.Fatalf("HistoryRecords(A) = %+v err=%v, want qMixID=%q", hA, err, qMixID)
	}
	for _, r := range append(hA, hAOther...) {
		if r.Event.Kind == "delivery" {
			t.Fatalf("HistoryRecords leaked delivery receipt: %+v", r)
		}
	}
	hB, _, _, err := HistoryRecords(stMix.ID, fixtureToB, 0)
	if err != nil || len(hB) != 1 || hB[0].Event.ID != qMixID {
		t.Fatalf("HistoryRecords(B) = %+v err=%v, want qMixID=%q", hB, err, qMixID)
	}
}

func TestGroupFailureAndTimeoutNotesCarryReplyTo(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)
	setupGroupRealCards(t, nil)

	oldRunner := apiRunner
	apiRunner = func() chat.Runner {
		return concurrentCopyRunnerRunErr{onRun: func(ctx context.Context) error {
			return context.DeadlineExceeded
		}}
	}
	t.Cleanup(func() { apiRunner = oldRunner })

	srv := serveTest(t)
	st := createChatRoomForTest(t, srv, "Timeout reply_to", []string{fixtureToA}, []string{fixtureCc})
	resp, raw := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": "will timeout"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post: %d (%s)", resp.StatusCode, raw)
	}
	awaitAnswers(t, &st)

	var qID string
	var timeoutNote Event
	for _, e := range mustTranscript(t, st.ID) {
		if e.Kind == "human" {
			qID = e.ID
		}
		if e.Kind == "note" {
			timeoutNote = e
		}
	}
	if qID == "" || timeoutNote.ReplyTo != qID {
		t.Fatalf("timeout note = %+v, want ReplyTo=%q", timeoutNote, qID)
	}
}

type concurrentCopyRunnerRunErr struct {
	onRun func(context.Context) error
}

func (b concurrentCopyRunnerRunErr) Run(ctx context.Context, _ string, _ []string, _ string) (string, int, error) {
	return "", 1, b.onRun(ctx)
}
