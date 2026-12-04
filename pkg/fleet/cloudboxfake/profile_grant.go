package cloudboxfake

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
)

type grantRequest struct {
	Grant    string `json:"grant"`
	Scope    string `json:"scope"`
	ID       string `json:"approval_id"`
	Digest   string `json:"digest"`
	Decision string `json:"decision"`
}

type approvalView struct {
	ID        string    `json:"approval_id"`
	Digest    string    `json:"digest"`
	State     string    `json:"state"`
	Risk      string    `json:"risk"`
	ExpiresAt time.Time `json:"expires_at"`
}

// The gateway's approval record contains only decision metadata. The bearer
// lives in the regular token store after redemption.
type profileApproval struct {
	approvalView
	owner   string
	pairing *token
	minted  *token
}

func (f *Fake) profileGrant(w http.ResponseWriter, caller *token, req grantRequest) *apiError {
	w.Header().Set("Cache-Control", "no-store")
	switch req.Grant {
	case "request":
		if !hasScope(caller, ScopeHost) {
			return errf(403, "pairing_required", "an active pairing must request the grant")
		}
		if req.Scope != ScopeProfilesWrite || req.ID != "" || req.Digest != "" || req.Decision != "" {
			return errf(400, "bad_request", "request requires only profile:write")
		}
		for _, a := range f.profileApprovals {
			if a.pairing != caller {
				continue
			}
			if a.State == "denied" || (a.minted == nil && f.now().Before(a.ExpiresAt)) ||
				(a.minted != nil && !a.minted.revoked && f.now().Before(a.minted.expires)) {
				writeJSON(w, 200, a.approvalView)
				return nil
			}
		}
		id := f.nextID("appr")
		id = strings.Replace(id, "_", "-", 1)
		expires := f.now().Add(time.Hour)
		sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%s\x00%s\x00%s\x00%s",
			f.URL(), id, caller.email, caller.host, ScopeProfilesWrite, expires.UTC().Format(time.RFC3339)))
		a := &profileApproval{
			approvalView: approvalView{ID: id, Digest: fmt.Sprintf("sha256:%x", sum), State: "pending", Risk: "access", ExpiresAt: expires},
			owner:        caller.email, pairing: caller,
		}
		f.profileApprovals[id] = a
		writeJSON(w, 202, a.approvalView)
	case "redeem":
		if req.Scope != "" || req.Decision != "" {
			return errf(400, "bad_request", "redeem requires only approval_id and digest")
		}
		return f.redeemProfileGrant(w, caller, req)
	case "decide":
		if req.Scope != "" {
			return errf(400, "bad_request", "decision requires only approval_id, digest and decision")
		}
		if caller.host != "" || caller.satellite != "" || !hasScope(caller, ScopeProfilesWrite) {
			return errf(403, "owner_required", "an independently authenticated owner must decide")
		}
		return f.decideProfileGrant(w, caller.email, req)
	default:
		return errf(400, "bad_request", "unknown grant operation")
	}
	return nil
}

func (f *Fake) decideProfileGrant(w http.ResponseWriter, owner string, req grantRequest) *apiError {
	w.Header().Set("Cache-Control", "no-store")
	result, e := f.settleProfileGrant(owner, req)
	if e != nil {
		return e
	}
	writeJSON(w, 200, result)
	return nil
}

func (f *Fake) settleProfileGrant(owner string, req grantRequest) (approvalView, *apiError) {
	a := f.profileApprovals[req.ID]
	if a == nil || owner != a.owner {
		return approvalView{}, errf(404, "not_found", "approval not found")
	}
	if req.Digest != a.Digest {
		return approvalView{}, errf(409, "digest_mismatch", "approval digest does not match")
	}
	if !f.activeProfilePairing(a.pairing) || !f.now().Before(a.ExpiresAt) {
		return approvalView{}, errf(410, "approval_expired", "approval is no longer active")
	}
	switch req.Decision {
	case "approve", "deny":
	default:
		return approvalView{}, errf(400, "bad_request", "decision must be approve or deny")
	}
	state := map[string]string{"approve": "approved", "deny": "denied"}[req.Decision]
	if a.State != "pending" && a.State != state {
		return approvalView{}, errf(409, "approval_settled", "approval already decided")
	}
	a.State = state
	return a.approvalView, nil
}

func (f *Fake) activeProfilePairing(pairing *token) bool {
	for _, t := range f.tokens {
		if t == pairing {
			return true
		}
	}
	return false
}

