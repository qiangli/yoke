// Package cloudboxfake is the executable form of
// docs/cloudbox-members-attach-wire.md: an httptest cloudbox master plus one
// httptest satellite per seeded satellite, serving the members, pair-once and
// satellite-attach endpoints exactly as that contract states. Wave 1-3 client
// stories (bashy member, outpost satellite attach, paired-host ls --satellite,
// llm peer --circle) code against it and need no live cloudbox.
//
// If this fake and the doc disagree, one of them is wrong — fix both in the
// same change. Nothing here models cloudbox internals; it keeps just enough
// in-memory state to make the wire behave.
//
// Independent of pkg/fleet, so fleet's own internal tests can
// import it without a cycle.
package cloudboxfake

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/feedback/feedbackwire"
	"github.com/qiangli/yoke/pkg/social/card"
	"github.com/qiangli/yoke/pkg/social/profilepage"
	"github.com/qiangli/yoke/pkg/usageledger"
)

// Scopes named by the contract (§1).
const (
	ScopeMembersRead        = "members:read"
	ScopeMembersWrite       = "members:write"
	ScopeSatellitesRead     = "satellites:read"
	ScopeSatellitesWrite    = "satellites:write"
	ScopeSatellitesDelegate = "satellites:delegate"
	ScopeHostsWrite         = "hosts:write"
	ScopeHost               = "host"
	ScopeAttach             = "attach"
	ScopeSatelliteHost      = "satellite-host"
	ScopeHostProxy          = "host:proxy"
	ScopeHostInviteMint     = "host:invite-mint"
)

// ownerScopes is what an unscoped (legacy) owner token carries.
var ownerScopes = []string{ScopeMembersRead, ScopeMembersWrite, ScopeSatellitesRead, ScopeSatellitesWrite, ScopeSatellitesDelegate, ScopeHostsWrite, ScopeHostProxy, ScopeHostInviteMint, "hosts:read", "ssh:read", ScopeProfilesRead, ScopeProfilesWrite, usageledger.ScopeRead, usageledger.ScopeWrite}

// TTLs from the contract.
const (
	InvitationTTL      = 7 * 24 * time.Hour
	PairCodeTTL        = 15 * time.Minute
	AttachTokenTTL     = 10 * time.Minute
	ExchangeDefaultTTL = 30 * time.Minute
	ExchangeMaxTTL     = time.Hour
	IdempotencyTTL     = 24 * time.Hour
	MembershipTTL      = 30 * time.Second // Cache-Control max-age on membership reads
)

// ErrorBody is the error envelope every non-2xx response carries.
type ErrorBody struct {
	Code          string `json:"code"`
	Error         string `json:"error"`
	Fix           string `json:"fix,omitempty"`
	RequiredScope string `json:"required_scope,omitempty"`
	SatelliteID   string `json:"satellite_id,omitempty"`
	RetryAfter    int    `json:"retry_after,omitempty"`
}

// Member is one directional owner → member row.
type Member struct {
	hideEmail    bool       // consent state for a self-joined member in the hosted stand-in
	ID           string     `json:"id"`
	Email        string     `json:"email"`
	Name         string     `json:"name"`
	Circle       string     `json:"circle"`
	Status       string     `json:"status"` // pending | active
	Mutual       bool       `json:"mutual"` // both directional rows exist and are active
	InvitationID string     `json:"invitation_id,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	AcceptedAt   *time.Time `json:"accepted_at"`

	owner string
}

// Invitation is a pending invite as the invitee sees it. It never carries
// the inviter's circle (least disclosure).
type Invitation struct {
	ID        string    `json:"id"`
	FromEmail string    `json:"from_email"`
	Status    string    `json:"status"` // pending
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`

	to       string
	memberID string
	accepted bool
}

// MemberOf is one row of the reverse view. It never carries the owner's
// circle (least disclosure).
type MemberOf struct {
	ID         string    `json:"id"`
	OwnerEmail string    `json:"owner_email"`
	Status     string    `json:"status"`
	Mutual     bool      `json:"mutual"`
	Since      time.Time `json:"since"`
}

// Host is a master host record created by identity-only pairing.
type Host struct {
	Host       string    `json:"host"`
	Hostname   string    `json:"hostname,omitempty"`
	OS         string    `json:"os,omitempty"`
	Arch       string    `json:"arch,omitempty"`
	OwnerEmail string    `json:"owner_email"`
	PairedAt   time.Time `json:"paired_at"`
}

// Group is an owner group holding owner and member emails.
type Group struct {
	Name    string   `json:"name"`
	Members []string `json:"members"`
	// Hiring and Candidates: the team is open for applications on its page
	// (teamspace_candidates.go); the list is the owner's.
	Hiring     bool        `json:"hiring,omitempty"`
	Candidates []Candidate `json:"-"`
	owner      string
}

// Share is an owner grant for one host/app, evaluated against circles, groups, emails.
type Share struct {
	Alias     string    `json:"alias,omitempty"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
	ID        string    `json:"id"`
	Host      string    `json:"host"`
	App       string    `json:"app"`
	Circles   []string  `json:"circles"`
	Groups    []string  `json:"groups"`
	Emails    []string  `json:"emails"`
	Created   time.Time `json:"created"`
	owner     string
}

type SuiteApp struct {
	Host string `json:"host"`
	App  string `json:"app"`
}
type Suite struct {
	Name      string     `json:"name"`
	Apps      []SuiteApp `json:"apps"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	owner     string
}
type SuiteShare struct {
	ID      string    `json:"id"`
	Suite   string    `json:"suite"`
	Circles []string  `json:"circles"`
	Groups  []string  `json:"groups"`
	Emails  []string  `json:"emails"`
	Created time.Time `json:"created"`
	owner   string
}

// Satellite is the master's satellite record. Attached and Hosts are
// per-caller views: Hosts for owner tokens, Attached for host tokens.
type Satellite struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Endpoint   string   `json:"endpoint"`
	State      string   `json:"state"`
	OwnerEmail string   `json:"owner_email,omitempty"`
	Hosts      []string `json:"hosts,omitempty"`
	Attached   *bool    `json:"attached,omitempty"`
}

// Assignment is the host → satellite assignment (S5), one per host/satellite pair.
type Assignment struct {
	Host        string     `json:"host"`
	SatelliteID string     `json:"satellite_id"`
	State       string     `json:"state"` // pending | attached
	AssignedAt  time.Time  `json:"assigned_at"`
	AttachedAt  *time.Time `json:"attached_at"`

	owner string
}

// SatelliteHost is a satellite's record of an attached host.
type SatelliteHost struct {
	Host       string    `json:"host"`
	Hostname   string    `json:"hostname,omitempty"`
	OS         string    `json:"os,omitempty"`
	Arch       string    `json:"arch,omitempty"`
	AttachedAt time.Time `json:"attached_at"`
}

type assignmentKey struct {
	host, satellite string
}

type token struct {
	email     string // owner identity (owner, host and attach tokens all resolve to one)
	host      string // host, attach, satellite-host tokens
	satellite string // attach (audience), satellite-host
	scopes    []string
	expires   time.Time
	used      string // attach: body hash of the redeeming request
	grantID   string
	revoked   bool
}

type pairCode struct {
	owner   string
	expires time.Time
	host    string // set on first redemption
	token   string
}

type idemEntry struct {
	bodyHash [32]byte
	status   int
	body     []byte
	at       time.Time
}

