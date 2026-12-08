package cloudboxfake

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/qiangli/yoke/pkg/social/card"
)

type socialProfile = card.Profile

const (
	ScopeProfilesRead  = "profile:read"
	ScopeProfilesWrite = "profile:write"
)

const maxProfileBody = 128 << 10

func (f *Fake) profileFor(email string) *card.Profile {
	email = strings.ToLower(email)
	if p, ok := f.profiles[email]; ok {
		return p
	}
	p := &card.Profile{ID: f.nextID("prof"), Email: email, Visibility: card.VisibilityPrivate, Cards: map[string]card.Card{}}
	f.profiles[email] = p
	return p
}

func (f *Fake) SeedProfile(email string, p card.Profile) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p.Email = strings.ToLower(email)
	if p.ID == "" {
		p.ID = f.nextID("prof")
	}
	if p.Cards == nil {
		p.Cards = map[string]card.Card{}
	}
	cp := p
	f.profiles[p.Email] = &cp
}

type selfWire struct {
	ID         string                  `json:"id"`
	Visibility string                  `json:"visibility"`
	Cards      map[string]card.Card    `json:"cards"`
	Variants   map[string]card.Variant `json:"variants,omitempty"`
}

func wireOf(p *card.Profile) selfWire {
	cards := p.Cards
	if cards == nil {
		cards = map[string]card.Card{}
	}
	return selfWire{ID: p.ID, Visibility: p.Visibility, Cards: cards, Variants: p.Variants}
}

func profileETag(p *card.Profile) string {
	raw, _ := json.Marshal(wireOf(p))
	sum := sha256.Sum256(raw)
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

func notFound() *apiError { return errf(404, "not_found", "profile not found") }

func (f *Fake) getSelfProfile(w http.ResponseWriter, r *http.Request) *apiError {
	tok, e := f.auth(r, ScopeProfilesRead, ScopeHost)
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
		Visibility string                  `json:"visibility"`
		Cards      map[string]card.Card    `json:"cards"`
		Variants   map[string]card.Variant `json:"variants"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&u); err != nil {
		return errf(400, "bad_request", "body: %v", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return errf(400, "bad_request", "body: trailing data")
	}
	cards := u.Cards
	if cards == nil {
		cards = map[string]card.Card{}
	}
	merged := *p
	merged.Visibility = u.Visibility
	merged.Cards = cards
	if err := card.ValidateVariants(cards, u.Variants); err != nil {
		return errf(422, "invalid_profile", "%v", err)
	}
	merged.Variants = card.ReconcileVariants(*p, cards, u.Variants)
	if err := card.ValidateProfile(merged); err != nil {
		return errf(422, "invalid_profile", "%v", err)
	}
	*p = merged
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("ETag", profileETag(p))
	writeJSON(w, 200, wireOf(p))
	return nil
}

func (f *Fake) profileViewer(r *http.Request) (string, *apiError) {
	if r.Header.Get("Authorization") == "" {
		return "", nil
	}
	tok, err := f.auth(r)
	if err != nil {
		return "", err
	}
	return tok.email, nil
}

func (f *Fake) selectProfile(r *http.Request, target *card.Profile) (string, card.Card, *apiError) {
	viewer, err := f.profileViewer(r)
	if err != nil {
		return "", card.Card{}, err
	}
	if target == nil {
		return "", card.Card{}, notFound()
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
	key, selected, ok := card.SelectCard(*target, viewer, circle, isOwner, isMember)
	if !ok {
		return "", card.Card{}, notFound()
	}
	return key, selected, nil
}

func (f *Fake) serveProfile(w http.ResponseWriter, r *http.Request, target *card.Profile) *apiError {
	_, selected, e := f.selectProfile(r, target)
	if e != nil {
		return e
	}
	w.Header().Set("Cache-Control", "private, no-store")
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		return nil
	}
	writeJSON(w, 200, card.View{ID: target.ID, Card: selected})
	return nil
}

func (f *Fake) getProfile(w http.ResponseWriter, r *http.Request, id string) *apiError {
	var target *card.Profile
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
	var target *card.Profile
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
