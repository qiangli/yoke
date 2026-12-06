package social

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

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
	ok := errorAs(err, &ae)
	return ok && ae.Status == http.StatusNotFound
}

func errorAs(err error, target **APIError) bool {
	for err != nil {
		if ae, ok := err.(*APIError); ok {
			*target = ae
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// Client talks to the cloudbox profile routes.
type Client struct {
	BaseURL, Token string
	HTTP           *http.Client
	paired         bool
	namedOwner     bool
}

func (c *Client) do(ctx context.Context, method, path string, body any) (json.RawMessage, error) {
	raw, _, err := c.doH(ctx, method, path, body, nil)
	return raw, err
}

func (c *Client) doH(ctx context.Context, method, path string, body any, hdr map[string]string) (json.RawMessage, http.Header, error) {
	var data io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, nil, err
		}
		data = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BaseURL, "/")+path, data)
	if err != nil {
		return nil, nil, err
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	h := c.HTTP
	if h == nil {
		h = AccountHTTPClient()
	}
	resp, err := h.Do(req)
	// A read the hub rate-limited is retried after the hub's Retry-After
	// (capped), so a burst of reads such as contacts sync paces itself
	// instead of failing on the first 429. Writes are never retried.
	for attempt := 0; err == nil && resp.StatusCode == http.StatusTooManyRequests && method == http.MethodGet && attempt < rateLimitRetries; attempt++ {
		wait := retryAfter(resp.Header.Get("Retry-After"))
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
	if c.namedOwner && bytes.Contains(raw, []byte(c.Token)) {
		return nil, nil, errors.New("profile: hub response contained the owner credential")
	}
	return raw, resp.Header, nil
}

// selfWire is the owner wire form.
type selfWire struct {
	ID         string             `json:"id"`
	Visibility string             `json:"visibility"`
	Cards      map[string]Card    `json:"cards"`
	Variants   map[string]Variant `json:"variants,omitempty"`
}

func (w selfWire) profile() Profile {
	cards := w.Cards
	if cards == nil {
		cards = map[string]Card{}
	}
	return Profile{ID: w.ID, Visibility: w.Visibility, Cards: cards, Variants: w.Variants}
}

// GetSelf returns the owner's full profile (all cards).
func (c *Client) GetSelf(ctx context.Context) (Profile, error) {
	p, _, err := c.getSelf(ctx)
	return p, err
}

func (c *Client) getSelf(ctx context.Context) (Profile, string, error) {
	raw, hdr, err := c.doH(ctx, http.MethodGet, "/api/v1/profile", nil, nil)
	if err != nil {
		return Profile{}, "", err
	}
	var w selfWire
	if err := json.Unmarshal(raw, &w); err != nil {
		return Profile{}, "", fmt.Errorf("profile: decode: %w", err)
	}
	return w.profile(), strongETag(hdr.Get("ETag")), nil
}

// strongETag drops the weak-validator prefix. A proxy that compresses a
// response rewrites "tag" as W/"tag"; If-Match takes only the strong form.
func strongETag(tag string) string {
	return strings.TrimPrefix(strings.TrimSpace(tag), "W/")
}

// GetSelfWithETag returns the owner's profile and its ETag.
func (c *Client) GetSelfWithETag(ctx context.Context) (Profile, string, error) {
	return c.getSelf(ctx)
}

// ProfileUpdate is a partial change applied by read-modify-write: a nil
// Visibility leaves it unchanged; Cards entries replace per audience.
type ProfileUpdate struct {
	Visibility *string         `json:"visibility,omitempty"`
	Cards      map[string]Card `json:"cards,omitempty"`
}

// PutSelf conditionally replaces visibility, cards and any supplied variant map.
func (c *Client) PutSelf(ctx context.Context, p Profile, etag string) (Profile, string, error) {
	return c.putSelf(ctx, p, etag, "")
}

func (c *Client) putSelf(ctx context.Context, p Profile, etag, scopedToken string) (Profile, string, error) {
	if p.Cards == nil {
		p.Cards = map[string]Card{}
	}
	// A nil map omits the field. An explicitly empty map clears it.
	payload := struct {
		Visibility string              `json:"visibility"`
		Cards      map[string]Card     `json:"cards"`
		Variants   *map[string]Variant `json:"variants,omitempty"`
	}{Visibility: p.Visibility, Cards: p.Cards}
	if p.Variants != nil {
		payload.Variants = &p.Variants
	}
	hdr := map[string]string{}
	if etag != "" {
		hdr["If-Match"] = strongETag(etag)
	}
	writer := *c
	if scopedToken != "" {
		writer.Token = scopedToken
	}
	raw, rhdr, err := writer.doH(ctx, http.MethodPut, "/api/v1/profile", payload, hdr)
	if scopedToken != "" {
		// The paired read and the local edit supply the output. Never expose
		// a response body from a request that carried the scoped credential.
		return p, "", scopedWriteError(err)
	}
	if err != nil {
		return Profile{}, "", err
	}
	var w selfWire
	if err := json.Unmarshal(raw, &w); err != nil {
		return Profile{}, "", fmt.Errorf("profile: decode: %w", err)
	}
	return w.profile(), strongETag(rhdr.Get("ETag")), nil
}

// AccountHTTPClient does not forward account credentials on redirects.
func AccountHTTPClient() *http.Client {
	return &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

// UpdateSelf does read-modify-write with If-Match and retries once on 412.
func (c *Client) UpdateSelf(ctx context.Context, u ProfileUpdate) (Profile, error) {
	return c.updateSelf(ctx, func(p *Profile) error {
		if u.Visibility != nil {
			p.Visibility = *u.Visibility
		}
		for k, v := range u.Cards {
			p.Cards[k] = v
		}
		return nil
	})
}

func (c *Client) updateSelf(ctx context.Context, edit func(*Profile) error) (Profile, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	for attempt := 0; ; attempt++ {
		cur, etag, err := c.getSelf(ctx)
		if err != nil {
			return Profile{}, err
		}
		if c.namedOwner && etag == "" {
			return Profile{}, errors.New("profile: the hub omitted the ETag")
		}
		before := cur
		before.Cards = maps.Clone(cur.Cards)
		if err := edit(&cur); err != nil {
			return Profile{}, err
		}
		cur.Variants = card.ReconcileVariants(before, cur.Cards, cur.Variants)
		if err := ValidateProfile(cur); err != nil {
			return Profile{}, err
		}
		var out Profile
		if c.paired {
			out, err = c.putPairedProfile(ctx, cur, etag)
		} else {
			out, _, err = c.PutSelf(ctx, cur, etag)
		}
		var ae *APIError
		if attempt == 0 && errors.As(err, &ae) && ae.Status == http.StatusPreconditionFailed {
			continue
		}
		return out, err
	}
}

// GetProfile returns the card the caller is entitled to. An argument with
// "@" is looked up via ?email=; otherwise it is matched as an id in the path.
// A hidden profile returns the same *APIError 404 as a nonexistent id.
func (c *Client) GetProfile(ctx context.Context, idOrEmail string) (View, error) {
	var path string
	if strings.Contains(idOrEmail, "@") {
		path = "/api/v1/profiles?email=" + url.QueryEscape(idOrEmail)
	} else {
		path = "/api/v1/profiles/" + url.PathEscape(idOrEmail)
	}
	raw, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return View{}, err
	}
	var v View
	if err := json.Unmarshal(raw, &v); err != nil {
		return View{}, fmt.Errorf("profile: decode: %w", err)
	}
	return v, nil
}

// GetProfileByEmail looks a profile up via ?email=.
func (c *Client) GetProfileByEmail(ctx context.Context, email string) (View, error) {
	raw, err := c.do(ctx, http.MethodGet, "/api/v1/profiles?email="+url.QueryEscape(email), nil)
	if err != nil {
		return View{}, err
	}
	var v View
	if err := json.Unmarshal(raw, &v); err != nil {
		return View{}, fmt.Errorf("profile: decode: %w", err)
	}
	return v, nil
}

type hubCircleStore struct {
	Kind      string `json:"kind"`
	Address   string `json:"address"`
	PublicKey string `json:"public_key"`
	Title     string `json:"title"`
	Verified  bool   `json:"verified"`
}

func circleStoreRoute(circle string) string {
	return "/api/v1/chat/circles/" + url.PathEscape(circle) + "/store"
}

func (c *Client) linkCircleStore(ctx context.Context, circle, kind, address string) (hubCircleStore, error) {
	raw, err := c.do(ctx, http.MethodPost, circleStoreRoute(circle), map[string]string{
		"kind":    kind,
		"address": address,
	})
	if err != nil {
		return hubCircleStore{}, err
	}
	var out hubCircleStore
	if err := json.Unmarshal(raw, &out); err != nil {
		return hubCircleStore{}, fmt.Errorf("hub store link decode: %w", err)
	}
	out.PublicKey = strings.TrimSpace(out.PublicKey)
	out.Title = strings.TrimSpace(out.Title)
	if out.Title == "" {
		out.Title = "bashy circle " + circle
	}
	if out.PublicKey == "" {
		return hubCircleStore{}, errors.New("hub returned an empty deploy key")
	}
	return out, nil
}

func (c *Client) verifyCircleStore(ctx context.Context, circle string) error {
	_, err := c.do(ctx, http.MethodPost, circleStoreRoute(circle)+"/verify", nil)
	return err
}

func (c *Client) getCircleStore(ctx context.Context, circle string) (hubCircleStore, bool, error) {
	raw, err := c.do(ctx, http.MethodGet, circleStoreRoute(circle), nil)
	if IsNotFound(err) {
		return hubCircleStore{}, false, nil
	}
	if err != nil {
		return hubCircleStore{}, false, err
	}
	var out hubCircleStore
	if len(bytes.TrimSpace(raw)) != 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			return hubCircleStore{}, false, fmt.Errorf("hub store decode: %w", err)
		}
	}
	return out, true, nil
}

func (c *Client) unlinkCircleStore(ctx context.Context, circle string) error {
	_, err := c.do(ctx, http.MethodDelete, circleStoreRoute(circle), nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

// rateLimitRetries bounds the retries of one rate-limited read.
const rateLimitRetries = 8

// rateLimitWait is the wait when the hub sends no usable Retry-After, and
// rateLimitMaxWait caps one wait; both are variables for tests.
var (
	rateLimitWait    = time.Second
	rateLimitMaxWait = 10 * time.Second
)

func retryAfter(v string) time.Duration {
	if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 0 {
		d := time.Duration(n) * time.Second
		if d == 0 {
			d = rateLimitWait
		}
		return min(d, rateLimitMaxWait)
	}
	return rateLimitWait
}
