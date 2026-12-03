package cloudboxfake

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/qiangli/yoke/pkg/social"
)

type socialProfile = social.Profile

const (
	ScopeProfilesRead  = "profile:read"
	ScopeProfilesWrite = "profile:write"
)

const maxProfileBody = 128 << 10

func (f *Fake) profileFor(email string) *social.Profile {
	email = strings.ToLower(email)
	if p, ok := f.profiles[email]; ok {
		return p
	}
	p := &social.Profile{ID: f.nextID("prof"), Email: email, Visibility: social.VisibilityPrivate, Cards: map[string]social.Card{}}
	f.profiles[email] = p
	return p
}

func (f *Fake) SeedProfile(email string, p social.Profile) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p.Email = strings.ToLower(email)
	if p.ID == "" {
		p.ID = f.nextID("prof")
	}
	if p.Cards == nil {
		p.Cards = map[string]social.Card{}
	}
	cp := p
	f.profiles[p.Email] = &cp
}

type selfWire struct {
	ID         string                 `json:"id"`
	Visibility string                 `json:"visibility"`
	Cards      map[string]social.Card `json:"cards"`
}

func wireOf(p *social.Profile) selfWire {
	cards := p.Cards
	if cards == nil {
		cards = map[string]social.Card{}
	}
	return selfWire{ID: p.ID, Visibility: p.Visibility, Cards: cards}
}

func profileETag(p *social.Profile) string {
	raw, _ := json.Marshal(wireOf(p))
	sum := sha256.Sum256(raw)
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

func notFound() *apiError { return errf(404, "not_found", "profile not found") }

func (f *Fake) getSelfProfile(w http.ResponseWriter, r *http.Request) *apiError {
	tok, e := f.auth(r, ScopeProfilesRead)
	if e != nil {
		return e
	}
	p := f.profileFor(tok.email)
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("ETag", profileETag(p))
	writeJSON(w, 200, wireOf(p))
	return nil
}

func (f *Fake) putSelfProfile(w http.ResponseWriter, r *http.Request) *apiError {
	tok, e := f.auth(r, ScopeProfilesWrite)
	if e != nil {
		return e
	}
	p := f.profileFor(tok.email)
	ifMatch := r.Header.Get("If-Match")
	if ifMatch == "" {
		return errf(428, "precondition_required", "If-Match header required")
	}
	if ifMatch != profileETag(p) {
		return errf(412, "precondition_failed", "ETag does not match current profile")
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxProfileBody+1))
	if err != nil {
		return errf(400, "bad_request", "read body: %v", err)
	}
	if len(raw) > maxProfileBody {
		return errf(413, "request_too_large", "body exceeds 128 KiB")
	}
	var u struct {
		Visibility string                 `json:"visibility"`
		Cards      map[string]social.Card `json:"cards"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&u); err != nil {
		return errf(400, "bad_request", "body: %v", err)
	}
	if dec.More() {
		return errf(400, "bad_request", "body: trailing data")
	}
	cards := u.Cards
	if cards == nil {
		cards = map[string]social.Card{}
	}
	merged := *p
	merged.Visibility = u.Visibility
	merged.Cards = cards
	if err := social.ValidateProfile(merged); err != nil {
		return errf(422, "invalid_profile", "%v", err)
	}
	*p = merged
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("ETag", profileETag(p))
	writeJSON(w, 200, wireOf(p))
	return nil
}

func (f *Fake) serveProfile(w http.ResponseWriter, r *http.Request, target *social.Profile) *apiError {
	viewer := ""
	if r.Header.Get("Authorization") != "" {
		tok, e := f.auth(r)
		if e != nil {
			return e
		}
		viewer = tok.email
	}
	if target == nil {
		return notFound()
	}
	isOwner := viewer != "" && strings.EqualFold(viewer, target.Email)
	isMember := false
	circle := ""
	if !isOwner && viewer != "" {
		if row := f.memberRow(target.Email, viewer); row != nil && row.Status == "active" {
			isMember = true
			circle = row.Circle
		}
	}
	_, card, ok := social.SelectCard(*target, viewer, circle, isOwner, isMember)
	if !ok {
		return notFound()
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, 200, social.View{ID: target.ID, Card: card})
	return nil
}

func (f *Fake) getProfile(w http.ResponseWriter, r *http.Request, id string) *apiError {
	var target *social.Profile
	for _, p := range f.profiles {
		if p.ID == id {
			target = p
			break
		}
	}
	return f.serveProfile(w, r, target)
}

func (f *Fake) getProfileByEmail(w http.ResponseWriter, r *http.Request) *apiError {
	email := r.URL.Query().Get("email")
	var target *social.Profile
	if email != "" {
		for _, p := range f.profiles {
			if strings.EqualFold(p.Email, email) {
				target = p
				break
			}
		}
	}
	return f.serveProfile(w, r, target)
}