// registration is the matrix-tunnel registration a real satellite returns
// with an attach (wire §4): legacy /api/register/exchange fields. The fake
// runs no tunnel; the values only have to be well-formed.
func (s *satServer) registration(host, accessToken string) map[string]any {
	return map[string]any{
		"agent_name": host, "server_addr": "127.0.0.1", "server_port": 7000,
		"protocol": "websocket", "token": "fake-matrix-token", "remote_port": 0,
		"access_token": accessToken,
	}
}

type satServer struct {
	sat         *Satellite
	srv         *httptest.Server
	hosts       map[string]*SatelliteHost
	token       map[string]string // host -> satellite host token
	loginGrants map[string]bool   // accounts that have signed in to this satellite
	apps        map[string]http.Handler
}

// Fake is the in-memory cloudbox. All exported methods are safe for
// concurrent use.
type Fake struct {
	// Master is the master server; its URL is the client's base URL.
	Master *httptest.Server

	mu               sync.Mutex
	now              func() time.Time
	seq              int
	tokens           map[string]*token
	members          map[string]*Member // id -> row
	invitations      map[string]*Invitation
	codes            map[string]*pairCode
	hosts            map[string]*Host // host name -> record
	sats             map[string]*satServer
	assignments      map[assignmentKey]*Assignment // host/satellite -> assignment
	shares           map[string]*Share
	suites           map[string]*Suite
	suiteShares      map[string]*SuiteShare
	groups           map[string]*Group
	directory        map[string]card.SignedListing
	items            map[[2]string]card.SignedItem
	itemKeys         map[string][]byte
	appReleases      map[string]json.RawMessage
	profiles         map[string]*socialProfile
	profileApps      map[string]profileApp
	profileHosts     map[string]profileHostState
	profileReads     profilepage.Reads
	profileApprovals map[string]*profileApproval
	ownerSessions    map[string]gatewaySession
	chatPeers        map[string]chatPeer
	chatKey          ed25519.PrivateKey
	chatCircles      map[chatCircleKey]*chatCircle
	chatBufferOn     bool
	idem             map[string]*idemEntry
	admitRules       map[string][]AdmitRule

	feedbackSeen  map[feedbackKey]struct{}
	feedbackItems map[string]*feedbackAggregate

	usageEntries []usageEntry
	usageLatest  map[usageKey]int

	invitationMailDisabled bool
}

// New starts a fake master; it is closed (with every satellite) at t's end.
func New(t testing.TB) *Fake {
	t.Helper()
	f := &Fake{
		now:         func() time.Time { return time.Now().UTC().Truncate(time.Second) },
		tokens:      map[string]*token{},
		members:     map[string]*Member{},
		invitations: map[string]*Invitation{},
		codes:       map[string]*pairCode{},
		hosts:       map[string]*Host{},
		sats:        map[string]*satServer{},
		assignments: map[assignmentKey]*Assignment{},
		shares:      map[string]*Share{}, suites: map[string]*Suite{}, suiteShares: map[string]*SuiteShare{},
		groups:           map[string]*Group{},
		profiles:         map[string]*socialProfile{},
		profileApps:      map[string]profileApp{},
		profileHosts:     map[string]profileHostState{},
		profileApprovals: map[string]*profileApproval{},
		ownerSessions:    map[string]gatewaySession{},
		chatCircles:      map[chatCircleKey]*chatCircle{},
		idem:             map[string]*idemEntry{},
		admitRules:       map[string][]AdmitRule{},
	}
	f.Master = httptest.NewServer(f.withIdempotency(http.HandlerFunc(f.serveMaster)))
	t.Cleanup(func() {
		f.Master.Close()
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, s := range f.sats {
			s.srv.Close()
		}
	})
	return f
}

// SetNow pins the fake's clock (for expiry tests).
func (f *Fake) SetNow(now func() time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = now
}

// SetInvitationMailConfigured controls whether the fake reports invitation mail as sent.
func (f *Fake) SetInvitationMailConfigured(configured bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.invitationMailDisabled = !configured
}

// URL is the master base URL.
func (f *Fake) URL() string { return f.Master.URL }

// AddOwner seeds an identity and returns an unscoped (legacy) owner token,
// which carries every owner scope.
func (f *Fake) AddOwner(email string) string {
	return f.AddToken(email, ownerScopes...)
}

// AddToken seeds an owner token carrying exactly the given scopes.
func (f *Fake) AddToken(email string, scopes ...string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	tok := f.nextID("tok")
	f.tokens[tok] = &token{email: strings.ToLower(email), scopes: append([]string(nil), scopes...)}
	return tok
}

// AddSatellite seeds an enabled satellite owned by ownerEmail, starts its
// httptest server, and returns its id. The record's endpoint is that server.
func (f *Fake) AddSatellite(t testing.TB, ownerEmail, name string) string {
	t.Helper()
	f.mu.Lock()
	id := f.nextID("sat")
	s := &satServer{
		sat:         &Satellite{ID: id, Name: name, State: "enabled", OwnerEmail: strings.ToLower(ownerEmail)},
		hosts:       map[string]*SatelliteHost{},
		token:       map[string]string{},
		loginGrants: make(map[string]bool),
		apps:        map[string]http.Handler{},
	}
	f.sats[id] = s
	f.mu.Unlock()
	satAPI := f.withIdempotency(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.serveSatellite(s, w, r)
	}))
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/matrix/h/"):
			// A mounted app has its own idempotency semantics. Authorize every request.
			f.serveSatelliteApp(s, w, r)
		case r.URL.Path == "/api/v1/tokens/exchange":
			// Current admission, account expiry and scope determine each exchange.
			f.serveSatellite(s, w, r)
		default:
			satAPI.ServeHTTP(w, r)
		}
	}))
	f.mu.Lock()
	s.sat.Endpoint = s.srv.URL
	f.mu.Unlock()
	return id
}

// RecordSatelliteLogin records a browser sign-in. Admission is checked again
// at exchange time, so a past sign-in cannot override a revoked rule.
func (f *Fake) RecordSatelliteLogin(id, email string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if sat := f.sats[id]; sat != nil {
		sat.loginGrants[strings.ToLower(email)] = true
	}
}

// SatelliteURL returns the satellite server's base URL, or "" if unknown.
func (f *Fake) SatelliteURL(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s := f.sats[id]; s != nil {
		return s.sat.Endpoint
	}
	return ""
}

// MountApp attaches an upstream handler at /matrix/h/<host>/app/<app> on a
// satellite. Requests require an exchanged satellite Bearer token carrying
// host:proxy and pass HostShares.CanReach(email, host, app); admitted requests
// forward X-Periscope-User and X-Forwarded-Prefix with the mount prefix
// stripped from r.URL.Path.
func (f *Fake) MountApp(satID, host, app string, h http.Handler) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s := f.sats[satID]; s != nil {
		s.apps[host+"\x00"+app] = h
	}
}

// SetSatelliteState changes a satellite's state (e.g. "stopped" to exercise
// satellite_unavailable).
func (f *Fake) SetSatelliteState(id, state string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s := f.sats[id]; s != nil {
		s.sat.State = state
	}
}

// --- plumbing ---------------------------------------------------------------

func (f *Fake) nextID(prefix string) string {
	f.seq++
	return fmt.Sprintf("%s_%04d", prefix, f.seq)
}

type apiError struct {
	status int
	body   ErrorBody
}

