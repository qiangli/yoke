// Package chatbuffer is the client for the hub chat delivery buffer
// (Sprint 795 wire contract). Callers use the account credential the other
// hub calls use; identity is taken from that credential by the hub.
package chatbuffer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
)

// PoolRoom carries sealed directives consumed only by the pool dispatcher.
const PoolRoom = "fleet-lease-v1"

// MaxRequestBytes is the wire contract's whole-request size limit.
const MaxRequestBytes = 8 * 1024

// Post is one buffered post on the wire.
type Post struct {
	Room string   `json:"room"`
	ID   string   `json:"id"`
	From string   `json:"from"`
	To   []string `json:"to"`
	// ToAll marks a received post to the whole room whose recipients the
	// server listed. Read only: a bashy sender marks its envelope instead and
	// leaves the post's own fields as they are.
	ToAll     bool            `json:"to_all,omitempty"`
	Body      string          `json:"body"`
	Envelope  json.RawMessage `json:"envelope,omitempty"`
	At        time.Time       `json:"at,omitzero"`
	ExpiresAt string          `json:"expires_at,omitempty"`
	Stored    bool            `json:"stored,omitempty"`
}

// PostResult is the hub's answer to a post.
type PostResult struct {
	ID        string `json:"id"`
	ExpiresAt string `json:"expires_at"`
}

// Result is a wait/read page.
type Result struct {
	Posts  []Post `json:"posts"`
	Cursor string `json:"cursor"`
}

// Error is a hub error envelope: cause plus a runnable fix.
type Error struct {
	Status     int
	Code       string
	Message    string
	Fix        string
	RetryAfter string
}

func (e *Error) Error() string {
	if e.Fix != "" {
		return fmt.Sprintf("chat-buffer: [%s] %s (HTTP %d); fix: %s", e.Code, e.Message, e.Status, e.Fix)
	}
	return fmt.Sprintf("chat-buffer: [%s] %s (HTTP %d); fix: retry with bashy inbox", e.Code, e.Message, e.Status)
}

// UnreachableError marks a transport failure (hub down / unreachable).
type UnreachableError struct{ Err error }

func (e *UnreachableError) Error() string {
	return fmt.Sprintf("chat-buffer: [hub-unreachable] could not reach the hub (%v); fix: check the hub with bashy profile show --json, then retry with bashy inbox", e.Err)
}
func (e *UnreachableError) Unwrap() error { return e.Err }

// IsNoBuffer reports whether the hub does not offer the delivery buffer:
// the buffer route answered 404/405/501, or the hub reports the feature
// absent. That means "no buffer", not an outage: callers keep the direct
// store path for every seat.
func IsNoBuffer(err error) bool {
	var he *Error
	if !AsError(err, &he) {
		return false
	}
	switch he.Status {
	case 404, 405, 501:
		return true
	}
	switch strings.ToLower(strings.TrimSpace(he.Code)) {
	case "not-found", "not_found", "no-buffer", "no_buffer", "buffer-absent", "feature-absent", "feature_absent", "buffer-not-offered", "not-implemented", "not_implemented":
		return true
	}
	return strings.Contains(strings.ToLower(he.Message), "chat buffer is not offered") ||
		strings.Contains(strings.ToLower(he.Message), "delivery buffer is not offered")
}

// IsUnreachable reports whether err is a hub transport failure.
func IsUnreachable(err error) bool {
	var ue *UnreachableError
	return errors.As(err, &ue)
}

// AsError extracts a hub *Error.
func AsError(err error, target **Error) bool {
	if err == nil {
		return false
	}
	if ae, ok := err.(*Error); ok {
		*target = ae
		return true
	}
	u, ok := err.(interface{ Unwrap() error })
	if !ok {
		return false
	}
	return AsError(u.Unwrap(), target)
}

// Client talks to the hub delivery buffer.
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

// New builds a client for an explicit hub base and credential (tests, seams).
func New(baseURL, token string) *Client { return &Client{BaseURL: baseURL, Token: token} }

