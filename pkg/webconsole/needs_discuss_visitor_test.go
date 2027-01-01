package webconsole

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
)

func seedChainFixture(t *testing.T) *atomic.Int32 {
	t.Helper()
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	t.Setenv("BASHY_FLEET_DIR", "")
	for _, k := range []string{"BASHY_GATEWAY_CAP", "BASHY_GATEWAY_CALLER", "BASHY_PRINCIPAL"} {
		t.Setenv(k, "")
	}
	for _, name := range []string{"fixture-worker", "fixture-private-manager"} {
		if err := fleet.New().SaveAgent(fleet.Agent{Name: name, Nick: name, Tool: "claude", Model: "m1"}); err != nil {
			t.Fatal(err)
		}
	}
	var seatReads atomic.Int32
	prev := role.SprintSeats
	t.Cleanup(func() { role.SprintSeats = prev })
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		seatReads.Add(1)
		return []role.SprintSeat{{Number: 741, Open: true, Holder: "fixture-private-manager", Liveness: role.LivenessLive}}, nil
	}
	c := room.Card{ID: room.AgentClaimID("fixture-private-manager"), Member: "fixture-private-manager", Nick: "fixture-private-manager", PID: os.Getpid()}
	if err := room.Join(c); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.Leave(c.ID) })
	return &seatReads
}

func assertDMStateVisitorBaseline(t *testing.T, body []byte) {
	t.Helper()
	var got struct {
		State struct {
			Human        string `json:"human"`
			Stopped      bool   `json:"stopped"`
			Manager      string `json:"manager"`
			ManagerLabel string `json:"manager_label"`
		} `json:"state"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.State.Stopped || got.State.Manager != "" || got.State.ManagerLabel != "" {
		t.Fatalf("visitor state = %+v, shared visitor learned private reporting chain", got.State)
	}
	var raw struct {
		State map[string]any `json:"state"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(raw.State))
	for k := range raw.State {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if want := []string{"agent", "created", "human", "updated"}; !slices.Equal(keys, want) {
		t.Fatalf("visitor state keys = %v, want %v", keys, want)
	}
}

func assertDMStateOwnerChain(t *testing.T, body []byte) {
	t.Helper()
	var got struct {
		State struct {
			Human        string `json:"human"`
			Stopped      bool   `json:"stopped"`
			Manager      string `json:"manager"`
			ManagerLabel string `json:"manager_label"`
		} `json:"state"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if !got.State.Stopped || got.State.Manager != "fixture-private-manager" || got.State.ManagerLabel != "fixture-private-manager" {
		t.Fatalf("owner state = %+v, want stopped with fixture-private-manager", got.State)
	}
}

func TestReviewNeedBoxVisitorChain(t *testing.T) {
	seatReads := seedChainFixture(t)
	secret := []byte("synthetic-only-secret")
	s := &server{opts: Options{Ctx: context.Background()}, guard: &coopauth.Guard{Secret: secret}, panelAuth: map[string]string{}}
	mounted, close := s.panelHandler(Panel{Name: "meet"})
	if close != nil {
		defer close()
	}
	h := s.consoleGate(http.StripPrefix("/meet", mounted))

	call := func(user, rel string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/meet/api/dms/fixture-worker?sprint=741", nil)
		r.RemoteAddr = "127.0.0.1:5555"
		prefix := "/h/fixture"
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		r.Header.Set(coopauth.HdrForwardedPrefix, prefix)
		r.Header.Set(coopauth.HdrRemoteUser, user)
		r.Header.Set(coopauth.HdrRemoteEmail, user)
		r.Header.Set(coopauth.HdrIdentityTs, ts)
		mac := hmac.New(sha256.New, secret)
		mac.Write([]byte(user + "\n\n" + prefix + "\n" + ts))
		r.Header.Set(coopauth.HdrIdentitySig, hex.EncodeToString(mac.Sum(nil)))
		r.Header.Set(coopauth.HdrRelationship, rel)
		mac = hmac.New(sha256.New, secret)
		mac.Write([]byte("v2\n" + rel + "\n\n\n\n" + user + "\n" + prefix + "\n" + ts))
		r.Header.Set(coopauth.HdrRelationshipSig, hex.EncodeToString(mac.Sum(nil)))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("fixture admission (%s): %d %s", rel, w.Code, w.Body.String())
		}
		return w
	}

	w := call("shared-visitor@example.invalid", coopauth.RelMember)
	if seatReads.Load() != 0 {
		t.Fatalf("chain lookup ran %d times for visitor; want 0", seatReads.Load())
	}
	assertDMStateVisitorBaseline(t, w.Body.Bytes())

	ownerW := call("owner@example.invalid", coopauth.RelOwner)
	assertDMStateOwnerChain(t, ownerW.Body.Bytes())
}

func TestNeedBoxChainNoticePairedPhones(t *testing.T) {
	seatReads := seedChainFixture(t)
	h, s := newBoardTestServer(t)
	s.pairing = newPairStore(filepath.Join(t.TempDir(), "pair.json"))
	now := time.Now()
	if err := s.pairing.mutate(func(st *pairState) error {
		st.Grant = &grant{ID: "g1", Issued: now, Expires: now.Add(time.Hour)}
		st.Devices = []device{
			{ID: "owner-phone", Grant: "g1", Scope: []string{"meet"}, Principal: "", Issued: now, Expires: now.Add(time.Hour)},
			{ID: "guest-phone", Grant: "g1", Scope: []string{"meet"}, Principal: "guest", Issued: now, Expires: now.Add(time.Hour)},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	callDevice := func(id string) []byte {
		tok, err := s.sessions.Mint(deviceSubject(currentOSUser(), id))
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/meet/api/dms/fixture-worker?sprint=741", nil)
		r.RemoteAddr = "127.0.0.1:5555"
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("device %s status=%d body=%s", id, w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}

	guestBody := callDevice("guest-phone")
	if seatReads.Load() != 0 {
		t.Fatalf("chain lookup ran %d times for guest phone; want 0", seatReads.Load())
	}
	assertDMStateVisitorBaseline(t, guestBody)

	ownerBody := callDevice("owner-phone")
	assertDMStateOwnerChain(t, ownerBody)
}