func errf(status int, code, format string, args ...any) *apiError {
	return &apiError{status: status, body: ErrorBody{Code: code, Error: fmt.Sprintf(format, args...)}}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if w.Header().Get("Cache-Control") == "" {
		w.Header().Set("Cache-Control", "no-store")
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, e *apiError) {
	if e.body.RetryAfter > 0 {
		w.Header().Set("Retry-After", fmt.Sprint(e.body.RetryAfter))
	}
	writeJSON(w, e.status, e.body)
}

// decode reads a JSON body strictly: unknown fields are 400 bad_request. An
// empty body leaves v untouched.
func decode(r *http.Request, v any) *apiError {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return errf(400, "bad_request", "read body: %v", err)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return errf(400, "bad_request", "body: %v", err)
	}
	return nil
}

// auth resolves the Bearer token and checks that it carries one of scopes.
// Caller holds f.mu.
func (f *Fake) auth(r *http.Request, scopes ...string) (*token, *apiError) {
	h := r.Header.Get("Authorization")
	raw, ok := strings.CutPrefix(h, "Bearer ")
	if !ok || raw == "" {
		return nil, errf(401, "unauthorized", "missing Bearer token")
	}
	tok := f.tokens[raw]
	if tok == nil {
		return nil, errf(401, "unauthorized", "invalid token")
	}
	if tok.grantID != "" {
		if tok.revoked {
			return nil, errf(401, "token_revoked", "profile write grant revoked")
		}
		if !f.now().Before(tok.expires) {
			return nil, errf(401, "token_expired", "profile write grant expired")
		}
		if r.Method != http.MethodPut || r.URL.Path != "/api/v1/profile" {
			return nil, errf(403, "insufficient_scope", "profile write grant only permits the owner's profile PUT")
		}
	}
	if !tok.expires.IsZero() && !f.now().Before(tok.expires) {
		return nil, errf(401, "unauthorized", "token expired")
	}
	if len(scopes) == 0 {
		return tok, nil
	}
	for _, want := range scopes {
		for _, have := range tok.scopes {
			if have == want {
				return tok, nil
			}
		}
	}
	e := errf(403, "insufficient_scope", "token lacks scope %s", strings.Join(scopes, " or "))
	e.body.RequiredScope = scopes[0]
	return nil, e
}

func hasScope(tok *token, s string) bool {
	for _, have := range tok.scopes {
		if have == s {
			return true
		}
	}
	return false
}

// recorder captures a response so it can be replayed for an Idempotency-Key.
type recorder struct {
	http.ResponseWriter
	status int
	buf    bytes.Buffer
}

func (r *recorder) WriteHeader(s int) { r.status = s; r.ResponseWriter.WriteHeader(s) }
func (r *recorder) Write(b []byte) (int, error) {
	r.buf.Write(b)
	return r.ResponseWriter.Write(b)
}

// withIdempotency implements the contract's Idempotency-Key rule for POST:
// same caller + method + path + key + body within 24h replays the original
// response; a different body is 422 idempotency_mismatch.
func (f *Fake) withIdempotency(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Idempotency-Key")
		if r.Method != http.MethodPost || key == "" || r.URL.Path == feedbackwire.PostPath || strings.HasPrefix(r.URL.Path, chatPrefix) {
			next.ServeHTTP(w, r)
			return
		}
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		r.Body = io.NopCloser(bytes.NewReader(raw))
		if r.URL.Path == "/api/v1/tokens" {
			var body struct{ Grant string }
			if json.Unmarshal(raw, &body) == nil && body.Grant != "" {
				next.ServeHTTP(w, r)
				return
			}
		}
		sum := sha256.Sum256(raw)
		slot := r.Host + "|" + r.Header.Get("Authorization") + "|" + r.URL.Path + "|" + key
		f.mu.Lock()
		e := f.idem[slot]
		if e != nil && f.now().Sub(e.at) > IdempotencyTTL {
			delete(f.idem, slot)
			e = nil
		}
		f.mu.Unlock()
		if e != nil {
			if e.bodyHash != sum {
				writeErr(w, errf(422, "idempotency_mismatch", "Idempotency-Key %q was used with a different body", key))
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(e.status)
			_, _ = w.Write(e.body)
			return
		}
		rec := &recorder{ResponseWriter: w, status: 200}
		next.ServeHTTP(rec, r)
		if rec.status/100 == 2 {
			f.mu.Lock()
			f.idem[slot] = &idemEntry{bodyHash: sum, status: rec.status, body: rec.buf.Bytes(), at: f.now()}
			f.mu.Unlock()
		}
	})
}

// route matches "a/b/:id/c" style patterns against a path, returning the
// :params in order.
func route(path, pattern string) ([]string, bool) {
	ps := strings.Split(strings.Trim(path, "/"), "/")
	qs := strings.Split(strings.Trim(pattern, "/"), "/")
	if len(ps) != len(qs) {
		return nil, false
	}
	var params []string
	for i, q := range qs {
		if strings.HasPrefix(q, ":") {
			if ps[i] == "" {
				return nil, false
			}
			params = append(params, ps[i])
		} else if q != ps[i] {
			return nil, false
		}
	}
	return params, true
}

// --- master -----------------------------------------------------------------

// Circles is the default circle suggestions; DefaultCircle is least
// privilege. A circle is any owner-chosen name passing validCircle.
var Circles = []string{"family", "friend", "team", "guest"}

const DefaultCircle = "guest"

// reservedCircles name built-in audiences that may not be member circles.
var reservedCircles = []string{"public", "owner"}

// validCircle enforces the circle rule: a lowercase slug [a-z0-9-] of 1-32
// characters; reserved names refused. The error text is actionable.
func validCircle(c string) *apiError {
	const rule = "a lowercase slug [a-z0-9-] of 1-32 chars, e.g. family, friend, team, guest or your own name"
	for _, r := range reservedCircles {
		if c == r {
			return errf(422, "invalid_circle", "circle %q is reserved; pick %s", c, rule)
		}
	}
	if len(c) < 1 || len(c) > 32 {
		return errf(422, "invalid_circle", "circle %q is %d chars; want %s", c, len(c), rule)
	}
	for _, r := range c {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return errf(422, "invalid_circle", "circle %q: use %s", c, rule)
		}
	}
	return nil
}

// mutual reports whether a and b each hold an active row for the other —
// the condition every downstream membership check requires. Caller holds f.mu.
func (f *Fake) mutual(a, b string) bool {
	ab, ba := f.memberRow(a, b), f.memberRow(b, a)
	return ab != nil && ba != nil && ab.Status == "active" && ba.Status == "active"
}

// view renders a member row with its derived mutual flag. Caller holds f.mu.
func (f *Fake) view(m *Member) Member {
	v := *m
	v.Mutual = f.mutual(m.owner, m.Email)
	if m.hideEmail {
		v.Email = ""
	}
	return v
}