// FromAccount builds a client from the account credential the existing hub
// calls use (fleet.ResolveSocialAccount). A nil client means no hub
// credential is configured on this host.
func FromAccount() (*Client, error) {
	base, token, _ := fleet.ResolveSocialAccount("", "")
	if base == "" || token == "" {
		return nil, nil
	}
	return &Client{BaseURL: base, Token: token}, nil
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 35 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (c *Client) do(ctx context.Context, method, path string, body any) (json.RawMessage, http.Header, error) {
	if c == nil || strings.TrimSpace(c.BaseURL) == "" {
		return nil, nil, &UnreachableError{Err: errors.New("no hub address configured")}
	}
	var data io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, nil, fmt.Errorf("chat-buffer: encode request: %w; fix: retry with bashy inbox", err)
		}
		data = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BaseURL, "/")+path, data)
	if err != nil {
		return nil, nil, fmt.Errorf("chat-buffer: build request: %w; fix: retry with bashy inbox", err)
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, nil, &UnreachableError{Err: err}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, nil, &UnreachableError{Err: err}
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Code  string `json:"code"`
			Error string `json:"error"`
			Fix   string `json:"fix"`
		}
		_ = json.Unmarshal(raw, &e)
		if e.Fix == "" {
			e.Fix = "retry with bashy inbox"
		}
		if e.Code == "" {
			e.Code = "hub-error"
		}
		if e.Error == "" {
			e.Error = resp.Status
		}
		return nil, resp.Header, &Error{Status: resp.StatusCode, Code: e.Code, Message: e.Error, Fix: e.Fix, RetryAfter: resp.Header.Get("Retry-After")}
	}
	return raw, resp.Header, nil
}

func circlePath(circle string) string { return "/api/v1/chat/circles/" + url.PathEscape(circle) }

// Post posts one post, idempotent on Post.ID.
func (c *Client) Post(ctx context.Context, circle string, p Post) (PostResult, error) {
	if encoded, err := json.Marshal(p); err != nil {
		return PostResult{}, fmt.Errorf("chat-buffer: encode post %s: %w; fix: retry with bashy inbox", p.ID, err)
	} else if len(encoded) > MaxRequestBytes {
		return PostResult{}, &Error{Status: 413, Code: "too-large", Message: fmt.Sprintf("post %s request is %d bytes, over the 8 KiB whole-request limit", p.ID, len(encoded)), Fix: "bashy chat send NAME TEXT with a shorter body"}
	}
	raw, _, err := c.do(ctx, http.MethodPost, circlePath(circle)+"/posts", p)
	if err != nil {
		return PostResult{}, err
	}
	var r PostResult
	if err := json.Unmarshal(raw, &r); err != nil {
		return PostResult{}, fmt.Errorf("chat-buffer: decode post result: %w; fix: retry with bashy inbox", err)
	}
	return r, nil
}

// Wait long-polls for the next posts for seat after cursor.
func (c *Client) Wait(ctx context.Context, circle, seat, after string, timeoutSeconds int) (Result, error) {
	if timeoutSeconds <= 0 {
		timeoutSeconds = 25
	}
	q := url.Values{"seat": {seat}, "after": {after}, "timeout": {strconv.Itoa(timeoutSeconds)}}
	return c.list(ctx, circlePath(circle)+"/wait?"+q.Encode())
}

// Read returns the buffered posts for seat after cursor without blocking.
func (c *Client) Read(ctx context.Context, circle, seat, after string) (Result, error) {
	q := url.Values{"seat": {seat}, "after": {after}}
	return c.list(ctx, circlePath(circle)+"/posts?"+q.Encode())
}

func (c *Client) list(ctx context.Context, path string) (Result, error) {
	raw, _, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return Result{}, err
	}
	var r Result
	if err := json.Unmarshal(raw, &r); err != nil {
		return Result{}, fmt.Errorf("chat-buffer: decode posts: %w; fix: retry with bashy inbox", err)
	}
	if r.Posts == nil {
		r.Posts = []Post{}
	}
	return r, nil
}

// Ack acknowledges one post for seat. Idempotent.
func (c *Client) Ack(ctx context.Context, circle, id, seat string) error {
	_, _, err := c.do(ctx, http.MethodPost, circlePath(circle)+"/posts/"+url.PathEscape(id)+"/ack", map[string]string{"seat": seat})
	return err
}
