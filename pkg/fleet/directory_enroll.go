package fleet

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/qiangli/yoke/pkg/social/card"
)

// DirectoryIssuerConfig stores the pretrusted independent authority URL and
// Ed25519 root public key. It never stores publisher keys.
type DirectoryIssuerConfig struct {
	URL       string            `json:"url"`
	PublicKey ed25519.PublicKey `json:"public_key"`
}

func directoryIssuerConfigPath() (string, error) {
	root := configHome()
	if !filepath.IsAbs(root) {
		return "", errors.New("cannot locate directory issuer config: set XDG_CONFIG_HOME to an absolute private config directory")
	}
	return filepath.Join(root, "bashy", "directory-issuer.json"), nil
}

func trustedDirectoryContactsPath() (string, error) {
	root := configHome()
	if !filepath.IsAbs(root) {
		return "", errors.New("cannot locate trusted cards: set XDG_CONFIG_HOME to an absolute private config directory")
	}
	return filepath.Join(root, "bashy", "trusted-directory-contacts.json"), nil
}

func writePrivateJSON(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return err
	}
	return nil
}

// SaveDirectoryIssuer configures the pretrusted independent authority root key
// and URL in the caller's private config.
func SaveDirectoryIssuer(issuerURL string, pub ed25519.PublicKey) error {
	cleanURL, ok := card.ValidDirectoryOrigin(issuerURL)
	if !ok {
		return errors.New("invalid pretrusted directory issuer URL; pass an HTTPS origin (or loopback HTTP stand-in) to bashy directory issuer set --url URL --public-key KEY")
	}
	if len(pub) != ed25519.PublicKeySize || bytes.Equal(pub, make([]byte, ed25519.PublicKeySize)) {
		return errors.New("invalid pretrusted directory issuer Ed25519 public key; pass a 32-byte base64 key to bashy directory issuer set --url URL --public-key KEY")
	}
	path, err := directoryIssuerConfigPath()
	if err != nil {
		return err
	}
	return writePrivateJSON(path, DirectoryIssuerConfig{
		URL:       cleanURL,
		PublicKey: append(ed25519.PublicKey(nil), pub...),
	})
}

func hasDirectoryIssuerConfig() bool {
	path, err := directoryIssuerConfigPath()
	if err != nil {
		return false
	}
	_, err = os.Stat(path)
	return err == nil
}

// LoadDirectoryIssuer reads and validates the pretrusted independent directory
// authority from the caller's private config.
func LoadDirectoryIssuer() (string, ed25519.PublicKey, error) {
	path, err := directoryIssuerConfigPath()
	if err != nil {
		return "", nil, err
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil, errors.New("no pretrusted directory issuer configured; configure one with bashy directory issuer set --url <issuer-url> --public-key <base64-ed25519-key>")
	}
	if err != nil {
		return "", nil, fmt.Errorf("read directory issuer config: %w", err)
	}
	var cfg DirectoryIssuerConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return "", nil, errors.New("invalid directory issuer config; reconfigure with bashy directory issuer set --url <issuer-url> --public-key <base64-ed25519-key>")
	}
	cleanURL, ok := card.ValidDirectoryOrigin(cfg.URL)
	if !ok || len(cfg.PublicKey) != ed25519.PublicKeySize || bytes.Equal(cfg.PublicKey, make([]byte, ed25519.PublicKeySize)) {
		return "", nil, errors.New("invalid directory issuer URL or public key in config; reconfigure with bashy directory issuer set --url <issuer-url> --public-key <base64-ed25519-key>")
	}
	return cleanURL, append(ed25519.PublicKey(nil), cfg.PublicKey...), nil
}

// recheckActiveEnrollment verifies at contact/invite/install time that the
// publisher's approved key remains active (unexpired, unrevoked, and unrotated)
// at the exact pretrusted independent authority under which it was confirmed.
func recheckActiveEnrollment(ctx context.Context, base, person string, approvedKey ed25519.PublicKey, expectedIssuer string) error {
	issuerURL, issuerPub, err := LoadDirectoryIssuer()
	if err != nil {
		return err
	}
	if expectedIssuer != "" && issuerURL != expectedIssuer {
		return fmt.Errorf("configured directory issuer %s does not match issuer %s recorded for %q at %q; re-confirm with bashy directory confirm --person %s",
			issuerURL, expectedIssuer, person, base, person)
	}
	enrollment, err := card.FetchDirectoryEnrollment(ctx, issuerURL, issuerPub, base, person)
	if err != nil {
		return err
	}
	if !bytes.Equal(enrollment.PublicKey, approvedKey) {
		return fmt.Errorf("directory signing key for %q at %q changed at pretrusted issuer %s (%s != approved %s); verify and approve the new key with bashy directory confirm --person %s",
			person, base, issuerURL, card.KeyFingerprint(enrollment.PublicKey), card.KeyFingerprint(approvedKey), person)
	}
	return nil
}

