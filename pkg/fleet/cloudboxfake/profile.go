package cloudboxfake

import (
	"net/http"
	"strings"

	"github.com/qiangli/yoke/pkg/social"
)

type socialProfile = social.Profile

// Profile scopes (story 777-2 hosted delta: privacy level + contact fields).
const (
	ScopeProfilesRead  = "profiles:read"
	ScopeProfilesWrite = "profiles:write"
)

func (f *Fake) profileFor(email string) *social.Profile {
	email = strings.ToLower(email)
	if p, ok := f.profiles[email]; ok {
		return p
	}
	p := &social.Profile{ID: f.nextID("prof"), Email: email, Visibility: social.VisibilityPrivate, Cards: map[string]social.Card{}}
	f.profiles[email] = p
	return p
}

// SeedProfile replaces an owner's profile in the fake (test seeding).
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

func (f *Fake) getSelfProfile(w http.ResponseWriter, r *http.Request) *apiError {
	tok, e := f.auth(r, ScopeProfilesRead)
	if e != nil {
		return e
	}
	writeJSON(w, 200, map[string]any{"profile": f.profileFor(tok.email)})
	return nil
}

func (f *Fake) putSelfProfile(w http.ResponseWriter, r *http.Request) *apiError {
	tok, e := f.auth(r, ScopeProfilesWrite)
	if e != nil {
		return e
	}
	var u social.ProfileUpdate
	if e := decode(r, &u); e != nil {
		return e
	}
	p := f.profileFor(tok.email)
	merged := *p
	if merged.Cards == nil {
		merged.Cards = map[string]social.Card{}
	} else {
		cards := make(map[string]social.Card, len(merged.Cards))
		for k, v := range merged.Cards {
			cards[k] = v
		}
		merged.Cards = cards
	}
	if u.Visibility != nil {
		merged.Visibility = *u.Visibility
	}
	for k, v := range u.Cards {
		merged.Cards[k] = v
	}
	if err := social.ValidateProfile(merged); err != nil {
		return errf(400, "invalid_profile", "%v", err)
	}
	*p = merged
	writeJSON(w, 200, map[string]any{"profile": p})
	return nil
}

func (f *Fake) getProfile(w http.ResponseWriter, r *http.Request, id string) *apiError {
	// Optional auth: an anonymous viewer is treated as a public viewer.
	viewer := ""
	if r.Header.Get("Authorization") != "" {
		tok, e := f.auth(r)
		if e != nil {
			return e
		}
		viewer = tok.email
	}
	var target *social.Profile
	for _, p := range f.profiles {
		if p.ID == id || strings.EqualFold(p.Email, id) {
			target = p
			break
		}
	}
	// 404 parity: hidden and nonexistent are indistinguishable.
	if target == nil {
		return errf(404, "not_found", "profile not found")
	}
	isOwner := viewer != "" && strings.EqualFold(viewer, target.Email)
	circle := ""
	if !isOwner && viewer != "" {
		if row := f.memberRow(target.Email, viewer); row != nil && row.Status == "active" {
			circle = row.Circle
		}
	}
	aud, card, ok := social.SelectCard(*target, viewer, circle, isOwner)
	if !ok {
		return errf(404, "not_found", "profile not found")
	}
	writeJSON(w, 200, map[string]any{"profile": social.View{ID: target.ID, Email: target.Email, Visibility: target.Visibility, Audience: aud, Card: card}})
	return nil
}
