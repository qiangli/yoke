package fleet

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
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
	Pack      *DirectoryPack `json:"pack,omitempty"`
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
	return readDirectoryObject(ctx, route, dest, limit, false)
}

func readDirectoryObject(ctx context.Context, route string, dest any, limit int64, external bool) error {
	u, err := url.Parse(route)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, route, nil)
	if err != nil {
		return err
	}
	loopbackHTTP := u.Scheme == "http"
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if !loopbackHTTP && !external {
				return dialer.DialContext(ctx, network, addr)
			}
			h, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			if !loopbackHTTP {
				ips, err := net.DefaultResolver.LookupIPAddr(ctx, h)
				if err != nil {
					return nil, err
				}
				for _, addr := range ips {
					ip := addr.IP
					if ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() {
						return dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
					}
				}
				return nil, errors.New("use a public data pack host")
			}
			if parsed := net.ParseIP(h); parsed != nil {
				if !parsed.IsLoopback() {
					return nil, fmt.Errorf("non-loopback dial address %q refused for HTTP directory", addr)
				}
				return dialer.DialContext(ctx, network, net.JoinHostPort(parsed.String(), port))
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, h)
			if err != nil {
				return nil, err
			}
			for _, ip := range ips {
				if ip.IP != nil && ip.IP.IsLoopback() {
					return dialer.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
				}
			}
			return nil, fmt.Errorf("non-loopback dial address %q refused for HTTP directory", addr)
		},
	}
	defer transport.CloseIdleConnections()
	client := http.Client{
		Timeout:   time.Minute,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusGone && !external {
		return errors.New("listing removed (410 Gone); your installed copy and records are unchanged")
	}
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
	if out, ok := dest.(*[]byte); ok {
		*out = raw
		return nil
	}
	return json.Unmarshal(raw, dest)
}

type directoryKeyLookup func(base, person string) (ed25519.PublicKey, error)

// A trusted contact card is provisioned only with the reader's consent after
// independent pretrusted issuer verification. Product confirmations record
// Issuer so deleting or swapping directory-issuer.json fails closed at contact
// and install time. Never import search results or the hub's contact cache here.
type directoryContact struct {
	Directory string            `json:"directory"`
	Person    string            `json:"person"`
	Key       ed25519.PublicKey `json:"directory_key"` // base64 Ed25519 public key
	Issuer    string            `json:"issuer,omitempty"`
}

func loadTrustedDirectoryContact(base, person string) (directoryContact, error) {
	var empty directoryContact
	root := configHome()
	if !filepath.IsAbs(root) {
		return empty, errors.New("cannot locate trusted cards: set XDG_CONFIG_HOME to an absolute private config directory")
	}
	path := filepath.Join(root, "bashy", "trusted-directory-contacts.json")
	refuse := func(reason string) (directoryContact, error) {
		return empty, fmt.Errorf("%s for %q at %q; independently confirm the publisher with bashy directory confirm --person %s (trust store: %s)", reason, person, base, person, path)
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return refuse("missing trusted card key")
	}
	if err != nil {
		return empty, fmt.Errorf("restore read access to trusted contact cards: %w", err)
	}
	var contacts []directoryContact
	if json.Unmarshal(raw, &contacts) != nil {
		return refuse("invalid trusted contact file")
	}
	var found *directoryContact
	for i := range contacts {
		c := contacts[i]
		if c.Directory != base || c.Person != person {
			continue
		}
		if found != nil || len(c.Key) != ed25519.PublicKeySize {
			return refuse("duplicate or invalid trusted card key")
		}
		found = &c
	}
	if found == nil {
		return refuse("missing trusted card key")
	}
	return *found, nil
}

func trustedDirectoryKey(base, person string) (ed25519.PublicKey, error) {
	c, err := loadTrustedDirectoryContact(base, person)
	if err != nil {
		return nil, err
	}
	return c.Key, nil
}

// VerifyDirectoryContact gates contact from a listing. The caller supplies
// the intended directory and recipient and must stop on any error.
func VerifyDirectoryContact(base, person string, listing card.SignedListing) error {
	if listing.Person != person {
		return errors.New("directory recipient differs from listing; select the intended member's listing")
	}
	c, err := loadTrustedDirectoryContact(base, listing.Person)
	if err != nil {
		return err
	}
	key, err := verifyDirectoryListing(base, listing, func(string, string) (ed25519.PublicKey, error) {
		return c.Key, nil
	})
	if err != nil {
		return err
	}
	if c.Issuer != "" || hasDirectoryIssuerConfig() {
		if err := recheckActiveEnrollment(context.Background(), base, person, key, c.Issuer); err != nil {
			return err
		}
	}
	return nil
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
		return nil, fmt.Errorf("directory signing key does not match trusted card for %q at %q; verify the publisher's current enrollment with bashy directory confirm --person %s before retrying", listing.Person, base, listing.Person)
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
	expectedIssuer := ""
	if c, cerr := loadTrustedDirectoryContact(base, listing.Person); cerr == nil {
		expectedIssuer = c.Issuer
	}
	key, err := verifyDirectoryListing(base, listing, lookup)
	if err != nil {
		return empty, err
	}
	if expectedIssuer != "" || hasDirectoryIssuerConfig() {
		if err := recheckActiveEnrollment(ctx, base, listing.Person, key, expectedIssuer); err != nil {
			return empty, err
		}
	}
	var release DirectoryRelease
	if err := readDirectoryJSON(ctx, source+"/release", &release, maxSnapshotResponse); err != nil {
		return empty, err
	}
	data, err := release.payload()
	if err != nil || release.Source != source || !ed25519.Verify(key, data, release.Signature) {
		return empty, errors.New("invalid directory release signature")
	}
	if err := release.loadPack(ctx); err != nil {
		return empty, fmt.Errorf("signed data pack: %w; check the listing with bashy directory search", err)
	}
	return release.Snapshot, nil
}
