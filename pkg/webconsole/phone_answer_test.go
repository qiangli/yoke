package webconsole

import (
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/team"
)

// The owner's paired phone answers requests over its own listener, and only a
// phone whose pairing is live, is the owner's and opens the board.
func TestPhoneAnswersRequests(t *testing.T) {
	isolateNeedsStore(t)
	f := phoneTest(t)
	pair := func(scope ...string) (device, string) {
		_, secret, err := f.s.pairing.issueTicket(scope, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		d, err := f.s.pairing.redeem(secret, "phone", "test")
		if err != nil {
			t.Fatal(err)
		}
		return d, deviceSubject(currentOSUser(), d.ID)
	}
	mine, owner := pair("today", "sprint")
	_, chatOnly := pair("today")
	guest, other := pair("today", "sprint")
	if err := f.s.pairing.mutate(func(st *pairState) error {
		for i := range st.Devices {
			if st.Devices[i].ID == guest.ID {
				st.Devices[i].Principal = "guest"
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.allow(200)
	r := raiseNeed(t, ask.NeedSpec{Kind: ask.NeedApproval, Title: "Push it?"})
	post := func(who, origin string, want int) {
		t.Helper()
		f.request("POST", f.lan+"/api/sprint/needs/"+r.ID, `{"verdict":"allow"}`, origin, phoneHost(f), f.cookie(who), want)
	}
	// The phone names what its chat has drawn, so the computer stays silent.
	f.request("GET", f.lan+"/api/sprint/needs?shown=drawn", "", "", phoneHost(f), f.cookie(owner), 200)
	if _, ok := f.s.notices.told["drawn"]; !ok {
		t.Fatal("a question drawn on the paired phone does not count as shown")
	}
	self := "http://" + phoneHost(f)
	post(chatOnly, self, 403)
	post(other, self, 403)
	post(deviceSubject(currentOSUser(), "gone"), self, 403)
	post(owner, "", 403)
	post(owner, "http://wrong.example", 403)
	if _, ok := ask.LoadDecision(r.ID); ok {
		t.Fatal("a refused phone decided the request")
	}
	// The right is for requests alone: other owner-only doors stay shut.
	f.request("POST", f.lan+"/api/today/chat/assistant", `{}`, self, phoneHost(f), f.cookie(owner), 403)
	post(owner, self, 200)
	if d, ok := ask.LoadDecision(r.ID); !ok || !d.Allowed() || d.By != currentOSUser() {
		t.Fatalf("the owner's phone: %v %+v", ok, d)
	}
	id, err := team.ConfirmAssistant(t.Context(), "fixture-assistant", "Let Fern take over as assistant?", func(id string) {
		r.ID = id
		post(chatOnly, self, 403)
		post(other, self, 403)
		post(owner, self, 200)
	})
	if err != nil || id != r.ID {
		t.Fatal(id, err)
	}
	id, err = team.ConfirmAssistant(t.Context(), "fixture-denied", "Let Moss take over as assistant?", func(id string) {
		f.request("POST", f.lan+"/api/sprint/needs/"+id, `{"verdict":"deny"}`, self, phoneHost(f), f.cookie(owner), 200)
	})
	if id != "" || err == nil || !strings.Contains(err.Error(), "owner said no") {
		t.Fatal(id, err)
	}
	// Removing a lost phone ends the right at once.
	r = raiseNeed(t, ask.NeedSpec{Kind: ask.NeedApproval, Title: "Push again?"})
	f.post("/api/phone", `{"remove":"`+mine.ID+`"}`, 200)
	post(owner, self, 403)
	if _, ok := ask.LoadDecision(r.ID); ok {
		t.Fatal("a removed phone decided the request")
	}
}
