package card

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
	"strings"
	"time"
)

const (
	maxEnrollmentBody = 64 << 10
	maxLookupBody     = 1 << 20
)

func originHTTPClient(origin string) (*http.Client, func(), error) {
	u, err := url.Parse(origin)
	if err != nil {
		return nil, nil, err
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	loopback := host == "localhost"
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		loopback = true
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if !loopback {
				return dialer.DialContext(ctx, network, addr)
			}
			h, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			if parsed := net.ParseIP(h); parsed != nil {
				if !parsed.IsLoopback() {
					return nil, fmt.Errorf("non-loopback dial address %q refused for loopback endpoint", addr)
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
			return nil, fmt.Errorf("non-loopback dial address %q refused for loopback endpoint", addr)
		},
	}
	client := &http.Client{
		Timeout:   30 * time.Second,
		Transport: transport,
		CheckRedirect: func(redirectReq *http.Request, _ []*http.Request) error {
			return fmt.Errorf("redirect to %q refused", redirectReq.URL.Redacted())
		},
	}
	return client, transport.CloseIdleConnections, nil
}

func doOriginJSON(ctx context.Context, origin, method, path, bearerToken string, limit int64, reqBody, respDest any) error {
	client, cleanup, err := originHTTPClient(origin)
	if err != nil {
		return err
	}
	defer cleanup()

	var body io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, origin+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	if bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+bearerToken)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return err
	}
	if int64(len(raw)) > limit {
		return errors.New("directory response exceeds size limit")
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Code  string `json:"code"`
			Error string `json:"error"`
			Fix   string `json:"fix"`
		}
		_ = json.Unmarshal(raw, &e)
		msg := strings.TrimSpace(e.Error)
		if msg == "" {
			msg = resp.Status
		}
		if e.Fix != "" {
			return fmt.Errorf("directory authority (%d): %s; fix: %s", resp.StatusCode, msg, e.Fix)
		}
		return fmt.Errorf("directory authority (%d): %s", resp.StatusCode, msg)
	}
	if respDest != nil {
		return json.Unmarshal(raw, respDest)
	}
	return nil
}

// EnrollDirectoryKey proves possession of signingPriv to the independent
// pretrusted issuer and returns the issuer-signed binding verified against
// issuerPub.
func EnrollDirectoryKey(ctx context.Context, issuerURL, issuerToken, directoryOrigin, person string, issuerPub ed25519.PublicKey, signingPriv ed25519.PrivateKey) (SignedEnrollment, error) {
	var empty SignedEnrollment
	cleanIssuer, ok := ValidDirectoryOrigin(issuerURL)
	if !ok {
		return empty, errors.New("invalid pretrusted issuer URL; configure HTTPS or loopback HTTP with bashy directory issuer set")
	}
	cleanDir, ok := ValidDirectoryOrigin(directoryOrigin)
	if !ok {
		return empty, errors.New("invalid directory origin; pair with a valid satellite or HTTPS hub")
	}
	if !ValidPersonID(person) {
		return empty, errors.New("invalid directory member profile ID")
	}
	issuerToken = strings.TrimSpace(issuerToken)
	if issuerToken == "" || strings.ContainsAny(issuerToken, "\r\n\x00") {
		return empty, errors.New("missing directory issuer credential; supply BASHY_DIRECTORY_ISSUER_TOKEN for bashy directory enroll")
	}
	if len(issuerPub) != ed25519.PublicKeySize {
		return empty, errors.New("invalid pretrusted issuer public key; configure it with bashy directory issuer set")
	}
	if len(signingPriv) != ed25519.PrivateKeySize {
		return empty, errors.New("invalid local directory signing key")
	}
	signingPub := signingPriv.Public().(ed25519.PublicKey)

	var challenge EnrollmentChallenge
	err := doOriginJSON(ctx, cleanIssuer, http.MethodPost, DirectoryEnrollmentChallengePath, issuerToken, maxEnrollmentBody, EnrollmentChallengeRequest{
		Directory: cleanDir,
		Person:    person,
		PublicKey: signingPub,
	}, &challenge)
	if err != nil {
		return empty, err
	}
	popSig, err := SignEnrollmentPoP(signingPriv, cleanIssuer, cleanDir, person, challenge.Nonce)
	if err != nil {
		return empty, err
	}
	var signed SignedEnrollment
	err = doOriginJSON(ctx, cleanIssuer, http.MethodPut, DirectoryEnrollmentPath, issuerToken, maxEnrollmentBody, EnrollmentRequest{
		Directory:    cleanDir,
		Person:       person,
		PublicKey:    signingPub,
		Nonce:        challenge.Nonce,
		PoPSignature: popSig,
	}, &signed)
	if err != nil {
		return empty, err
	}
	if err := signed.Verify(cleanIssuer, issuerPub, cleanDir, person, time.Now()); err != nil {
		return empty, err
	}
	if !bytes.Equal(signed.PublicKey, signingPub) {
		return empty, errors.New("directory issuer returned a mismatched public key")
	}
	return signed, nil
}

// FetchDirectoryEnrollment retrieves and cryptographically verifies the
// publisher's binding from the buyer's pretrusted independent issuer without
// transmitting any buyer credentials.
func FetchDirectoryEnrollment(ctx context.Context, issuerURL string, issuerPub ed25519.PublicKey, directoryOrigin, person string) (SignedEnrollment, error) {
	var empty SignedEnrollment
	cleanIssuer, ok := ValidDirectoryOrigin(issuerURL)
	if !ok {
		return empty, errors.New("invalid pretrusted issuer URL; configure it with bashy directory issuer set")
	}
	cleanDir, ok := ValidDirectoryOrigin(directoryOrigin)
	if !ok {
		return empty, errors.New("invalid directory origin")
	}
	if !ValidPersonID(person) {
		return empty, errors.New("invalid directory member profile ID")
	}
	q := url.Values{"directory": {cleanDir}, "person": {person}}
	var signed SignedEnrollment
	if err := doOriginJSON(ctx, cleanIssuer, http.MethodGet, DirectoryEnrollmentPath+"?"+q.Encode(), "", maxEnrollmentBody, nil, &signed); err != nil {
		return empty, err
	}
	if err := signed.Verify(cleanIssuer, issuerPub, cleanDir, person, time.Now()); err != nil {
		return empty, err
	}
	return signed, nil
}

// LookupDirectoryPerson retrieves signed directory listings for an exact member
// profile ID without sending caller credentials. Every returned entry is
// checked against base and must match person exactly.
func LookupDirectoryPerson(ctx context.Context, base, person string) ([]SignedListing, error) {
	person = strings.TrimSpace(person)
	if !ValidPersonID(person) {
		return nil, errors.New("expected a valid directory member profile ID")
	}
	cleanBase, ok := ValidDirectoryOrigin(base)
	if !ok {
		return nil, errors.New("expected an HTTPS or loopback HTTP directory URL without credentials, path, query or fragment")
	}
	var matches []SignedListing
	if err := doOriginJSON(ctx, cleanBase, http.MethodGet, DirectoryPath+"?person="+url.QueryEscape(person), "", maxLookupBody, nil, &matches); err != nil {
		return nil, err
	}
	for _, s := range matches {
		if err := s.Verify(cleanBase); err != nil {
			return nil, err
		}
		if s.Person != person {
			return nil, fmt.Errorf("directory returned listing for %q when looking up %q", s.Person, person)
		}
	}
	return matches, nil
}
