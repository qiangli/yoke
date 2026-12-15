package social_test

import (
	"crypto/ed25519"
	"encoding/json"
	"net/http"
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
