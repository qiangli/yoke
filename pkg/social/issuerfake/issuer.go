// Package issuerfake provides an independent stand-in directory enrollment
// authority for sandbox and unit tests. It is completely separate from
// cloudboxfake: it holds its own Ed25519 root keypair, never calls or trusts a
// directory hub, never uses trust-on-first-use, and never exposes private
// member email addresses.
package issuerfake

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/social/card"
)

type publisherGrant struct {
	directory string
	person    string
}

type pendingChallenge struct {
	token     string
	directory string
	person    string
	publicKey []byte
	expiresAt time.Time
}

// Issuer is a stand-in independent pretrusted directory authority.
type Issuer struct {
	mu          sync.Mutex
	server      *httptest.Server
	pub         ed25519.PublicKey
	priv        ed25519.PrivateKey
	nowFn       func() time.Time
	ttl         time.Duration
	grants      map[string]publisherGrant
	challenges  map[string]pendingChallenge
	enrollments map[string]card.SignedEnrollment
	serials     map[string]uint64
}

// New starts a fresh independent stand-in directory authority.
func New(tb testing.TB) *Issuer {
	tb.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		tb.Fatal(err)
	}
	iss := &Issuer{
		pub:         pub,
		priv:        priv,
		nowFn:       time.Now,
		ttl:         24 * time.Hour,
		grants:      make(map[string]publisherGrant),
		challenges:  make(map[string]pendingChallenge),
		enrollments: make(map[string]card.SignedEnrollment),
		serials:     make(map[string]uint64),
	}
	iss.server = httptest.NewServer(http.HandlerFunc(iss.serveHTTP))
	tb.Cleanup(iss.server.Close)
	return iss
}

// URL returns the authority's base origin.
func (i *Issuer) URL() string { return i.server.URL }

// PublicKey returns the authority's pretrusted Ed25519 root public key.
func (i *Issuer) PublicKey() ed25519.PublicKey {
	return append(ed25519.PublicKey(nil), i.pub...)
}

// SetNow overrides the authority's clock for deterministic expiry tests.
func (i *Issuer) SetNow(fn func() time.Time) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.nowFn = fn
}

// SetTTL overrides the validity duration of newly issued enrollments.
func (i *Issuer) SetTTL(d time.Duration) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.ttl = d
}

// AuthorizePublisher explicitly registers that token is authorized to enroll
// signing keys for the exact directory origin and member profile ID.
func (i *Issuer) AuthorizePublisher(token, directoryOrigin, person string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	cleanDir, ok := card.ValidDirectoryOrigin(directoryOrigin)
	if !ok {
		cleanDir = strings.TrimRight(strings.TrimSpace(directoryOrigin), "/")
	}
	i.grants[token] = publisherGrant{directory: cleanDir, person: person}
}

// Revoke marks an existing enrollment for (directoryOrigin, person) as revoked
// and re-signs the revocation statement with the issuer's private key.
func (i *Issuer) Revoke(directoryOrigin, person string) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	cleanDir, ok := card.ValidDirectoryOrigin(directoryOrigin)
	if !ok {
		return false
	}
	key := cleanDir + "\x00" + person
	cur, exists := i.enrollments[key]
	if !exists {
		return false
	}
	i.serials[key]++
	stmt := cur.DirectoryEnrollment
	stmt.Serial = i.serials[key]
	stmt.Revoked = true
	signed, err := stmt.Sign(i.priv)
	if err != nil {
		return false
	}
	i.enrollments[key] = signed
	return true
}

func writeErr(w http.ResponseWriter, status int, code, msg, fix string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"code":  code,
		"error": msg,
		"fix":   fix,
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func bearer(r *http.Request) (string, bool) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	tok = strings.TrimSpace(tok)
	return tok, ok && tok != ""
}

func (i *Issuer) serveHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodPost && r.URL.Path == card.DirectoryEnrollmentChallengePath:
		i.handleChallenge(w, r)
	case r.Method == http.MethodPut && r.URL.Path == card.DirectoryEnrollmentPath:
		i.handleEnroll(w, r)
	case r.Method == http.MethodGet && r.URL.Path == card.DirectoryEnrollmentPath:
		i.handleGet(w, r)
	default:
		writeErr(w, http.StatusNotFound, "not_found", "unknown issuer route", "check the pretrusted issuer URL with bashy directory issuer show")
	}
}