// SaveTrustedDirectoryContact persists an exact (directory, person, key, issuer)
// tuple after independent issuer verification and explicit human digest consent.
// Any prior entry for the same (directory, person) is replaced only on a fresh
// approved call.
func SaveTrustedDirectoryContact(base, person string, key ed25519.PublicKey) error {
	cleanBase, ok := card.ValidDirectoryOrigin(base)
	if !ok {
		return errors.New("invalid directory origin for trusted contact")
	}
	if !card.ValidPersonID(person) {
		return errors.New("invalid member profile ID for trusted contact")
	}
	if len(key) != ed25519.PublicKeySize || bytes.Equal(key, make([]byte, ed25519.PublicKeySize)) {
		return errors.New("invalid directory signing public key for trusted contact")
	}
	issuerURL, _, err := LoadDirectoryIssuer()
	if err != nil {
		return err
	}
	path, err := trustedDirectoryContactsPath()
	if err != nil {
		return err
	}
	var existing []directoryContact
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read trusted contact cards: %w", err)
	}
	if err == nil {
		if json.Unmarshal(raw, &existing) != nil {
			return fmt.Errorf("invalid trusted contact file %s; inspect and repair before writing", path)
		}
	}
	updated := make([]directoryContact, 0, len(existing)+1)
	for _, c := range existing {
		if c.Directory == cleanBase && c.Person == person {
			continue
		}
		if len(c.Key) != ed25519.PublicKeySize || c.Directory == "" || c.Person == "" {
			return fmt.Errorf("invalid existing entry in trusted contact file %s", path)
		}
		updated = append(updated, c)
	}
	updated = append(updated, directoryContact{
		Directory: cleanBase,
		Person:    person,
		Key:       append(ed25519.PublicKey(nil), key...),
		Issuer:    issuerURL,
	})
	sort.Slice(updated, func(i, j int) bool {
		if updated[i].Directory != updated[j].Directory {
			return updated[i].Directory < updated[j].Directory
		}
		return updated[i].Person < updated[j].Person
	})
	return writePrivateJSON(path, updated)
}

// VerifyDirectoryPublisherEnrollment fetches the publisher's listing from base
// and their signed key binding from the buyer's pretrusted independent issuer,
// verifying signatures, scope, freshness, non-revocation and exact key equality
// before returning the canonical consent digest. It never writes the trust file.
func VerifyDirectoryPublisherEnrollment(ctx context.Context, base, person string) (card.SignedListing, card.SignedEnrollment, string, error) {
	var emptyListing card.SignedListing
	var emptyEnrollment card.SignedEnrollment
	cleanBase, ok := card.ValidDirectoryOrigin(base)
	if !ok {
		return emptyListing, emptyEnrollment, "", errors.New("invalid directory origin; pair an account or supply an HTTPS/loopback --master URL")
	}
	if !card.ValidPersonID(person) {
		return emptyListing, emptyEnrollment, "", errors.New("invalid directory member profile ID; pass --person <profile-id>")
	}
	issuerURL, issuerPub, err := LoadDirectoryIssuer()
	if err != nil {
		return emptyListing, emptyEnrollment, "", err
	}
	listings, err := card.LookupDirectoryPerson(ctx, cleanBase, person)
	if err != nil {
		return emptyListing, emptyEnrollment, "", fmt.Errorf("lookup directory listing for %q at %s: %w", person, cleanBase, err)
	}
	if len(listings) == 0 {
		return emptyListing, emptyEnrollment, "", fmt.Errorf("directory %s has no published listing for %q; search first with bashy directory search <need>", cleanBase, person)
	}
	primary := listings[0]
	for _, l := range listings[1:] {
		if !bytes.Equal(l.PublicKey, primary.PublicKey) {
			return emptyListing, emptyEnrollment, "", fmt.Errorf("directory %s returned inconsistent signing keys across listings for %q; refuse until publisher reconciles listings", cleanBase, person)
		}
	}
	enrollment, err := card.FetchDirectoryEnrollment(ctx, issuerURL, issuerPub, cleanBase, person)
	if err != nil {
		return emptyListing, emptyEnrollment, "", err
	}
	if !bytes.Equal(enrollment.PublicKey, primary.PublicKey) {
		return emptyListing, emptyEnrollment, "", fmt.Errorf("directory listing signing key (%s) for %q at %s does not match pretrusted issuer %s (%s); refuse contact or install until the publisher re-enrolls with bashy directory enroll",
			card.KeyFingerprint(primary.PublicKey), person, cleanBase, issuerURL, card.KeyFingerprint(enrollment.PublicKey))
	}
	digest, err := enrollment.Digest()
	if err != nil {
		return emptyListing, emptyEnrollment, "", err
	}
	return primary, enrollment, digest, nil
}

// VerifyTrustedDirectoryPerson looks up person's listing on base, verifies its
// signature and public key against the buyer's previously approved trusted
// contact store, and rechecks active non-revocation and non-expiry at the
// pretrusted directory issuer. It never writes the trust store and fails closed.
func VerifyTrustedDirectoryPerson(ctx context.Context, base, person string) (card.SignedListing, error) {
	var empty card.SignedListing
	cleanBase, ok := card.ValidDirectoryOrigin(base)
	if !ok {
		return empty, errors.New("invalid directory origin; pair an account or supply an HTTPS/loopback directory URL")
	}
	if !card.ValidPersonID(person) {
		return empty, errors.New("invalid directory member profile ID")
	}
	c, err := loadTrustedDirectoryContact(cleanBase, person)
	if err != nil {
		return empty, err
	}
	if err := recheckActiveEnrollment(ctx, cleanBase, person, c.Key, c.Issuer); err != nil {
		return empty, err
	}
	listings, err := card.LookupDirectoryPerson(ctx, cleanBase, person)
	if err != nil {
		return empty, err
	}
	if len(listings) == 0 {
		return empty, fmt.Errorf("directory at %s has no listing for %q; search first with bashy directory search <need>", cleanBase, person)
	}
	for _, l := range listings {
		if err := VerifyDirectoryContact(cleanBase, person, l); err != nil {
			return empty, err
		}
	}
	return listings[0], nil
}
