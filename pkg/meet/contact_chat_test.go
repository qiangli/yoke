package meet

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/social"
)

func TestContactChatMasterWithoutPeerBoard(t *testing.T) {
	var checkedPeerBoard atomic.Bool
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/peers" {
			t.Errorf("unexpected master request: %s %s", r.Method, r.URL.Path)
		}
		checkedPeerBoard.Store(true)
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"code":"not_found","error":"no route"}`)
	}))
	t.Cleanup(hub.Close)

	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	path := filepath.Join(config, "outpost", "agent.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	record := fmt.Sprintf(`{"cloudbox":{"host":"contractor-box","portal_url":%q,"token":"contractor-token"}}`, hub.URL)
	if err := os.WriteFile(path, []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}

	m := chatMembership{
		self: social.Profile{ID: contractorProfile},
		book: book.Book{
			Members:      map[string]string{clientProfile: "client@example.invalid"},
			CircleOwners: map[string]bool{clientProfile: true},
			Cards: map[string]social.View{clientProfile: {
				ID: clientProfile, Card: social.Card{Links: []string{partnerStore + "#bashy-circle-storage=partner"}},
			}},
		},
	}
	for _, tc := range []struct {
		name, from, seat, wantSeat string
	}{
		{"peer post", clientProfile, "agent@client-box", "agent@client-box"},
		{"self claim on peer seat", contractorProfile, "agent@client-box", ""},
		{"peer claim on local seat", clientProfile, "agent@contractor-box", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev := contactEvent("master-chat")
			ev.storage = partnerStore
			ev.From, ev.FromSeat = tc.from, tc.seat
			if ok, err := m.authorizeContactChat(&ev, "contractor-box"); !ok || err != nil {
				t.Fatalf("authorizeContactChat = %v, %v; want true, nil", ok, err)
			}
			if ev.FromSeat != tc.wantSeat {
				t.Errorf("originating seat = %q, want %q", ev.FromSeat, tc.wantSeat)
			}
		})
	}
	if !checkedPeerBoard.Load() {
		t.Error("the paired master did not receive a peer board request")
	}
}
