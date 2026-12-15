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

// Sprint 886 supplies the independent contact card or signed index.
// Never use a key obtained from the listing relay as a trust anchor.
func trustedDirectoryKey(base, person string) (ed25519.PublicKey, error) {
	return nil, fmt.Errorf("missing trusted card key for %q; obtain the publisher's contact card independently before installing", person)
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
	if listing.Source != source || listing.Verify(base) != nil {
		return empty, errors.New("invalid signed directory listing")
	}
	key, err := lookup(base, listing.Person)
	if err != nil {
		return empty, err
	}
	if len(key) != ed25519.PublicKeySize || !bytes.Equal(key, listing.PublicKey) {
		return empty, errors.New("directory signing key does not match; verify the publisher's contact card independently before installing")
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
