package cloudboxfake

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

type chatPeer struct {
	ID    string   `json:"peer_id"`
	Addrs []string `json:"addrs"`
}

// RegisterChatPeer registers the mesh address of an already paired fixture host.
func (f *Fake) RegisterChatPeer(t testing.TB, host, id string, addrs ...string) ed25519.PublicKey {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.hosts[host] == nil {
		t.Fatal("chat fixture host must be paired first")
	}
	if f.chatKey == nil {
		_, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		f.chatKey = key
		f.chatPeers = make(map[string]chatPeer)
	}
	f.chatPeers[host] = chatPeer{ID: id, Addrs: addrs}
	return f.chatKey.Public().(ed25519.PublicKey)
}

func (f *Fake) chatTicket(w http.ResponseWriter, r *http.Request) *apiError {
	caller, e := f.auth(r, ScopeHost)
	if e != nil {
		return e
	}
	var body struct {
		To string `json:"to"`
	}
	if e := decode(r, &body); e != nil {
		return e
	}
	target := strings.ToLower(strings.TrimSpace(body.To))
	for _, p := range f.profiles {
		if p.ID == body.To {
			target = p.Email
			break
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	member := f.memberRow(target, caller.email)
	sender, ok := f.chatPeers[caller.host]
	if member == nil || member.Status != "active" || !ok {
		return notFound()
	}
	var peer chatPeer
	for name, addr := range f.chatPeers {
		if h := f.hosts[name]; h != nil && h.OwnerEmail == target {
			peer = addr
			break
		}
	}
	if peer.ID == "" {
		return notFound()
	}
	encode := base64.RawURLEncoding.EncodeToString
	now := f.now()
	claims, err := json.Marshal(map[string]any{
		"iss": f.URL(), "aud": "chat:" + target, "sub": caller.email,
		"peer_id": sender.ID, "iat": now.Unix(), "exp": now.Add(10 * time.Minute).Unix(), "jti": f.nextID("chat"),
	})
	if err != nil {
		return errf(500, "ticket_failed", "could not build ticket")
	}
	payload := encode([]byte(`{"alg":"EdDSA","typ":"JWT"}`)) + "." + encode(claims)
	ticket := payload + "." + encode(ed25519.Sign(f.chatKey, []byte(payload)))
	writeJSON(w, 200, map[string]any{"ticket": ticket, "peer": peer})
	return nil
}
