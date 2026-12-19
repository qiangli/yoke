package card

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
)

const (
	DirectoryEnrollmentPath          = "/api/v1/enrollments"
	DirectoryEnrollmentChallengePath = "/api/v1/enrollments/challenge"
)

// ValidDirectoryOrigin normalizes an HTTPS origin or a loopback HTTP stand-in
// origin with no path, userinfo, query or fragment.
func ValidDirectoryOrigin(raw string) (string, bool) {
	clean := strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(clean)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	loopback := host == "localhost"
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		loopback = true
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && loopback) {
		return "", false
	}
	return u.Scheme + "://" + u.Host, true
}

// ValidPersonID checks that person is a safe single-segment member identifier.
func ValidPersonID(person string) bool {
	return person != "" && person != "." && person != ".." && len(person) <= 128 &&
		strings.TrimSpace(person) == person && !strings.ContainsAny(person, "/\\\x00\r\n\t ")
}

// KeyFingerprint returns a domain-separated SHA-256 fingerprint for an Ed25519
// public key so consent prompts and digests never rely on truncation.
func KeyFingerprint(pub []byte) string {
	h := sha256.New()
	h.Write([]byte("bashy-ed25519-pub-v1\x00"))
	h.Write(pub)
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// EnrollmentChallenge is a single-use proof-of-possession challenge issued by
// an independent directory authority.
type EnrollmentChallenge struct {
	Nonce     string    `json:"nonce"`
	ExpiresAt time.Time `json:"expires_at"`
}

// EnrollmentChallengeRequest asks the independent issuer for a single-use
// challenge bound to the exact directory origin, member profile and public key.
type EnrollmentChallengeRequest struct {
	Directory string `json:"directory"`
	Person    string `json:"person"`
	PublicKey []byte `json:"public_key"`
}

type enrollmentPoPClaims struct {
	Issuer    string `json:"issuer"`
	Directory string `json:"directory"`
	Person    string `json:"person"`
	PublicKey []byte `json:"public_key"`
	Nonce     string `json:"nonce"`
}

func popPayload(issuer, directory, person, nonce string, pub []byte) ([]byte, error) {
	cleanIssuer, ok := ValidDirectoryOrigin(issuer)
	if !ok {
		return nil, errors.New("invalid directory issuer origin")
	}
	cleanDir, ok := ValidDirectoryOrigin(directory)
	if !ok {
		return nil, errors.New("invalid directory origin")
	}
	if !ValidPersonID(person) {
		return nil, errors.New("invalid directory member ID")
	}
	if strings.TrimSpace(nonce) == "" {
		return nil, errors.New("missing enrollment challenge nonce")
	}
	if len(pub) != ed25519.PublicKeySize {
		return nil, errors.New("invalid directory signing public key")
	}
	raw, err := json.Marshal(enrollmentPoPClaims{
		Issuer:    cleanIssuer,
		Directory: cleanDir,
		Person:    person,
		PublicKey: pub,
		Nonce:     nonce,
	})
	if err != nil {
		return nil, err
	}
	return append([]byte("bashy-directory-pop-v1\x00"), raw...), nil
}

// SignEnrollmentPoP proves possession of the local directory signing private
// key for the exact issuer, directory origin, member ID and single-use nonce.
func SignEnrollmentPoP(priv ed25519.PrivateKey, issuer, directory, person, nonce string) ([]byte, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return nil, errors.New("invalid directory signing private key")
	}
	pub := priv.Public().(ed25519.PublicKey)
	msg, err := popPayload(issuer, directory, person, nonce, pub)
	if err != nil {
		return nil, err
	}
	return ed25519.Sign(priv, msg), nil
}

// VerifyEnrollmentPoP checks a publisher's proof-of-possession signature.
func VerifyEnrollmentPoP(pub ed25519.PublicKey, issuer, directory, person, nonce string, sig []byte) error {
	if len(sig) != ed25519.SignatureSize {
		return errors.New("invalid proof-of-possession signature length")
	}
	msg, err := popPayload(issuer, directory, person, nonce, pub)
	if err != nil {
		return err
	}
	if !ed25519.Verify(pub, msg, sig) {
		return errors.New("invalid proof-of-possession signature")
	}
	return nil
}

// EnrollmentRequest submits a proof-of-possession enrollment to the issuer.
type EnrollmentRequest struct {
	Directory    string `json:"directory"`
	Person       string `json:"person"`
	PublicKey    []byte `json:"public_key"`
	Nonce        string `json:"nonce"`
	PoPSignature []byte `json:"pop_signature"`
}

// DirectoryEnrollment is the independent authority's statement binding an exact
// directory origin and member profile ID to an Ed25519 directory signing key.
// Private member fields (such as email) are never included here.
type DirectoryEnrollment struct {
	Issuer    string    `json:"issuer"`
	Directory string    `json:"directory"`
	Person    string    `json:"person"`
	PublicKey []byte    `json:"public_key"`
	Serial    uint64    `json:"serial"`
	IssuedAt  time.Time `json:"issued_at"`
	ExpiresAt time.Time `json:"expires_at"`
	Revoked   bool      `json:"revoked,omitempty"`
}

// SignedEnrollment carries a DirectoryEnrollment signed by the pretrusted
// issuer's Ed25519 key. It carries no issuer public key of its own so a caller
// must supply its pretrusted authority key.
type SignedEnrollment struct {
	DirectoryEnrollment
	Signature []byte `json:"signature"`
}

