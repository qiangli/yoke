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
	var data io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		data = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BaseURL, "/")+path, data)
	if err != nil {
		return nil, err
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	h := c.HTTP
	if h == nil {
		h = &http.Client{Timeout: 20 * time.Second}
	}
	resp, err := h.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		var e struct{ Code, Error string }
		_ = json.Unmarshal(raw, &e)
		return nil, &APIError{resp.StatusCode, e.Code, e.Error}
	}
	return raw, nil
}

// GetSelf returns the owner's full profile (all cards).
func (c *Client) GetSelf(ctx context.Context) (Profile, error) {
	raw, err := c.do(ctx, http.MethodGet, "/api/v1/profile", nil)
	if err != nil {
		return Profile{}, err
	}
	var env struct {
		Profile Profile `json:"profile"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return Profile{}, fmt.Errorf("profile: decode: %w", err)
	}
	return env.Profile, nil
}

// UpdateSelf replaces visibility and/or cards. A nil field leaves it unchanged
// server-side; the fake applies the same merge the hosted delta describes.
type ProfileUpdate struct {
	Visibility *string         `json:"visibility,omitempty"`
	Cards      map[string]Card `json:"cards,omitempty"`
}

func (c *Client) UpdateSelf(ctx context.Context, u ProfileUpdate) (Profile, error) {
	raw, err := c.do(ctx, http.MethodPut, "/api/v1/profile", u)
	if err != nil {
		return Profile{}, err
	}
	var env struct {
		Profile Profile `json:"profile"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return Profile{}, fmt.Errorf("profile: decode: %w", err)
	}
	return env.Profile, nil
}

// GetProfile returns the card the caller is entitled to for idOrEmail.
// A hidden profile returns the same *APIError 404 as a nonexistent id.
func (c *Client) GetProfile(ctx context.Context, idOrEmail string) (View, error) {
	raw, err := c.do(ctx, http.MethodGet, "/api/v1/profiles/"+url.PathEscape(idOrEmail), nil)
	if err != nil {
		return View{}, err
	}
	var env struct {
		Profile View `json:"profile"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return View{}, fmt.Errorf("profile: decode: %w", err)
	}
	return env.Profile, nil
}
