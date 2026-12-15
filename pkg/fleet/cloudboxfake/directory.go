package cloudboxfake

import (
	"bytes"
	"encoding/json"
	"net/http"
	"reflect"

	"github.com/qiangli/yoke/pkg/social/card"
)

// The authenticated writer binds the first signing key to the profile.
// Key rotation is a separate operation, never an implicit overwrite.
func (f *Fake) publishListing(w http.ResponseWriter, r *http.Request) *apiError {
	tok, e := f.auth(r, ScopeProfilesWrite)
	if e != nil {
		return e
	}
	var s card.SignedListing
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, maxProfileBody)).Decode(&s) != nil || s.Verify(f.URL()) != nil {
		return errf(400, "bad_listing", "invalid signed listing")
	}
	p := f.profileFor(tok.email)
	if !reflect.DeepEqual(s.Listing, card.NewListing(f.URL(), *p, s.App, s.Label)) {
		return errf(403, "wrong_profile", "listing must match your public card")
	}
	for _, old := range f.directory {
		if old.Person == s.Person && !bytes.Equal(old.PublicKey, s.PublicKey) {
			return errf(403, "wrong_key", "unexpected signing key")
		}
	}
	if f.directory == nil {
		f.directory = make(map[string]card.SignedListing)
	}
	f.directory[s.Source] = s
	writeJSON(w, 200, s)
	return nil
}
