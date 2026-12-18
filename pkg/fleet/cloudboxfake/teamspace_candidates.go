package cloudboxfake

// Teamspace candidates (Sprint 926 S7; public wire contract in the dhnt/bashy
// umbrella docs/teamspace-candidates-wire-contract.md). The owner opens a team
// for applications; any signed-in account may then apply or ask for a meeting
// on the owner's team page; the owner lists the candidates and picks whom to
// follow up.

import (
	"github.com/qiangli/yoke/pkg/social/card"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// Candidate is one applicant on an open team.
type Candidate struct {
	ProfileID string    `json:"profile_id"`
	Name      string    `json:"name"`
	Email     string    `json:"email"`
	PageURL   string    `json:"page_url"`
	Message   string    `json:"message"`
	Meet      string    `json:"meet,omitempty"`
	At        time.Time `json:"at"`
}

const maxCandidateMessage = 2000

// setGroupHiring: PUT /api/v1/groups/:name/hiring {"open": bool} (owner).
func (f *Fake) setGroupHiring(w http.ResponseWriter, r *http.Request, name string) *apiError {
	tok, e := f.auth(r, ScopeMembersWrite)
	if e != nil {
		return e
	}
	if validSlug(name, "invalid_group") != nil {
		return errf(400, "invalid_group", "invalid group name %q", name)
	}
	var b struct {
		Open *bool `json:"open"`
	}
	if e := decode(r, &b); e != nil {
		return e
	}
	if b.Open == nil {
		return errf(400, "bad_request", "open is required: {\"open\": true} or {\"open\": false}")
	}
	key := tok.email + "/" + name
	g := f.groups[key]
	if g == nil {
		g = &Group{Name: name, Members: []string{}, owner: tok.email}
		f.groups[key] = g
	}
	g.Hiring = *b.Open
	writeJSON(w, 200, map[string]any{"group": name, "hiring": g.Hiring})
	return nil
}

// applyToTeam: POST /api/v1/teamspace/:profile/:group/candidates
// {"message": "...", "meet": "https://..."} by any signed-in account.
func (f *Fake) applyToTeam(w http.ResponseWriter, r *http.Request, profileID, name string) *apiError {
	tok, e := f.auth(r, ScopeMembersRead)
	if e != nil {
		return e
	}
	var b struct {
		Message string `json:"message"`
		Meet    string `json:"meet"`
	}
	if e := decode(r, &b); e != nil {
		return e
	}
	msg := strings.TrimSpace(b.Message)
	if msg == "" || len(msg) > maxCandidateMessage {
		return errf(400, "bad_request", "message must be 1 to %d characters", maxCandidateMessage)
	}
	meet := strings.TrimSpace(b.Meet)
	if meet != "" {
		if u, err := url.Parse(meet); err != nil || u.Scheme != "https" || u.Host == "" {
			return errf(400, "bad_request", "meet must be an https meeting link (Google Meet, Zoom) or empty")
		}
	}
	owner := ""
	for email, p := range f.profiles {
		if p != nil && p.ID == profileID {
			owner = email
		}
	}
	g := f.groups[owner+"/"+name]
	if owner == "" || g == nil || !g.Hiring {
		return errf(404, "not_found", "team %s/%s is not open for applications", profileID, name)
	}
	if strings.EqualFold(owner, tok.email) {
		return errf(400, "bad_request", "the owner does not apply to their own team")
	}
	c := Candidate{Email: tok.email, Message: msg, Meet: meet, At: time.Now().UTC()}
	if p := f.profileFor(tok.email); p != nil {
		c.ProfileID = p.ID
		c.Name = p.Cards[card.PublicAudience].DisplayName
		c.PageURL = f.URL() + "/" + url.PathEscape(p.ID)
	}
	replaced := false
	for i := range g.Candidates {
		if strings.EqualFold(g.Candidates[i].Email, c.Email) {
			g.Candidates[i], replaced = c, true
		}
	}
	if !replaced {
		g.Candidates = append(g.Candidates, c)
	}
	writeJSON(w, 201, map[string]any{"team": profileID + "/" + name, "candidate": c})
	return nil
}

// listCandidates: GET /api/v1/groups/:name/candidates (owner).
func (f *Fake) listCandidates(w http.ResponseWriter, r *http.Request, name string) *apiError {
	tok, e := f.auth(r, ScopeMembersRead)
	if e != nil {
		return e
	}
	g := f.groups[tok.email+"/"+name]
	out := []Candidate{}
	hiring := false
	if g != nil {
		out = append(out, g.Candidates...)
		hiring = g.Hiring
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	writeJSON(w, 200, map[string]any{"group": name, "hiring": hiring, "candidates": out})
	return nil
}
