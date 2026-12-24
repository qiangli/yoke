package meet

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRoomRelayTranscriptAndConnectedDevice(t *testing.T) {
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_MEET_SSO_SECRET", "meet-fixture-secret")
	t.Setenv("BASHY_MEET_KLATCH_SECRET", "relay-fixture-secret")
	t.Setenv("BASHY_MEET_KLATCH_PREFIX", "/klatch")
	const author, reader, outsider = "author@example.test", "reader@example.test", "outsider@example.test"
	st, err := Create(CreateOptions{Topic: "Relay", Board: true, Human: author})
	if err != nil {
		t.Fatal(err)
	}
	st.Observers = []string{reader}
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	backend := Handler(t.Context())
	request := func(ctx context.Context, method, path, body, member, prefix string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(ctx, method, "http://localhost"+path, strings.NewReader(body))
		stamp := strconv.FormatInt(time.Now().Unix(), 10)
		secret := "relay-fixture-secret"
		if prefix == "/meet" {
			secret = "meet-fixture-secret"
		}
		sig := hmac.New(sha256.New, []byte(secret))
		sig.Write([]byte(strings.Join([]string{member, "user", prefix, stamp}, "\n")))
		r.Header.Set("Remote-User", member)
		r.Header.Set("Remote-Groups", "user")
		r.Header.Set("X-Forwarded-Prefix", prefix)
		r.Header.Set("X-Outpost-Identity-Ts", stamp)
		r.Header.Set("X-Outpost-Identity-Sig", hex.EncodeToString(sig.Sum(nil)))
		w := httptest.NewRecorder()
		backend.ServeHTTP(w, r)
		return w
	}
	endpoint := "/api/klatch/rooms/" + st.ID
	start := request(t.Context(), "GET", endpoint, "", reader, "/klatch")
	var initial roomRelayPage
	if start.Code != 200 || json.Unmarshal(start.Body.Bytes(), &initial) != nil {
		t.Fatalf("starting cursor: %d %s", start.Code, start.Body)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	received := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		received <- request(ctx, "GET", endpoint+"?wait=1&after="+strconv.Itoa(initial.Next), "", reader, "/klatch")
	}()
	origin := RoomRelayOrigin{Source: RoomRelayBell, RequestID: "bell-retry"}
	first, err := PostRoomRelay(st.ID, author, "ok 👍", origin)
	if err != nil {
		t.Fatal(err)
	}
	retry, err := PostRoomRelay(st.ID, author, "ok 👍", origin)
	if err != nil || !first.TS.Equal(retry.TS) {
		t.Fatalf("retry receipt changed: %+v, %v", retry, err)
	}
	if _, err := PostRoomRelay(st.ID, author, "changed", origin); !errors.Is(err, errRoomRelayConflict) {
		t.Fatalf("mismatched retry: %v", err)
	}
	delivery := <-received
	var live roomRelayPage
	if delivery.Code != 200 || json.Unmarshal(delivery.Body.Bytes(), &live) != nil || len(live.Events) != 1 ||
		live.Events[0].Event.Text != "ok 👍" || live.Events[0].Event.Speaker != author ||
		live.Events[0].Event.Relay == nil || *live.Events[0].Event.Relay != origin {
		t.Fatalf("realtime bell delivery: %d %s", delivery.Code, delivery.Body)
	}

	if _, err := GatewayRoom(author, "fixture vendor", "fixture", "room_post", st.ID, "vendor post", 0); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		member, prefix, body string
		code                 int
	}{
		{outsider, "/klatch", `{"text":"outsider post","request_id":"outsider"}`, 403},
		{author, "/meet", `{"text":"wrong app","request_id":"wrong-app"}`, 403},
		{reader, "/klatch", `{"text":"klatch post","request_id":"message"}`, 200},
		{reader, "/klatch", `{"text":"klatch post","request_id":"message"}`, 200},
	} {
		w := request(t.Context(), "POST", endpoint, tc.body, tc.member, tc.prefix)
		if w.Code != tc.code {
			t.Fatalf("Klatch post: got %d, expected %d: %s", w.Code, tc.code, w.Body)
		}
	}
	w := request(t.Context(), "POST", "/api/rooms/"+st.ID+"/post", `{"author":"forged","text":"web post"}`, author, "/meet")
	if w.Code != 200 {
		t.Fatalf("web post: %d %s", w.Code, w.Body)
	}
	want := []RoomRelaySource{RoomRelayBell, RoomRelayVendor, RoomRelayKlatch, RoomRelayWeb}
	w = request(t.Context(), "GET", endpoint+"?after="+strconv.Itoa(initial.Next), "", reader, "/klatch")
	var page roomRelayPage
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Events) != len(want) {
		t.Fatalf("ordered relay feed: %d %s", w.Code, w.Body)
	}
	events, err := readRoomTranscript(st.ID)
	if err != nil || len(events) != initial.Next+len(want) {
		t.Fatalf("expected one transcript append per post, got %d, %v", len(events), err)
	}
	for i, source := range want {
		event := page.Events[i].Event
		if event.Relay == nil || event.Relay.Source != source || event.Speaker != events[initial.Next+i].Speaker ||
			event.Text != events[initial.Next+i].Text || event.Speaker == "forged" {
			t.Fatalf("event %d: %+v", i, event)
		}
	}
	if w := request(t.Context(), http.MethodGet, endpoint, "", outsider, "/klatch"); w.Code != 403 {
		t.Fatalf("outsider read: %d %s", w.Code, w.Body)
	}
}
