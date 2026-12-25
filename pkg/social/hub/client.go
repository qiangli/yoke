// Package hub implements the shared Cloudbox profile HTTP request core
// used by pkg/social and pkg/bus without pulling feed stores in.
package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/social/card"
)

// APIError mirrors the cloudbox error envelope.
type APIError struct {
	Status             int
	Code, Message, Fix string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("cloudbox: %s (HTTP %d): %s", e.Code, e.Status, e.Message)
}

func IsNotFound(err error) bool {
	var ae *APIError
	if err == nil {
		return false
	}
	return errors.As(err, &ae) && ae.Status == http.StatusNotFound
}

// AccountHTTPClient does not forward account credentials on redirects.
func AccountHTTPClient() *http.Client {
	return &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

// RateLimitRetries bounds the retries of one rate-limited read.
const RateLimitRetries = 8

const (
	DefaultRateLimitWait    = time.Second
	DefaultRateLimitMaxWait = 10 * time.Second
)

// Request configures one Cloudbox profile API client endpoint.
type Request struct {
	BaseURL, Token string
	HTTP           *http.Client
	NamedOwner     bool
	RateLimitWait  time.Duration
	RateLimitMax   time.Duration
}

// Paired returns the request and routing identity of the active owner pairing.
// No account or credential overrides are used.
func Paired() (Request, string, error) {
	_, base, token := fleet.PairedMaster()
	_, host := fleet.PairedHostIdentity()
	if base == "" || token == "" || host == "" {
		return Request{}, "", errors.New("profile: no active owner pairing")
	}
	return Request{BaseURL: base, Token: token}, host, nil
}

// Do performs a JSON request against the Cloudbox hub with bearer auth,
// redirect blocking, 429 GET retry, and APIError decoding.
func (r Request) Do(ctx context.Context, method, path string, body any, hdr map[string]string) (json.RawMessage, http.Header, error) {
	var data io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, nil, err
		}
		data = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(r.BaseURL, "/")+path, data)
	if err != nil {
		return nil, nil, err
	}
	if r.Token != "" {
		req.Header.Set("Authorization", "Bearer "+r.Token)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	h := r.HTTP
	if h == nil {
		h = AccountHTTPClient()
	}
	resp, err := h.Do(req)
	// A read the hub rate-limited is retried after the hub's Retry-After
	// (capped), so a burst of reads such as contacts sync paces itself
	// instead of failing on the first 429. Writes are never retried.
	for attempt := 0; err == nil && resp.StatusCode == http.StatusTooManyRequests && method == http.MethodGet && attempt < RateLimitRetries; attempt++ {
		wait := retryAfter(resp.Header.Get("Retry-After"), r.RateLimitWait, r.RateLimitMax)
		resp.Body.Close()
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(wait):
		}
		retry := req.Clone(ctx)
		resp, err = h.Do(retry)
	}
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode/100 != 2 {
		var e struct{ Code, Error, Fix string }
		_ = json.Unmarshal(raw, &e)
		return nil, resp.Header, &APIError{Status: resp.StatusCode, Code: e.Code, Message: e.Error, Fix: e.Fix}
	}
	if r.NamedOwner && bytes.Contains(raw, []byte(r.Token)) {
		return nil, nil, errors.New("profile: hub response contained the owner credential")
	}
	return raw, resp.Header, nil
}

// SelfWire is the owner profile wire form.
type SelfWire struct {
	ID         string                  `json:"id"`
	Visibility string                  `json:"visibility"`
	Cards      map[string]card.Card    `json:"cards"`
	Variants   map[string]card.Variant `json:"variants,omitempty"`
}

func (w SelfWire) Profile() card.Profile {
	cards := w.Cards
	if cards == nil {
		cards = map[string]card.Card{}
	}
	return card.Profile{ID: w.ID, Visibility: w.Visibility, Cards: cards, Variants: w.Variants}
}

// DecodeSelf decodes an owner profile JSON body into card.Profile.
func DecodeSelf(raw []byte) (card.Profile, error) {
	var w SelfWire
	if err := json.Unmarshal(raw, &w); err != nil {
		return card.Profile{}, fmt.Errorf("profile: decode: %w", err)
	}
	return w.Profile(), nil
}

// StrongETag drops the weak-validator prefix. A proxy that compresses a
// response rewrites "tag" as W/"tag"; If-Match takes only the strong form.
func StrongETag(tag string) string {
	return strings.TrimPrefix(strings.TrimSpace(tag), "W/")
}

// GetSelf returns the owner's full profile (all cards) and its strong ETag.
func (r Request) GetSelf(ctx context.Context) (card.Profile, string, error) {
	raw, hdr, err := r.Do(ctx, http.MethodGet, "/api/v1/profile", nil, nil)
	if err != nil {
		return card.Profile{}, "", err
	}
	p, err := DecodeSelf(raw)
	if err != nil {
		return card.Profile{}, "", err
	}
	return p, StrongETag(hdr.Get("ETag")), nil
}

func retryAfter(v string, wait, maxWait time.Duration) time.Duration {
	if wait <= 0 {
		wait = DefaultRateLimitWait
	}
	if maxWait <= 0 {
		maxWait = DefaultRateLimitMaxWait
	}
	if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 0 {
		d := time.Duration(n) * time.Second
		if d == 0 {
			d = wait
		}
		return min(d, maxWait)
	}
	return wait
}