func (f *Fake) redeemProfileGrant(w http.ResponseWriter, caller *token, req grantRequest) *apiError {
	a := f.profileApprovals[req.ID]
	if a == nil || a.pairing != caller {
		return errf(404, "not_found", "approval not found")
	}
	if req.Digest != a.Digest {
		return errf(409, "digest_mismatch", "approval digest does not match")
	}
	if a.State == "denied" {
		return errf(403, "approval_denied", "owner denied approval")
	}
	if !f.now().Before(a.ExpiresAt) {
		return errf(410, "approval_expired", "approval expired")
	}
	switch a.State {
	case "pending":
		return errf(409, "approval_pending", "owner approval pending")
	case "redeemed":
		return errf(409, "approval_redeemed", "approval already redeemed")
	}
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return errf(500, "mint_failed", "could not generate token")
	}
	value := base64.RawURLEncoding.EncodeToString(random[:])
	t := &token{email: a.owner, host: caller.host, grantID: f.nextID("tid"),
		scopes: []string{ScopeProfilesWrite}, expires: f.now().Add(time.Hour)}
	f.tokens[value] = t
	a.minted = t
	a.State = "redeemed"
	writeJSON(w, 201, map[string]any{
		"id": t.grantID, "token": value, "scopes": t.scopes, "expires_at": t.expires,
	})
	return nil
}

func (f *Fake) revokeProfileGrant(w http.ResponseWriter, r *http.Request, id string) *apiError {
	caller, e := f.auth(r, ScopeProfilesWrite)
	if e != nil {
		return e
	}
	if caller.host != "" || caller.satellite != "" {
		return errf(403, "owner_required", "an independently authenticated owner must revoke")
	}
	for _, t := range f.tokens {
		if t.grantID == id && t.email == caller.email {
			t.revoked = true
			w.WriteHeader(204)
			return nil
		}
	}
	return errf(404, "not_found", "token not found")
}

func (f *Fake) listTokens(w http.ResponseWriter, r *http.Request) *apiError {
	caller, e := f.auth(r, ScopeProfilesWrite)
	if e != nil {
		return e
	}
	if caller.host != "" || caller.satellite != "" {
		return errf(403, "owner_required", "an independently authenticated owner must list grants")
	}
	type tokenView struct {
		ID        string    `json:"id"`
		Name      string    `json:"name"`
		Scopes    []string  `json:"scopes"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	rows := []tokenView{}
	for _, a := range f.profileApprovals {
		t := a.minted
		if t != nil && t.email == caller.email && !t.revoked && f.now().Before(t.expires) {
			rows = append(rows, tokenView{t.grantID, "profile-write-" + a.ID, t.scopes, t.expires})
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	writeJSON(w, http.StatusOK, rows)
	return nil
}

type gatewaySession struct {
	owner     string
	delegated bool
}

// AddOwnerSession signs an owner into the fixture gateway independently of
// the machine pairing and the owner-only token minter.
func (f *Fake) AddOwnerSession(email string) string {
	return f.addGatewaySession(email, false)
}

// AddAccessDelegateSession signs in a delegate with access-risk delegation
// for the given account. Profile grants always bypass that delegation.
func (f *Fake) AddAccessDelegateSession(email string) string {
	return f.addGatewaySession(email, true)
}

func (f *Fake) addGatewaySession(email string, delegated bool) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	session := f.nextID("session")
	f.ownerSessions[session] = gatewaySession{owner: strings.ToLower(email), delegated: delegated}
	return session
}

func (f *Fake) gatewayApprove(w http.ResponseWriter, r *http.Request) *apiError {
	bearer, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	session, ok := f.ownerSessions[bearer]
	if !ok {
		return errf(401, "owner_required", "an independent owner session must decide")
	}
	if session.delegated {
		return errf(403, "owner_required", "profile grants bypass access delegation")
	}
	var req struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int    `json:"id"`
		Method  string `json:"method"`
		Params  struct {
			Name      string       `json:"name"`
			Arguments grantRequest `json:"arguments"`
		} `json:"params"`
	}
	if e := decode(r, &req); e != nil {
		return e
	}
	if req.JSONRPC != "2.0" || req.Method != "tools/call" || req.Params.Name != "approve" ||
		req.Params.Arguments.Grant != "" || req.Params.Arguments.Scope != "" {
		return errf(400, "bad_request", "expected the gateway approve tool")
	}
	result, e := f.settleProfileGrant(session.owner, req.Params.Arguments)
	if e != nil {
		return e
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]any{
		"jsonrpc": "2.0", "id": req.ID,
		"result": map[string]any{"structuredContent": result},
	})
	return nil
}