func (i *Issuer) handleChallenge(w http.ResponseWriter, r *http.Request) {
	tok, ok := bearer(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized", "missing issuer bearer token", "supply BASHY_DIRECTORY_ISSUER_TOKEN and rerun bashy directory enroll")
		return
	}
	var req card.EnrollmentChallengeRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid challenge request", "rerun bashy directory enroll")
		return
	}
	cleanDir, ok := card.ValidDirectoryOrigin(req.Directory)
	if !ok || !card.ValidPersonID(req.Person) || len(req.PublicKey) != ed25519.PublicKeySize {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid directory origin, member ID or public key", "verify paired directory account with bashy profile show --json")
		return
	}

	i.mu.Lock()
	defer i.mu.Unlock()
	grant, authorized := i.grants[tok]
	if !authorized || grant.directory != cleanDir || grant.person != req.Person {
		writeErr(w, http.StatusForbidden, "forbidden", "issuer token is not authorized for this directory origin and member profile", "authenticate as the profile owner at the directory issuer before enrolling")
		return
	}
	var rawNonce [16]byte
	if _, err := rand.Read(rawNonce[:]); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "failed to mint challenge", "retry bashy directory enroll")
		return
	}
	nonce := hex.EncodeToString(rawNonce[:])
	now := i.nowFn().UTC()
	exp := now.Add(5 * time.Minute)
	i.challenges[nonce] = pendingChallenge{
		token:     tok,
		directory: cleanDir,
		person:    req.Person,
		publicKey: append([]byte(nil), req.PublicKey...),
		expiresAt: exp,
	}
	writeJSON(w, http.StatusOK, card.EnrollmentChallenge{Nonce: nonce, ExpiresAt: exp})
}

func (i *Issuer) handleEnroll(w http.ResponseWriter, r *http.Request) {
	tok, ok := bearer(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized", "missing issuer bearer token", "supply BASHY_DIRECTORY_ISSUER_TOKEN and rerun bashy directory enroll")
		return
	}
	var req card.EnrollmentRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid enrollment payload", "rerun bashy directory enroll")
		return
	}
	cleanDir, ok := card.ValidDirectoryOrigin(req.Directory)
	if !ok || !card.ValidPersonID(req.Person) || len(req.PublicKey) != ed25519.PublicKeySize {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid directory origin, member ID or public key", "verify paired directory account with bashy profile show --json")
		return
	}

	i.mu.Lock()
	defer i.mu.Unlock()
	grant, authorized := i.grants[tok]
	if !authorized || grant.directory != cleanDir || grant.person != req.Person {
		writeErr(w, http.StatusForbidden, "forbidden", "issuer token is not authorized for this directory origin and member profile", "authenticate as the profile owner at the directory issuer before enrolling")
		return
	}
	ch, exists := i.challenges[req.Nonce]
	delete(i.challenges, req.Nonce)
	now := i.nowFn().UTC()
	if !exists || ch.token != tok || ch.directory != cleanDir || ch.person != req.Person || !bytes.Equal(ch.publicKey, req.PublicKey) || !now.Before(ch.expiresAt) {
		writeErr(w, http.StatusForbidden, "invalid_challenge", "enrollment challenge is missing, expired or mismatched", "request a fresh challenge with bashy directory enroll")
		return
	}
	if err := card.VerifyEnrollmentPoP(req.PublicKey, i.server.URL, cleanDir, req.Person, req.Nonce, req.PoPSignature); err != nil {
		writeErr(w, http.StatusForbidden, "invalid_pop", "proof-of-possession signature failed verification", "ensure the local directory signing key matches and rerun bashy directory enroll")
		return
	}
	slot := cleanDir + "\x00" + req.Person
	i.serials[slot]++
	stmt := card.DirectoryEnrollment{
		Issuer:    i.server.URL,
		Directory: cleanDir,
		Person:    req.Person,
		PublicKey: append([]byte(nil), req.PublicKey...),
		Serial:    i.serials[slot],
		IssuedAt:  now,
		ExpiresAt: now.Add(i.ttl),
	}
	signed, err := stmt.Sign(i.priv)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error(), "retry bashy directory enroll")
		return
	}
	i.enrollments[slot] = signed
	writeJSON(w, http.StatusOK, signed)
}

func (i *Issuer) handleGet(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		writeErr(w, http.StatusBadRequest, "unexpected_credentials", "enrollment lookup must not transmit caller credentials", "remove Authorization header on GET /api/v1/enrollments")
		return
	}
	cleanDir, ok := card.ValidDirectoryOrigin(r.URL.Query().Get("directory"))
	person := strings.TrimSpace(r.URL.Query().Get("person"))
	if !ok || !card.ValidPersonID(person) {
		writeErr(w, http.StatusBadRequest, "bad_request", "valid directory origin and person query parameters are required", "pass ?directory=<origin>&person=<id>")
		return
	}
	i.mu.Lock()
	signed, exists := i.enrollments[cleanDir+"\x00"+person]
	i.mu.Unlock()
	if !exists {
		writeErr(w, http.StatusNotFound, "not_enrolled", "publisher has no enrolled directory signing key at this authority", "ask the publisher to run bashy directory enroll")
		return
	}
	writeJSON(w, http.StatusOK, signed)
}