func (f *Fake) serveMaster(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, chatPrefix) {
		if !f.chatBufferEnabled() {
			// Like a hub released before the delivery buffer: the route is absent.
			http.NotFound(w, r)
			return
		}
		f.serveChatCircle(w, r)
		return
	}
	if f.serveProfilePageRoute(w, r) {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	p, m := r.URL.Path, r.Method
	var e *apiError
	switch {
	case p == feedbackwire.PostPath && m == http.MethodPost:
		e = f.postFeedback(w, r)
	case p == feedbackwire.AdminPath && m == http.MethodGet:
		e = f.getFeedback(w, r)
	case p == usageledger.ReportPath && m == http.MethodPost:
		e = f.reportUsage(w, r)
	case p == usageledger.LedgerPath && m == http.MethodGet:
		e = f.usageLedger(w, r)
	case p == "/api/v1/tokens" && m == http.MethodPost:
		e = f.createToken(w, r)
	case p == "/api/v1/tokens" && m == http.MethodGet:
		e = f.listTokens(w, r)
	case p == "/mcp" && m == http.MethodPost:
		e = f.gatewayApprove(w, r)
	case p == "/api/v1/peer/chat-ticket" && m == http.MethodPost:
		e = f.chatTicket(w, r)
	case p == "/api/v1/members" && m == http.MethodGet:
		e = f.listMembers(w, r)
	case p == "/api/v1/members" && m == http.MethodPost:
		e = f.addMember(w, r)
	case p == card.ItemPath:
		e = f.directoryItems(w, r)
	case p == card.DirectoryPath && m == http.MethodGet:
		e = f.searchDirectory(w, r)
	case p == card.DirectoryPath && m == http.MethodPut:
		e = f.publishListing(w, r)
	case strings.HasPrefix(p, card.DirectoryPath+"/") && strings.HasSuffix(p, "/release") && strings.Count(strings.TrimPrefix(p, card.DirectoryPath+"/"), "/") == 3:
		e = f.directoryRelease(w, r)
	case strings.HasPrefix(p, card.DirectoryPath+"/") && m == http.MethodGet:
		if entry, ok := f.directory[f.URL()+p]; ok {
			writeJSON(w, 200, entry)
		} else {
			e = notFound()
		}
	case p == "/api/v1/profile" && m == http.MethodGet:
		e = f.getSelfProfile(w, r)
	case p == "/api/v1/profile" && m == http.MethodPut:
		e = f.putSelfProfile(w, r)
	case p == "/api/v1/profiles" && (m == http.MethodGet || m == http.MethodHead):
		e = f.getProfileByEmail(w, r)
	case p == "/api/v1/members/of" && m == http.MethodGet:
		e = f.membersOf(w, r)
	case p == "/api/v1/member/invitations" && m == http.MethodGet:
		e = f.listInvitations(w, r)
	case p == "/api/v1/hosts/invites" && m == http.MethodPost:
		e = f.createPairCode(w, r)
	case p == "/api/v1/hosts/pair" && m == http.MethodPost:
		e = f.pair(w, r)
	case p == "/api/v1/hosts/self" && m == http.MethodDelete:
		e = f.unpair(w, r)
	case p == "/api/v1/suites" && m == http.MethodGet:
		e = f.listSuites(w, r)
	case p == "/api/v1/groups" && m == http.MethodGet:
		e = f.listGroups(w, r)
	case func() bool { _, ok := route(p, "api/v1/groups/:name/members"); return ok }() && m == http.MethodPost:
		ps, _ := route(p, "api/v1/groups/:name/members")
		e = f.addGroupMembers(w, r, ps[0])
	case func() bool { _, ok := route(p, "api/v1/groups/:name/members/:email"); return ok }() && m == http.MethodDelete:
		ps, _ := route(p, "api/v1/groups/:name/members/:email")
		e = f.removeGroupMember(w, r, ps[0], ps[1])
	case func() bool { _, ok := route(p, "api/v1/groups/:name/hiring"); return ok }() && m == http.MethodPut:
		ps, _ := route(p, "api/v1/groups/:name/hiring")
		e = f.setGroupHiring(w, r, ps[0])
	case func() bool { _, ok := route(p, "api/v1/groups/:name/candidates"); return ok }() && m == http.MethodGet:
		ps, _ := route(p, "api/v1/groups/:name/candidates")
		e = f.listCandidates(w, r, ps[0])
	case func() bool { _, ok := route(p, "api/v1/teamspace/:profile/:group/candidates"); return ok }() && m == http.MethodPost:
		ps, _ := route(p, "api/v1/teamspace/:profile/:group/candidates")
		e = f.applyToTeam(w, r, ps[0], ps[1])
	case func() bool { _, ok := route(p, "api/v1/groups/:name"); return ok }() && m == http.MethodDelete:
		ps, _ := route(p, "api/v1/groups/:name")
		e = f.deleteGroup(w, r, ps[0])
	case func() bool { _, ok := route(p, "api/v1/hosts/:host/apps/:app/who"); return ok }() && m == http.MethodGet:
		ps, _ := route(p, "api/v1/hosts/:host/apps/:app/who")
		e = f.whoAdmitted(w, r, ps[0], ps[1])
	case func() bool { _, ok := route(p, "api/v1/hosts/:host/shares/timed"); return ok }() && m == http.MethodPut:
		ps, _ := route(p, "api/v1/hosts/:host/shares/timed")
		e = f.putTimedShare(w, r, ps[0])
	case func() bool { _, ok := route(p, "api/v1/hosts/:host/shares"); return ok }():
		ps, _ := route(p, "api/v1/hosts/:host/shares")
		if m == http.MethodGet {
			e = f.listHostShares(w, r, ps[0])
		} else if m == http.MethodPost {
			e = f.addHostShare(w, r, ps[0])
		} else {
			e = errf(404, "not_found", "no route")
		}
	case p == "/api/v1/satellites" && m == http.MethodGet:
		e = f.listSatellites(w, r)
	case func() bool { _, ok := route(p, "api/v1/satellites/:id/admit"); return ok }():
		ps, _ := route(p, "api/v1/satellites/:id/admit")
		e = f.satelliteAdmit(w, r, ps[0])
	case p == "/api/v1/satellites/assignment" && m == http.MethodGet:
		e = f.listAssignments(w, r)
	default:
		if ps, ok := route(p, "api/v1/suites/:name"); ok && m == http.MethodGet {
			e = f.showSuite(w, r, ps[0])
		} else if ok && m == http.MethodPut {
			e = f.putSuite(w, r, ps[0])
		} else if ok && m == http.MethodDelete {
			e = f.deleteSuite(w, r, ps[0])
		} else if ps, ok := route(p, "api/v1/suites/:name/apps"); ok && m == http.MethodPost {
			e = f.addSuiteApp(w, r, ps[0])
		} else if ps, ok := route(p, "api/v1/suites/:name/apps/:host/:app"); ok && m == http.MethodDelete {
			e = f.removeSuiteApp(w, r, ps[0], ps[1], ps[2])
		} else if ps, ok := route(p, "api/v1/suites/:name/shares"); ok && m == http.MethodGet {
			e = f.listSuiteShares(w, r, ps[0])
		} else if ok && m == http.MethodPost {
			e = f.addSuiteShare(w, r, ps[0])
		} else if ps, ok := route(p, "api/v1/suites/:name/shares/:id"); ok && m == http.MethodDelete {
			e = f.deleteSuiteShare(w, r, ps[0], ps[1])
		} else if ps, ok := route(p, "api/v1/hosts/:host/shares/:id"); ok && m == http.MethodDelete {
			e = f.deleteHostShare(w, r, ps[0], ps[1])
		} else if ps, ok := route(p, "api/v1/tokens/:id"); ok && m == http.MethodDelete {
			e = f.revokeProfileGrant(w, r, ps[0])
		} else if ps, ok := route(p, "api/v1/profiles/:id"); ok && (m == http.MethodGet || m == http.MethodHead) {
			e = f.getProfile(w, r, ps[0])
		} else if ps, ok := route(p, "api/v1/members/:id"); ok && m == http.MethodPatch {
			e = f.patchMember(w, r, ps[0])
		} else if ok && m == http.MethodDelete {
			e = f.deleteMember(w, r, ps[0])
		} else if ps, ok := route(p, "api/v1/member/invitations/:id/accept"); ok && m == http.MethodPost {
			e = f.accept(w, r, ps[0])
		} else if ps, ok := route(p, "api/v1/satellites/:id/attach"); ok && m == http.MethodPost {
			e = f.attach(w, r, ps[0])
		} else if ok && m == http.MethodDelete {
			e = f.detach(w, r, ps[0])
		} else if ps, ok := route(p, "api/v1/satellites/:id"); ok && m == http.MethodGet {
			e = f.showSatellite(w, r, ps[0])
		} else {
			e = errf(404, "not_found", "no route %s %s", m, p)
		}
	}
	if e != nil {
		if strings.HasPrefix(p, "/api/v1/profile") {
			w.Header().Set("Cache-Control", "private, no-store")
		}
		writeErr(w, e)
	}
}