// Payload returns the domain-separated signing payload for an issuer binding.
func (e DirectoryEnrollment) Payload() ([]byte, error) {
	cleanIssuer, ok := ValidDirectoryOrigin(e.Issuer)
	if !ok {
		return nil, errors.New("invalid issuer origin in enrollment")
	}
	cleanDir, ok := ValidDirectoryOrigin(e.Directory)
	if !ok {
		return nil, errors.New("invalid directory origin in enrollment")
	}
	if !ValidPersonID(e.Person) {
		return nil, errors.New("invalid member ID in enrollment")
	}
	if len(e.PublicKey) != ed25519.PublicKeySize {
		return nil, errors.New("invalid public key in enrollment")
	}
	if e.Serial == 0 {
		return nil, errors.New("invalid enrollment serial")
	}
	if e.IssuedAt.IsZero() || e.ExpiresAt.IsZero() || !e.ExpiresAt.After(e.IssuedAt) {
		return nil, errors.New("invalid enrollment validity window")
	}
	e.Issuer = cleanIssuer
	e.Directory = cleanDir
	e.IssuedAt = e.IssuedAt.UTC()
	e.ExpiresAt = e.ExpiresAt.UTC()
	raw, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	return append([]byte("bashy-directory-issuer-v1\x00"), raw...), nil
}

// Sign signs the enrollment statement with the independent issuer's key.
func (e DirectoryEnrollment) Sign(issuerPriv ed25519.PrivateKey) (SignedEnrollment, error) {
	if len(issuerPriv) != ed25519.PrivateKeySize {
		return SignedEnrollment{}, errors.New("invalid issuer signing key")
	}
	e.IssuedAt = e.IssuedAt.UTC()
	e.ExpiresAt = e.ExpiresAt.UTC()
	data, err := e.Payload()
	if err != nil {
		return SignedEnrollment{}, err
	}
	return SignedEnrollment{
		DirectoryEnrollment: e,
		Signature:           ed25519.Sign(issuerPriv, data),
	}, nil
}

// Digest computes a deterministic SHA-256 hex digest over the verified
// enrollment payload and issuer signature for binding human consent.
func (s SignedEnrollment) Digest() (string, error) {
	payload, err := s.DirectoryEnrollment.Payload()
	if err != nil {
		return "", err
	}
	if len(s.Signature) != ed25519.SignatureSize {
		return "", errors.New("invalid issuer signature length")
	}
	h := sha256.New()
	h.Write([]byte("bashy-directory-enrollment-digest-v1\x00"))
	h.Write(payload)
	h.Write([]byte{0})
	h.Write(s.Signature)
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// Verify checks the enrollment signature against the buyer's pretrusted issuer
// public key and enforces exact issuer, directory origin, member ID, active
// time window and non-revocation.
func (s SignedEnrollment) Verify(expectedIssuer string, issuerPub ed25519.PublicKey, expectedDirectory, expectedPerson string, now time.Time) error {
	if len(issuerPub) != ed25519.PublicKeySize {
		return errors.New("invalid pretrusted directory issuer public key; configure it with bashy directory issuer set")
	}
	cleanIssuer, ok := ValidDirectoryOrigin(expectedIssuer)
	if !ok {
		return errors.New("invalid pretrusted directory issuer URL; configure it with bashy directory issuer set")
	}
	cleanDir, ok := ValidDirectoryOrigin(expectedDirectory)
	if !ok {
		return errors.New("invalid directory origin")
	}
	if !ValidPersonID(expectedPerson) {
		return errors.New("invalid directory member ID")
	}
	payload, err := s.DirectoryEnrollment.Payload()
	if err != nil {
		return err
	}
	if len(s.Signature) != ed25519.SignatureSize || !ed25519.Verify(issuerPub, payload, s.Signature) {
		return fmt.Errorf("directory enrollment signature failed verification against pretrusted issuer %s", cleanIssuer)
	}
	gotIssuer, _ := ValidDirectoryOrigin(s.Issuer)
	gotDir, _ := ValidDirectoryOrigin(s.Directory)
	if gotIssuer != cleanIssuer || gotDir != cleanDir || s.Person != expectedPerson {
		return fmt.Errorf("directory enrollment scope mismatch: got (%s, %s, %s), want (%s, %s, %s)", gotIssuer, gotDir, s.Person, cleanIssuer, cleanDir, expectedPerson)
	}
	if s.Revoked {
		return fmt.Errorf("directory enrollment for %q at %q has been revoked by issuer %s; ask the publisher to re-enroll with bashy directory enroll", expectedPerson, cleanDir, cleanIssuer)
	}
	if now.IsZero() {
		now = time.Now()
	}
	if now.Add(30 * time.Second).Before(s.IssuedAt) {
		return fmt.Errorf("directory enrollment for %q at %q is not yet valid", expectedPerson, cleanDir)
	}
	if !now.Before(s.ExpiresAt) {
		return fmt.Errorf("directory enrollment for %q at %q expired at %s; ask the publisher to renew with bashy directory enroll", expectedPerson, cleanDir, s.ExpiresAt.UTC().Format(time.RFC3339))
	}
	if bytes.Equal(s.PublicKey, make([]byte, ed25519.PublicKeySize)) {
		return errors.New("directory enrollment carries an all-zero public key")
	}
	return nil
}
