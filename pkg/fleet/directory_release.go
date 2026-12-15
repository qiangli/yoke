package fleet

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/social/card"
)

// DirectoryRelease binds the immutable source tree to the exact signed
// listing route. The release cannot supply its own verification key.
type DirectoryRelease struct {
	Source    string         `json:"source"`
	Snapshot  ShapedSnapshot `json:"snapshot"`
	Signature []byte         `json:"signature"`
}

func (r DirectoryRelease) payload() ([]byte, error) {
	r.Signature = nil
	raw, err := json.Marshal(r)
	return append([]byte("bashy-directory-release-v1\x00"), raw...), err
}

func (r DirectoryRelease) Sign(key ed25519.PrivateKey) (DirectoryRelease, error) {
	data, err := r.payload()
	if err != nil {
		return r, err
	}
	r.Signature = ed25519.Sign(key, data)
	return r, nil
}

func directoryRoute(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || !strings.HasPrefix(u.Path, card.DirectoryPath+"/") {
		return "", false
	}
	return u.Scheme + "://" + u.Host, true
}

func readDirectoryJSON(ctx context.Context, route string, dest any, limit int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, route, nil)
	if err != nil {
		return err
	}
	client := http.Client{Timeout: time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("directory fetch: %s", resp.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return err
	}
	if int64(len(raw)) > limit {
		return errors.New("directory response too large")
	}
	return json.Unmarshal(raw, dest)
}

type directoryKeyLookup func(base, person string) (ed25519.PublicKey, error)

// A trusted contact card is provisioned only with the reader's consent.
// The reader's agent obtains the publisher's directory signing public key
// directly over an independently authenticated channel, confirms the exact
// directory and profile with the publisher, then stores the approved tuple
// in the reader's private config. Never import search results or the hub's
// contact cache here. Key changes require a new independent confirmation.
type directoryContact struct {
	Directory string            `json:"directory"`
	Person    string            `json:"person"`
	Key       ed25519.PublicKey `json:"directory_key"` // base64 Ed25519 public key
}

func trustedDirectoryKey(base, person string) (ed25519.PublicKey, error) {
	root := configHome()
	if !filepath.IsAbs(root) {
		return nil, errors.New("cannot locate trusted cards: set XDG_CONFIG_HOME to an absolute private config directory")
	}
	path := filepath.Join(root, "bashy", "trusted-directory-contacts.json")
	refuse := func(reason string) (ed25519.PublicKey, error) {
		return nil, fmt.Errorf("%s for %q at %q; independently confirm the publisher's contact card and provision one approved entry in %s (JSON array of directory, person and base64 directory_key)", reason, person, base, path)
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return refuse("missing trusted card key")
	}
	if err != nil {
		return nil, fmt.Errorf("restore read access to trusted contact cards: %w", err)
	}
	var contacts []directoryContact
	if json.Unmarshal(raw, &contacts) != nil {
		return refuse("invalid trusted contact file")
	}
	var key ed25519.PublicKey
	for _, c := range contacts {
		if c.Directory != base || c.Person != person {
			continue
		}
		if key != nil || len(c.Key) != ed25519.PublicKeySize {
			return refuse("duplicate or invalid trusted card key")
		}
		key = c.Key
	}
	if key == nil {
		return refuse("missing trusted card key")
	}
	return key, nil
}

// VerifyDirectoryContact gates contact from a listing. The caller supplies
// the intended directory and recipient and must stop on any error.
func VerifyDirectoryContact(base, person string, listing card.SignedListing) error {
	if listing.Person != person {
		return errors.New("directory recipient differs from listing; select the intended member's listing")
	}
	_, err := verifyDirectoryListing(base, listing, trustedDirectoryKey)
	return err
}

func verifyDirectoryListing(base string, listing card.SignedListing, lookup directoryKeyLookup) (ed25519.PublicKey, error) {
	if err := listing.Verify(base); err != nil {
		return nil, fmt.Errorf("%w; obtain a valid signed listing from the publisher", err)
	}
	key, err := lookup(base, listing.Person)
	if err != nil {
		return nil, err
	}
	if len(key) != ed25519.PublicKeySize || !bytes.Equal(key, listing.PublicKey) {
		return nil, fmt.Errorf("directory signing key does not match trusted card for %q at %q; independently verify the publisher's current card before retrying", listing.Person, base)
	}
	return key, nil
}

func fetchDirectorySnapshot(ctx context.Context, source, base string, lookup directoryKeyLookup) (ShapedSnapshot, error) {
	var empty ShapedSnapshot
	origin, ok := directoryRoute(source)
	u, err := url.Parse(source)
	if !ok || err != nil || origin != base || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && !(u.Scheme == "http" && isLoopbackHost(u.Hostname()))) {
		return empty, errors.New("use the signed listing from your paired directory")
	}
	var listing card.SignedListing
	if err := readDirectoryJSON(ctx, source, &listing, 1<<20); err != nil {
		return empty, err
	}
	if listing.Source != source {
		return empty, errors.New("directory listing source differs from request; confirm the exact app link with the publisher")
	}
	key, err := verifyDirectoryListing(base, listing, lookup)
	if err != nil {
		return empty, err
	}
	var release DirectoryRelease
	if err := readDirectoryJSON(ctx, source+"/release", &release, maxSnapshotResponse); err != nil {
		return empty, err
	}
	data, err := release.payload()
	if err != nil || release.Source != source || !ed25519.Verify(key, data, release.Signature) {
		return empty, errors.New("invalid directory release signature")
	}
	return release.Snapshot, nil
}
