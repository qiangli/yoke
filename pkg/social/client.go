package social

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// APIError mirrors the cloudbox error envelope.
type APIError struct {
	Status        int
	Code, Message string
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
		h = &http.Client{Timeout: 20 * time.Second}
	}
	resp, err := h.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode/100 != 2 {
		var e struct{ Code, Error string }
		_ = json.Unmarshal(raw, &e)
		return nil, resp.Header, &APIError{resp.StatusCode, e.Code, e.Error}
	}
	return raw, resp.Header, nil
}

// selfWire is the owner wire form: {"id","visibility","cards"}.
type selfWire struct {
	ID         string          `json:"id"`
	Visibility string          `json:"visibility"`
	Cards      map[string]Card `json:"cards"`
}

func (w selfWire) profile() Profile {
	cards := w.Cards
	if cards == nil {
		cards = map[string]Card{}
	}
	return Profile{ID: w.ID, Visibility: w.Visibility, Cards: cards}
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
	return w.profile(), hdr.Get("ETag"), nil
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

// PutSelf is a full replace of visibility+cards guarded by If-Match.
func (c *Client) PutSelf(ctx context.Context, p Profile, etag string) (Profile, string, error) {
	cards := p.Cards
	if cards == nil {
		cards = map[string]Card{}
	}
	body := selfWire{ID: p.ID, Visibility: p.Visibility, Cards: cards}
	// Full replace wire carries only visibility+cards.
	payload := struct {
		Visibility string          `json:"visibility"`
		Cards      map[string]Card `json:"cards"`
	}{Visibility: body.Visibility, Cards: body.Cards}
	hdr := map[string]string{}
	if etag != "" {
		hdr["If-Match"] = etag
	}
	raw, rhdr, err := c.doH(ctx, http.MethodPut, "/api/v1/profile", payload, hdr)
	if err != nil {
		return Profile{}, "", err
	}
	var w selfWire
	if err := json.Unmarshal(raw, &w); err != nil {
		return Profile{}, "", fmt.Errorf("profile: decode: %w", err)
	}
	return w.profile(), rhdr.Get("ETag"), nil
}

// UpdateSelf does read-modify-write with If-Match and retries once on 412.
func (c *Client) UpdateSelf(ctx context.Context, u ProfileUpdate) (Profile, error) {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		cur, etag, err := c.getSelf(ctx)
		if err != nil {
			return Profile{}, err
		}
		merged := cur
		if merged.Cards == nil {
			merged.Cards = map[string]Card{}
		} else {
			cp := make(map[string]Card, len(merged.Cards))
			for k, v := range merged.Cards {
				cp[k] = v
			}
			merged.Cards = cp
		}
		if u.Visibility != nil {
			merged.Visibility = *u.Visibility
		}
		for k, v := range u.Cards {
			merged.Cards[k] = v
		}
		out, _, err := c.PutSelf(ctx, merged, etag)
		if err == nil {
			return out, nil
		}
		lastErr = err
		var ae *APIError
		if errorAs(err, &ae) && ae.Status == http.StatusPreconditionFailed && attempt == 0 {
			continue
		}
		return Profile{}, err
	}
	return Profile{}, lastErr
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