func (f *Fake) listMembers(w http.ResponseWriter, r *http.Request) *apiError {
	tok, e := f.auth(r, ScopeMembersRead, ScopeHost)
	if e != nil {
		return e
	}
	circle := r.URL.Query().Get("circle")
	out := []Member{}
	for _, m := range f.members {
		if m.owner == tok.email && (circle == "" || m.Circle == circle) {
			out = append(out, f.view(m))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	w.Header().Set("Cache-Control", fmt.Sprintf("private, max-age=%d", int(MembershipTTL.Seconds())))
	writeJSON(w, 200, map[string]any{"members": out})
	return nil
}

func (f *Fake) memberRow(owner, email string) *Member {
	for _, m := range f.members {
		if m.owner == owner && m.Email == email {
			return m
		}
	}
	return nil
}

func (f *Fake) addMember(w http.ResponseWriter, r *http.Request) *apiError {
	tok, e := f.auth(r, ScopeMembersWrite)
	if e != nil {
		return e
	}
	var body struct {
		Email  string `json:"email"`
		Circle string `json:"circle"`
		Notify *bool  `json:"notify"`
	}
	if e := decode(r, &body); e != nil {
		return e
	}
	email := strings.ToLower(strings.TrimSpace(body.Email))
	if at := strings.Index(email, "@"); at < 1 || at == len(email)-1 {
		return errf(422, "invalid_email", "email %q is not an address", body.Email)
	}
	if body.Circle == "" {
		body.Circle = DefaultCircle
	}
	if e := validCircle(body.Circle); e != nil {
		return e
	}
	if email == tok.email {
		return errf(422, "self_member", "cannot add yourself as a member")
	}
	m := f.memberRow(tok.email, email)
	status := http.StatusOK
	now := f.now()
	if m == nil {
		status = http.StatusCreated
		m = &Member{ID: f.nextID("mem"), Email: email, Circle: body.Circle, Status: "pending", CreatedAt: now, owner: tok.email}
		f.members[m.ID] = m
	}
	response := map[string]any{}
	emailStatus := "skipped"
	if m.Status == "pending" {
		inv := f.invitations[m.InvitationID]
		if inv == nil {
			inv = &Invitation{ID: f.nextID("inv"), FromEmail: tok.email, Status: "pending", to: email, memberID: m.ID}
			m.InvitationID = inv.ID
			f.invitations[inv.ID] = inv
		}
		inv.CreatedAt = now
		inv.ExpiresAt = now.Add(InvitationTTL)
		response["invitation"] = inv
		if body.Notify == nil || *body.Notify {
			emailStatus = "sent"
			if f.invitationMailDisabled {
				emailStatus = "not_sent"
				const emailError = "mail not configured; invitation not sent"
				response["email_error"] = emailError
				w.Header().Set("X-Invitation-Email-Error", emailError)
			}
		}
	}
	response["member"] = f.view(m)
	response["resent"] = status == http.StatusOK && emailStatus == "sent"
	response["email_sent"] = emailStatus == "sent"
	response["email_status"] = emailStatus
	w.Header().Set("X-Invitation-Email", emailStatus)
	writeJSON(w, status, response)
	return nil
}

func (f *Fake) patchMember(w http.ResponseWriter, r *http.Request, id string) *apiError {
	tok, e := f.auth(r, ScopeMembersWrite)
	if e != nil {
		return e
	}
	var body struct {
		Circle *string `json:"circle"`
		Name   *string `json:"name"`
	}
	if e := decode(r, &body); e != nil {
		return e
	}
	m := f.members[id]
	if m == nil || m.owner != tok.email {
		return errf(404, "not_found", "member %s not found", id)
	}
	if body.Circle != nil {
		if e := validCircle(*body.Circle); e != nil {
			return e
		}
		m.Circle = *body.Circle
	}
	if body.Name != nil {
		name := strings.TrimSpace(*body.Name)
		if name == "" || len(name) > 100 {
			return errf(422, "invalid_name", "name must be 1-100 characters")
		}
		m.Name = name
	}
	writeJSON(w, 200, map[string]any{"member": f.view(m)})
	return nil
}

func (f *Fake) deleteMember(w http.ResponseWriter, r *http.Request, id string) *apiError {
	tok, e := f.auth(r, ScopeMembersWrite)
	if e != nil {
		return e
	}
	if m := f.members[id]; m != nil && m.owner == tok.email {
		delete(f.members, id)
		delete(f.invitations, m.InvitationID)
		f.dropCrossOwnerAttachments(m.owner, m.Email)
		for _, g := range f.groups {
			if g.owner == m.owner {
				newMembers := make([]string, 0, len(g.Members))
				for _, mem := range g.Members {
					if !strings.EqualFold(mem, m.Email) {
						newMembers = append(newMembers, mem)
					}
				}
				g.Members = newMembers
			}
		}
	}
	w.WriteHeader(204)
	return nil
}

func (f *Fake) listInvitations(w http.ResponseWriter, r *http.Request) *apiError {
	tok, e := f.auth(r, ScopeMembersRead)
	if e != nil {
		return e
	}
	out := []Invitation{}
	for _, inv := range f.invitations {
		if inv.to == tok.email && !inv.accepted && f.now().Before(inv.ExpiresAt) {
			out = append(out, *inv)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	writeJSON(w, 200, map[string]any{"invitations": out})
	return nil
}

func (f *Fake) accept(w http.ResponseWriter, r *http.Request, id string) *apiError {
	tok, e := f.auth(r, ScopeMembersWrite)
	if e != nil {
		return e
	}
	var body struct {
		Circle string `json:"circle"`
	}
	if e := decode(r, &body); e != nil {
		return e
	}
	inv := f.invitations[id]
	if inv == nil || inv.to != tok.email || f.members[inv.memberID] == nil {
		return errf(404, "not_found", "invitation %s not found", id)
	}
	if !inv.accepted && !f.now().Before(inv.ExpiresAt) {
		return errf(410, "invitation_expired", "invitation %s expired at %s", id, inv.ExpiresAt.Format(time.RFC3339))
	}
	if body.Circle == "" {
		body.Circle = DefaultCircle
	}
	if e := validCircle(body.Circle); e != nil {
		return e
	}
	now := f.now()
	fwd := f.members[inv.memberID]
	if fwd.Status != "active" {
		fwd.Status, fwd.AcceptedAt = "active", &now
	}
	inv.accepted = true
	rev := f.memberRow(tok.email, inv.FromEmail)
	if rev == nil {
		rev = &Member{ID: f.nextID("mem"), Email: inv.FromEmail, Circle: body.Circle, CreatedAt: now, owner: tok.email}
		f.members[rev.ID] = rev
	}
	if rev.Status != "active" {
		rev.Status, rev.AcceptedAt = "active", &now
	}
	writeJSON(w, 200, map[string]any{"member": f.view(fwd), "reverse": f.view(rev)})
	return nil
}

func (f *Fake) membersOf(w http.ResponseWriter, r *http.Request) *apiError {
	tok, e := f.auth(r, ScopeMembersRead, ScopeHost)
	if e != nil {
		return e
	}
	out := []MemberOf{}
	for _, m := range f.members {
		if m.Email != tok.email {
			continue
		}
		since := m.CreatedAt
		if m.AcceptedAt != nil {
			since = *m.AcceptedAt
		}
		out = append(out, MemberOf{ID: m.ID, OwnerEmail: m.owner, Status: m.Status, Mutual: f.mutual(m.owner, m.Email), Since: since})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	w.Header().Set("Cache-Control", fmt.Sprintf("private, max-age=%d", int(MembershipTTL.Seconds())))
	writeJSON(w, 200, map[string]any{"of": out})
	return nil
}

func (f *Fake) createPairCode(w http.ResponseWriter, r *http.Request) *apiError {
	tok, e := f.auth(r, ScopeHostsWrite)
	if e != nil {
		return e
	}
	if e := decode(r, &struct{}{}); e != nil {
		return e
	}
	f.seq++
	code := fmt.Sprintf("PAIR-%04d", f.seq)
	exp := f.now().Add(PairCodeTTL)
	f.codes[code] = &pairCode{owner: tok.email, expires: exp}
	writeJSON(w, 201, map[string]any{"code": code, "expires_at": exp})
	return nil
}

func (f *Fake) pair(w http.ResponseWriter, r *http.Request) *apiError {
	var body struct {
		Code     string `json:"code"`
		Host     string `json:"host"`
		Hostname string `json:"hostname"`
		OS       string `json:"os"`
		Arch     string `json:"arch"`
	}
	if e := decode(r, &body); e != nil {
		return e
	}
	if body.Code == "" || body.Host == "" {
		return errf(400, "bad_request", "code and host are required")
	}
	c := f.codes[body.Code]
	if c == nil {
		return errf(401, "invalid_code", "pair code is not valid")
	}
	if !f.now().Before(c.expires) {
		return errf(410, "code_expired", "pair code expired")
	}
	if c.host != "" {
		if c.host == body.Host && f.tokens[c.token] != nil {
			writeJSON(w, 200, map[string]any{"host": f.hosts[c.host], "token": c.token, "scopes": []string{ScopeHost}, "tunnel": false})
			return nil
		}
		return errf(409, "code_consumed", "pair code already used")
	}
	if _, taken := f.hosts[body.Host]; taken {
		return errf(409, "host_exists", "host %q is already paired; unpair it first", body.Host)
	}
	h := &Host{Host: body.Host, Hostname: body.Hostname, OS: body.OS, Arch: body.Arch, OwnerEmail: c.owner, PairedAt: f.now()}
	f.hosts[h.Host] = h
	tk := f.nextID("htok")
	f.tokens[tk] = &token{email: c.owner, host: h.Host, scopes: []string{ScopeHost}}
	c.host, c.token = h.Host, tk
	writeJSON(w, 201, map[string]any{"host": h, "token": tk, "scopes": []string{ScopeHost}, "tunnel": false})
	return nil
}

func (f *Fake) unpair(w http.ResponseWriter, r *http.Request) *apiError {
	tok, e := f.auth(r, ScopeHost)
	if e != nil {
		return e
	}
	for _, a := range f.assignments {
		if a.Host == tok.host {
			f.dropAttachment(tok.host, a.SatelliteID)
		}
	}
	delete(f.hosts, tok.host)
	for k, t := range f.tokens {
		if t.host == tok.host {
			if t.grantID != "" {
				t.revoked = true
			} else {
				delete(f.tokens, k)
			}
		}
	}
	w.WriteHeader(204)
	return nil
}

// dropCrossOwnerAttachments detaches every host of a from a satellite of b,
// and vice versa, once a and b are no longer mutual members.
func (f *Fake) dropCrossOwnerAttachments(a, b string) {
	if f.mutual(a, b) {
		return
	}
	for _, as := range f.assignments {
		s := f.sats[as.SatelliteID]
		if s == nil {
			continue
		}
		if (as.owner == a && s.sat.OwnerEmail == b) || (as.owner == b && s.sat.OwnerEmail == a) {
			f.dropAttachment(as.Host, as.SatelliteID)
		}
	}
}

// dropAttachment removes host's assignment to satID, invalidates its
// attach tokens and revokes its satellite host token. The fake revokes
// immediately; the contract allows up to 60s at the satellite.
func (f *Fake) dropAttachment(host, satID string) {
	delete(f.assignments, assignmentKey{host, satID})
	for k, t := range f.tokens {
		if t.host == host && t.satellite == satID {
			delete(f.tokens, k)
		}
	}
	if s := f.sats[satID]; s != nil {
		delete(s.hosts, host)
		delete(s.token, host)
	}
}

// satelliteView renders a satellite record for the caller.
func (f *Fake) satelliteView(s *satServer, tok *token) Satellite {
	v := *s.sat
	if hasScope(tok, ScopeHost) {
		a := f.assignments[assignmentKey{tok.host, s.sat.ID}]
		att := a != nil && a.State == "attached"
		v.Attached = &att
		return v
	}
	for _, a := range f.assignments {
		if a.SatelliteID == s.sat.ID && a.State == "attached" {
			v.Hosts = append(v.Hosts, a.Host)
		}
	}
	sort.Strings(v.Hosts)
	return v
}

// mayUse reports whether tok may see/attach to s: its owner's own satellite,
// or — for a host token — one owned by a MUTUAL member of the host's owner.
func (f *Fake) mayUse(s *satServer, tok *token) bool {
	if s.sat.OwnerEmail == tok.email {
		return true
	}
	return hasScope(tok, ScopeHost) && f.mutual(s.sat.OwnerEmail, tok.email)
}

func (f *Fake) visibleSatellite(id string, tok *token) *satServer {
	s := f.sats[id]
	if s == nil || !f.mayUse(s, tok) {
		return nil
	}
	return s
}

func (f *Fake) listSatellites(w http.ResponseWriter, r *http.Request) *apiError {
	tok, e := f.auth(r, ScopeSatellitesRead, ScopeHost)
	if e != nil {
		return e
	}
	out := []Satellite{}
	for _, s := range f.sats {
		if f.mayUse(s, tok) {
			v := f.satelliteView(s, tok)
			if !hasScope(tok, ScopeHost) {
				// The owner list keeps its existing {id,name,endpoint,state} shape.
				v.OwnerEmail, v.Hosts = "", nil
			}
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	writeJSON(w, 200, map[string]any{"satellites": out})
	return nil
}

func (f *Fake) showSatellite(w http.ResponseWriter, r *http.Request, id string) *apiError {
	tok, e := f.auth(r, ScopeSatellitesRead, ScopeHost)
	if e != nil {
		return e
	}
	s := f.visibleSatellite(id, tok)
	if s == nil {
		return errf(404, "not_found", "satellite %s not found", id)
	}
	writeJSON(w, 200, map[string]any{"satellite": f.satelliteView(s, tok)})
	return nil
}

func (f *Fake) listAssignments(w http.ResponseWriter, r *http.Request) *apiError {
	tok, e := f.auth(r, ScopeSatellitesRead, ScopeHost)
	if e != nil {
		return e
	}
	sat := r.URL.Query().Get("satellite")
	out := []Assignment{}
	for _, a := range f.assignments {
		satOwner := ""
		if s := f.sats[a.SatelliteID]; s != nil {
			satOwner = s.sat.OwnerEmail
		}
		if (a.owner != tok.email && satOwner != tok.email) || (hasScope(tok, ScopeHost) && a.Host != tok.host) || (sat != "" && a.SatelliteID != sat) {
			continue
		}
		out = append(out, *a)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Host == out[j].Host {
			return out[i].SatelliteID < out[j].SatelliteID
		}
		return out[i].Host < out[j].Host
	})
	writeJSON(w, 200, map[string]any{"assignments": out})
	return nil
}

func (f *Fake) attach(w http.ResponseWriter, r *http.Request, id string) *apiError {
	tok, e := f.auth(r, ScopeHost)
	if e != nil {
		return e
	}
	if e := decode(r, &struct{}{}); e != nil {
		return e
	}
	s := f.visibleSatellite(id, tok)
	if s == nil {
		return errf(404, "not_found", "satellite %s not found", id)
	}
	if s.sat.State != "enabled" {
		return errf(409, "satellite_unavailable", "satellite %s is %s", id, s.sat.State)
	}
	// A new attach token supersedes unredeemed tokens for this pair only.
	for k, t := range f.tokens {
		if t.host == tok.host && t.satellite == id && hasScope(t, ScopeAttach) && t.used == "" {
			delete(f.tokens, k)
		}
	}
	now := f.now()
	at := f.nextID("atok")
	f.tokens[at] = &token{email: tok.email, host: tok.host, satellite: id, scopes: []string{ScopeAttach}, expires: now.Add(AttachTokenTTL)}
	if a := f.assignments[assignmentKey{tok.host, id}]; a == nil {
		f.assignments[assignmentKey{tok.host, id}] = &Assignment{Host: tok.host, SatelliteID: id, State: "pending", AssignedAt: now, owner: tok.email}
	}
	writeJSON(w, 201, map[string]any{
		"attach_token": at,
		"expires_at":   now.Add(AttachTokenTTL),
		"satellite":    map[string]string{"id": s.sat.ID, "name": s.sat.Name, "endpoint": s.sat.Endpoint},
		"host":         tok.host,
	})
	return nil
}

func (f *Fake) detach(w http.ResponseWriter, r *http.Request, id string) *apiError {
	tok, e := f.auth(r, ScopeHost)
	if e != nil {
		return e
	}
	f.dropAttachment(tok.host, id)
	w.WriteHeader(204)
	return nil
}

// --- satellite --------------------------------------------------------------

// createToken models only the public attenuated mint endpoint.
func (f *Fake) createToken(w http.ResponseWriter, r *http.Request) *apiError {
	caller, e := f.auth(r)
	if e != nil {
		return e
	}
	var body struct {
		Name   string   `json:"name"`
		Scopes []string `json:"scopes"`
		TTL    string   `json:"ttl"`
		grantRequest
	}
	if e := decode(r, &body); e != nil {
		return e
	}
	if body.Grant != "" {
		if body.Name != "" || len(body.Scopes) != 0 || body.TTL != "" {
			return errf(400, "bad_request", "ordinary mint fields are separate from grants")
		}
		return f.profileGrant(w, caller, body.grantRequest)
	}
	if body.Scope != "" || body.ID != "" || body.Digest != "" || body.Decision != "" {
		return errf(400, "bad_request", "grant operation required")
	}
	if !regexp.MustCompile(`^[a-z0-9._-]{1,64}$`).MatchString(body.Name) || len(body.Scopes) == 0 {
		return errf(400, "bad_request", "name and scopes required")
	}
	parts := regexp.MustCompile(`^([0-9]+)(h|d)$`).FindStringSubmatch(body.TTL)
	if parts == nil {
		return errf(400, "invalid_ttl", "ttl must be 1h to 365d")
	}
	n, err := strconv.Atoi(parts[1])
	if err != nil || n < 1 || n > 365*24 {
		return errf(400, "invalid_ttl", "ttl must be 1h to 365d")
	}
	ttl := time.Duration(n) * time.Hour
	if parts[2] == "d" {
		ttl *= 24
	}
	if ttl > 365*24*time.Hour {
		return errf(400, "invalid_ttl", "ttl must be 1h to 365d")
	}
	for _, scope := range body.Scopes {
		if strings.HasSuffix(scope, ":admin") || !hasScope(caller, scope) {
			return errf(403, "insufficient_scope", "scope %s is not held by the calling token", scope)
		}
	}
	value := f.nextID("tok")
	expires := f.now().Add(ttl)
	f.tokens[value] = &token{email: caller.email, scopes: append([]string(nil), body.Scopes...), expires: expires}
	writeJSON(w, http.StatusCreated, map[string]any{
		"id": f.nextID("tid"), "name": body.Name, "scopes": body.Scopes,
		"token": value, "expires_at": expires,
	})
	return nil
}

func (f *Fake) serveSatellite(s *satServer, w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var e *apiError
	switch {
	case r.URL.Path == "/api/v1/tokens/exchange" && r.Method == http.MethodPost:
		e = f.exchangeToken(s, w, r)
	case r.URL.Path == "/api/v1/hosts/attach" && r.Method == http.MethodPost:
		e = f.redeemAttach(s, w, r)
	case r.URL.Path == "/api/v1/hosts/self" && r.Method == http.MethodDelete:
		e = f.leaveSatellite(s, w, r)
	default:
		e = errf(404, "not_found", "no route %s %s", r.Method, r.URL.Path)
	}
	if e != nil {
		writeErr(w, e)
	}
}

func (f *Fake) exchangeToken(s *satServer, w http.ResponseWriter, r *http.Request) *apiError {
	tok, e := f.auth(r, ScopeSatellitesDelegate)
	if e != nil {
		return e
	}
	if tok.host != "" || tok.satellite != "" {
		return errf(403, "exchange_refused", "only an account token may be exchanged")
	}
	if s.sat.State != "enabled" {
		return errf(409, "satellite_unavailable", "satellite %s is %s", s.sat.ID, s.sat.State)
	}
	if tok.email != s.sat.OwnerEmail {
		admitted := false
		for _, rule := range f.admitRules[s.sat.ID] {
			if f.ruleMatches(rule.Circles, rule.Groups, rule.Emails, s.sat.OwnerEmail, tok.email) {
				admitted = true
				break
			}
		}
		if !admitted || !s.loginGrants[tok.email] {
			return errf(403, "exchange_refused", "delegation refused")
		}
	}
	var body struct {
		Scopes []string `json:"scopes"`
		TTL    string   `json:"ttl"`
	}
	if e := decode(r, &body); e != nil {
		return e
	}
	if len(body.Scopes) == 0 {
		return errf(400, "bad_request", "scopes required")
	}
	for _, sc := range body.Scopes {
		if !hasScope(tok, sc) {
			return errf(403, "insufficient_scope", "scope escalation refused")
		}
		switch sc {
		case ScopeHostProxy, "ssh:read":
		case ScopeHostInviteMint, "hosts:read", ScopeHostsWrite:
			if tok.email != s.sat.OwnerEmail {
				return errf(403, "insufficient_scope", "scope %q is owner-only on this satellite", sc)
			}
		default:
			return errf(403, "insufficient_scope", "scope %q is not exchangeable", sc)
		}
	}
	ttl := ExchangeDefaultTTL
	if rawTTL := strings.TrimSpace(body.TTL); rawTTL != "" {
		d, err := time.ParseDuration(rawTTL)
		if err != nil || d <= 0 || d > ExchangeMaxTTL {
			return errf(400, "invalid_ttl", "ttl must be > 0 and <= 1h")
		}
		ttl = d
	}
	now := f.now()
	exp := now.Add(ttl)
	if !tok.expires.IsZero() && tok.expires.Before(exp) {
		exp = tok.expires
	}
	xtok := f.nextID("xtok")
	scopes := append([]string(nil), body.Scopes...)
	f.tokens[xtok] = &token{
		email:     tok.email,
		satellite: s.sat.ID,
		scopes:    scopes,
		expires:   exp,
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"token":      xtok,
		"token_id":   f.nextID("tid"),
		"scopes":     scopes,
		"expires_at": exp,
	})
	return nil
}

func (f *Fake) serveSatelliteApp(s *satServer, w http.ResponseWriter, r *http.Request) {
	if f.servePublicProfileMount(w, r) {
		return
	}
	trimmed := strings.TrimPrefix(r.URL.Path, "/matrix/h/")
	host, afterHost, ok := strings.Cut(trimmed, "/")
	if !ok || host == "" || !strings.HasPrefix(afterHost, "app/") {
		writeErr(w, errf(404, "not_found", "no route %s %s", r.Method, r.URL.Path))
		return
	}
	afterApp := strings.TrimPrefix(afterHost, "app/")
	app, rest, hasRest := strings.Cut(afterApp, "/")
	if app == "" {
		writeErr(w, errf(404, "not_found", "no route %s %s", r.Method, r.URL.Path))
		return
	}

	f.mu.Lock()
	tok, e := f.auth(r, ScopeHostProxy)
	if e != nil {
		f.mu.Unlock()
		writeErr(w, e)
		return
	}
	if tok.satellite != s.sat.ID {
		f.mu.Unlock()
		writeErr(w, errf(401, "unauthorized", "token was not issued by this satellite"))
		return
	}
	if s.sat.State != "enabled" {
		f.mu.Unlock()
		writeErr(w, errf(409, "satellite_unavailable", "satellite %s is %s", s.sat.ID, s.sat.State))
		return
	}
	if f.hosts[host] == nil {
		f.mu.Unlock()
		writeErr(w, errf(404, "not_found", "host %s not found", host))
		return
	}
	if !f.canReachLocked(tok.email, host, app) {
		f.mu.Unlock()
		writeErr(w, errf(403, "not_shared", "app %s on host %s is not shared with you", app, host))
		return
	}
	h := s.apps[host+"\x00"+app]
	email := tok.email
	f.mu.Unlock()

	if h == nil {
		writeErr(w, errf(404, "not_found", "app %s is not mounted on host %s", app, host))
		return
	}
	req := r.Clone(r.Context())
	prefix := "/matrix/h/" + host + "/app/" + app
	if hasRest {
		req.URL.Path = "/" + rest
	} else {
		req.URL.Path = "/"
	}
	req.URL.RawPath = ""
	req.RequestURI = ""
	req.Header.Del("Authorization")
	req.Header.Set("X-Periscope-User", email)
	req.Header.Set("X-Forwarded-Prefix", prefix)
	h.ServeHTTP(w, req)
}

func (f *Fake) redeemAttach(s *satServer, w http.ResponseWriter, r *http.Request) *apiError {
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	r.Body = io.NopCloser(bytes.NewReader(raw))
	h, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	tok := f.tokens[h]
	if tok == nil || !hasScope(tok, ScopeAttach) || tok.satellite != s.sat.ID {
		return errf(401, "invalid_attach_token", "attach token is not valid for this satellite")
	}
	if !f.now().Before(tok.expires) {
		return errf(410, "attach_token_expired", "attach token expired")
	}
	var body struct {
		Host     string `json:"host"`
		Hostname string `json:"hostname"`
		OS       string `json:"os"`
		Arch     string `json:"arch"`
	}
	if e := decode(r, &body); e != nil {
		return e
	}
	sum := fmt.Sprintf("%x", sha256.Sum256(raw))
	if tok.used != "" {
		if tok.used != sum || s.hosts[tok.host] == nil {
			return errf(401, "attach_token_used", "attach token already redeemed")
		}
		writeJSON(w, 200, map[string]any{"host": s.hosts[tok.host], "token": s.token[tok.host], "scopes": []string{ScopeSatelliteHost}, "satellite_id": s.sat.ID, "registration": s.registration(tok.host, s.token[tok.host])})
		return nil
	}
	if body.Host != tok.host {
		return errf(422, "host_mismatch", "attach token was issued to host %q", tok.host)
	}
	now := f.now()
	// Re-attach refreshes the satellite host token.
	if old := s.token[tok.host]; old != "" {
		delete(f.tokens, old)
	}
	rec := &SatelliteHost{Host: body.Host, Hostname: body.Hostname, OS: body.OS, Arch: body.Arch, AttachedAt: now}
	st := f.nextID("stok")
	f.tokens[st] = &token{email: tok.email, host: tok.host, satellite: s.sat.ID, scopes: []string{ScopeSatelliteHost}}
	s.hosts[tok.host], s.token[tok.host] = rec, st
	tok.used = sum
	if a := f.assignments[assignmentKey{tok.host, s.sat.ID}]; a != nil {
		a.State, a.AttachedAt = "attached", &now
	}
	writeJSON(w, 201, map[string]any{"host": rec, "token": st, "scopes": []string{ScopeSatelliteHost}, "satellite_id": s.sat.ID, "registration": s.registration(tok.host, st)})
	return nil
}

func (f *Fake) leaveSatellite(s *satServer, w http.ResponseWriter, r *http.Request) *apiError {
	tok, e := f.auth(r, ScopeSatelliteHost)
	if e != nil {
		return e
	}
	if tok.satellite != s.sat.ID {
		return errf(401, "unauthorized", "token is not for this satellite")
	}
	f.dropAttachment(tok.host, s.sat.ID)
	w.WriteHeader(204)
	return nil
}

// PairHost pairs a fixture machine over the public invitation and pairing wire.
func (f *Fake) PairHost(t testing.TB, ownerToken, host string) string {
	t.Helper()
	post := func(path, credential string, body any, out any) {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPost, f.URL()+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if credential != "" {
			req.Header.Set("Authorization", "Bearer "+credential)
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := f.Master.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusCreated {
			t.Fatalf("%s returned HTTP %d", path, res.StatusCode)
		}
		if err := json.NewDecoder(res.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
	var invite struct{ Code string }
	post("/api/v1/hosts/invites", ownerToken, nil, &invite)
	var paired struct{ Token string }
	post("/api/v1/hosts/pair", "", map[string]string{"code": invite.Code, "host": host}, &paired)
	return paired.Token
}

// EnableChatBuffer makes the fake serve the circle chat delivery buffer,
// store link, rooms and history routes. Off by default, like a hub released
// before the buffer, so callers keep exercising the direct store path.
func (f *Fake) EnableChatBuffer() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.chatBufferOn = true
}

func (f *Fake) chatBufferEnabled() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.chatBufferOn
}
