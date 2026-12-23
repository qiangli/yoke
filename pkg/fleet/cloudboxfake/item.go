package cloudboxfake

import (
	"bytes"
	"io"
	"net/http"
	"strconv"

	"github.com/qiangli/yoke/pkg/social/card"
)

func (f *Fake) directoryItems(w http.ResponseWriter, r *http.Request) *apiError {
	now := f.now()
	if r.Method == http.MethodGet {
		v := r.URL.Query()
		filter := card.ItemFilter{Need: v.Get("need"), Area: v.Get("area")}
		if v.Has("max_cents") {
			n, err := strconv.ParseInt(v.Get("max_cents"), 10, 64)
			if err != nil || n <= 0 {
				return errf(400, "invalid_price", "expected positive cents")
			}
			filter.MaxCents = n
		}
		if !filter.Valid() {
			return errf(400, "invalid_search", "describe what you need")
		}
		rows := []card.SignedItem{}
		for _, s := range f.items {
			if s.Verify(f.URL(), now) == nil && filter.Matches(s.Item) {
				rows = append(rows, s)
			}
		}
		writeJSON(w, 200, rows)
		return nil
	}
	if r.Method != http.MethodPut && r.Method != http.MethodDelete {
		return notFound()
	}
	tok, e := f.auth(r, ScopeProfilesWrite)
	if e != nil {
		return e
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, card.MaxItemBytes))
	if err != nil {
		return errf(400, "invalid_item", "oversized item")
	}
	s, err := card.DecodeItem(raw, f.URL(), now)
	if err != nil {
		return errf(400, "invalid_item", "invalid signed item")
	}
	p := f.profileFor(tok.email)
	if s.Person != p.ID || s.Name != p.Cards[card.PublicAudience].DisplayName {
		return errf(403, "wrong_profile", "expected your public card")
	}
	for _, old := range f.directory {
		if old.Person == s.Person && !bytes.Equal(old.PublicKey, s.PublicKey) {
			return errf(403, "wrong_key", "unexpected signing key")
		}
	}
	if key := f.itemKeys[s.Person]; key != nil && !bytes.Equal(key, s.PublicKey) {
		return errf(403, "wrong_key", "unexpected signing key")
	}
	id := [2]string{s.Person, s.Item.ID}
	if r.Method == http.MethodDelete {
		if !bytes.Equal(f.items[id].Signature, s.Signature) {
			return errf(409, "stale_item", "expected current item")
		}
		delete(f.items, id)
	} else {
		if f.items == nil {
			f.items = make(map[[2]string]card.SignedItem)
			f.itemKeys = make(map[string][]byte)
		}
		f.itemKeys[s.Person] = s.PublicKey
		f.items[id] = s
	}
	writeJSON(w, 200, s)
	return nil
}
