package social_test

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
	"github.com/qiangli/yoke/pkg/social"
	"github.com/qiangli/yoke/pkg/social/card"
)

func TestDirectoryItems(t *testing.T) {
	hub := cloudboxfake.New(t)
	ctx := t.Context()
	const owner = "studio@example.invalid"
	c := social.Client{BaseURL: hub.URL(), Token: hub.AddOwner(owner)}
	other := hub.AddOwner("other@example.invalid")
	p := card.Profile{ID: "studio", Cards: map[string]card.Card{"public": {DisplayName: "Studio"}}}
	hub.SeedProfile(owner, p)
	_, key, _ := ed25519.GenerateKey(nil)
	_, wrong, _ := ed25519.GenerateKey(nil)
	expires := time.Now().UTC().Add(time.Hour)
	l := card.ItemListing{Origin: hub.URL(), Person: p.ID, Name: "Studio", Item: card.Item{ID: "lamp", Title: "Desk lamp", PriceCents: 900, Currency: "USD", Condition: "used", Area: "North", Expires: expires, OrderURL: "https://shop.example/catalog.json"}}
	s := l.Sign(key)
	if err := c.PublishItem(ctx, s); err != nil {
		t.Fatal(err)
	}
	if err := c.PublishListing(ctx, card.NewListing(hub.URL(), p, "shop", "Shop").Sign(wrong)); err == nil {
		t.Fatal("app replaced item key")
	}
	check := func(area string, max int64, want int) {
		t.Helper()
		rows, err := social.SearchItems(ctx, hub.URL(), card.ItemFilter{Need: "lamp", Area: area, MaxCents: max})
		if err != nil || len(rows) != want {
			t.Fatalf("got %v, %v, want %d", rows, err, want)
		}
	}
	check("north", 900, 1)
	check("south", 900, 0)
	check("", 899, 0)
	expired := l
	expired.Item.Expires = time.Now().Add(-time.Hour)
	large := l
	large.Item.Title = strings.Repeat("x", card.MaxItemBytes) + " lamp"
	unsigned := s
	unsigned.Signature = nil
	stale := l
	stale.Item.PriceCents++
	for _, method := range []string{"PUT", "DELETE"} {
		for name, bad := range map[string]card.SignedItem{"unsigned": unsigned, "expired": expired.Sign(key), "large": large.Sign(key), "foreign": s, "anonymous": s, "key": l.Sign(wrong)} {
			raw, _ := json.Marshal(bad)
			req, _ := http.NewRequest(method, hub.URL()+card.ItemPath, bytes.NewReader(raw))
			token := c.Token
			if name == "foreign" {
				token = other
			}
			if name != "anonymous" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode < 400 || resp.StatusCode >= 500 {
				t.Errorf("%s %s: %d", method, name, resp.StatusCode)
			}
		}
	}
	if c.WithdrawItem(ctx, stale.Sign(key)) == nil {
		t.Fatal("removed newer item")
	}
	check("", 0, 1)
	if err := c.WithdrawItem(ctx, s); err != nil {
		t.Fatal(err)
	}
	check("", 0, 0)
	if err := c.PublishItem(ctx, s); err != nil {
		t.Fatal(err)
	}
	hub.SetNow(func() time.Time { return expires })
	check("", 0, 0)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.URL.Query().Get("area") != "North" || r.URL.Query().Get("max_cents") != "900" {
			t.Error("wrong search request")
		}
		base := "http://" + r.Host
		valid, old, big := l, expired, large
		valid.Origin = base
		old.Origin = base
		big.Origin = base
		tampered := valid.Sign(key)
		tampered.Person = "other"
		json.NewEncoder(w).Encode([]any{42, unsigned, old.Sign(key), big.Sign(key), tampered, s, valid.Sign(key)})
	}))
	defer server.Close()
	rows, err := social.SearchItems(ctx, server.URL, card.ItemFilter{Need: "lamp", Area: "North", MaxCents: 900})
	if err != nil || len(rows) != 1 || rows[0].Origin != server.URL {
		t.Fatalf("mixed batch: %v %v", rows, err)
	}
}
