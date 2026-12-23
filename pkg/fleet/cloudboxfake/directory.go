package cloudboxfake

import (
	"bytes"
	"encoding/json"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"unicode"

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
	if key := f.itemKeys[s.Person]; key != nil && !bytes.Equal(key, s.PublicKey) {
		return errf(403, "wrong_key", "unexpected signing key")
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

// ReplaceDirectoryListingForTest overwrites a stored directory listing directly
// so tests can simulate hub key substitution or publisher key replacement.
func (f *Fake) ReplaceDirectoryListingForTest(s card.SignedListing) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.directory == nil {
		f.directory = make(map[string]card.SignedListing)
	}
	f.directory[s.Source] = s
}

func directoryWords(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// Match the whole need across public fields, or look up an exact member ID when
// ?person= is supplied, with no ranking or browse mode.
func (f *Fake) searchDirectory(w http.ResponseWriter, r *http.Request) *apiError {
	if person := strings.TrimSpace(r.URL.Query().Get("person")); person != "" && r.URL.Query().Get("need") == "" {
		if !card.ValidPersonID(person) {
			return errf(400, "invalid_person", "invalid member profile ID")
		}
		matches := []card.SignedListing{}
		for _, s := range f.directory {
			if s.Person == person {
				matches = append(matches, s)
			}
		}
		sort.Slice(matches, func(i, j int) bool { return matches[i].Source < matches[j].Source })
		writeJSON(w, 200, matches)
		return nil
	}
	words := directoryWords(r.URL.Query().Get("need"))
	if len(words) == 0 {
		return errf(400, "missing_need", "describe what you need")
	}
	matches := []card.SignedListing{}
	for _, s := range f.directory {
		fields := append([]string{s.Person, s.Name, s.Bio, s.App, s.Label}, s.Tags...)
		for _, offer := range s.Offers {
			for _, skill := range offer.Skills {
				fields = append(fields, skill.Sentence)
			}
		}
		index := map[string]bool{}
		for _, word := range directoryWords(strings.Join(fields, " ")) {
			index[word] = true
		}
		match := true
		for _, word := range words {
			if !index[word] {
				match = false
				break
			}
		}
		if match {
			matches = append(matches, s)
		}
	}
	sort.Slice(matches, func(i, j int) bool { return matches[i].Source < matches[j].Source })
	writeJSON(w, 200, matches)
	return nil
}
