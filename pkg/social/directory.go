package social

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/qiangli/yoke/pkg/social/card"
)

func (c *Client) PublishListing(ctx context.Context, listing card.SignedListing) error {
	if err := listing.Verify(c.BaseURL); err != nil {
		return err
	}
	_, err := c.do(ctx, http.MethodPut, card.DirectoryPath, listing)
	return err
}

// SearchDirectory never reads or transmits credentials. The satellite binds
// keys to accounts, and the reader checks each signed pair before display.
func SearchDirectory(ctx context.Context, base, need string) ([]card.SignedListing, error) {
	need = strings.TrimSpace(need)
	if need == "" {
		return nil, errors.New("describe what you need")
	}
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("expected a satellite URL without credentials, query or fragment")
	}
	client := Client{BaseURL: base}
	raw, err := client.do(ctx, http.MethodGet, card.DirectoryPath+"?need="+url.QueryEscape(need), nil)
	if err != nil {
		return nil, err
	}
	var matches []card.SignedListing
	if err := json.Unmarshal(raw, &matches); err != nil {
		return nil, err
	}
	for _, s := range matches {
		if err := s.Verify(base); err != nil {
			return nil, err
		}
	}
	return matches, nil
}
