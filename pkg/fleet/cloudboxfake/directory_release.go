package cloudboxfake

import (
	"encoding/json"
	"net/http"
	"strings"
)

// Stand in for release storage. Only the listing owner can write.
// Readers verify the bytes independently using the directory key.
func (f *Fake) directoryRelease(w http.ResponseWriter, r *http.Request) *apiError {
	source := f.URL() + strings.TrimSuffix(r.URL.EscapedPath(), "/release")
	listing, ok := f.directory[source]
	if !ok {
		return notFound()
	}
	switch r.Method {
	case http.MethodPut:
		tok, e := f.auth(r, ScopeProfilesWrite)
		if e != nil {
			return e
		}
		if f.profileFor(tok.email).ID != listing.Person {
			return errf(403, "wrong_profile", "only the publisher can upload")
		}
		var raw json.RawMessage
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<20)).Decode(&raw) != nil {
			return errf(400, "bad_release", "invalid release")
		}
		if f.appReleases == nil {
			f.appReleases = make(map[string]json.RawMessage)
		}
		f.appReleases[source] = raw
		w.WriteHeader(http.StatusNoContent)
	case http.MethodGet:
		raw, ok := f.appReleases[source]
		if !ok {
			return notFound()
		}
		writeJSON(w, 200, raw)
	default:
		return notFound()
	}
	return nil
}
