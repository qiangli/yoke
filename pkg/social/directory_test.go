package social_test

import (
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
	"github.com/qiangli/yoke/pkg/social"
	"github.com/qiangli/yoke/pkg/social/card"
)

func TestDirectoryPublish(t *testing.T) {
	box := cloudboxfake.New(t)
	const owner = "owner@example.invalid"
	c := social.Client{BaseURL: box.URL(), Token: box.AddOwner(owner)}
	p := card.Profile{ID: "owner", Cards: map[string]card.Card{"public": {DisplayName: "Studio", Bio: "Book a repair", Emails: []string{owner}}, "private": {Bio: "secret"}}}
	box.SeedProfile(owner, p)
	_, key, _ := ed25519.GenerateKey(nil)
	s := card.NewListing(box.URL(), p, "repairs", "Repairs").Sign(key)
	if err := c.PublishListing(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	r, err := http.Get(s.Source)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	var got card.SignedListing
	if err = json.NewDecoder(r.Body).Decode(&got); err != nil || got.Verify(box.URL()) != nil {
		t.Fatalf("invalid listing: %v", err)
	}
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), "secret") || strings.Contains(string(raw), owner) {
		t.Fatal("leaked private data")
	}
	c.Token = box.AddOwner("other@example.invalid")
	if err := c.PublishListing(t.Context(), s); err == nil {
		t.Fatal("accepted foreign owner")
	}
	s.Label = "Changed"
	if err := s.Verify(box.URL()); err == nil {
		t.Fatal("accepted tampering")
	}
}

func TestDirectorySearch(t *testing.T) {
	box := cloudboxfake.New(t)
	const owner = "studio@example.invalid"
	c := social.Client{BaseURL: box.URL(), Token: box.AddOwner(owner)}
	p := card.Profile{ID: "studio", Cards: map[string]card.Card{"public": {DisplayName: "Workshop", Agents: []card.AgentEntry{{Skills: []card.Skill{{Sentence: "Schedule bicycle repairs."}}}}}, "private": {Bio: "confidential"}}}
	box.SeedProfile(owner, p)
	_, key, _ := ed25519.GenerateKey(nil)
	s := card.NewListing(box.URL(), p, "calendar", "Bookings").Sign(key)
	if err := c.PublishListing(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	found, err := social.SearchDirectory(t.Context(), box.URL()+"/", "BICYCLE repairs?")
	if err != nil || len(found) != 1 || found[0].Source != s.Source || found[0].ProfileURL != s.ProfileURL {
		t.Fatalf("matches %v: %v", found, err)
	}
	for _, need := range []string{"confidential", "bicycle rentals"} {
		found, err = social.SearchDirectory(t.Context(), box.URL(), need)
		if err != nil || len(found) != 0 {
			t.Fatalf("unexpected matches %v: %v", found, err)
		}
	}
}

func TestDirectorySearchRefusesTampering(t *testing.T) {
	_, key, _ := ed25519.GenerateKey(nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("search disclosed credentials")
		}
		p := card.Profile{ID: "shop", Cards: map[string]card.Card{"public": {DisplayName: "Workshop"}}}
		s := card.NewListing("http://"+r.Host, p, "calendar", "Schedule").Sign(key)
		s.Label = "Substituted"
		json.NewEncoder(w).Encode([]card.SignedListing{s})
	}))
	defer server.Close()
	t.Setenv("BASHY_FLEET_TOKEN", "private")
	if _, err := social.SearchDirectory(t.Context(), server.URL, "calendar"); err == nil || !strings.Contains(err.Error(), "signature") {
		t.Fatalf("want bad signature, got %v", err)
	}
}
