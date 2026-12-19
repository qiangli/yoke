package social

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

func validSearchBase(base string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", errors.New("expected a satellite URL without credentials, path, query or fragment")
	}
	return u.Scheme + "://" + u.Host, nil
}

// SearchDirectory never reads or transmits credentials. The satellite binds
// keys to accounts, and the reader checks each signed pair before display.
func SearchDirectory(ctx context.Context, base, need string) ([]card.SignedListing, error) {
	need = strings.TrimSpace(need)
	if need == "" {
		return nil, errors.New("describe what you need")
	}
	cleanBase, err := validSearchBase(base)
	if err != nil {
		return nil, err
	}
	client := Client{BaseURL: cleanBase}
	raw, err := client.do(ctx, http.MethodGet, card.DirectoryPath+"?need="+url.QueryEscape(need), nil)
	if err != nil {
		return nil, err
	}
	var matches []card.SignedListing
	if err := json.Unmarshal(raw, &matches); err != nil {
		return nil, err
	}
	for _, s := range matches {
		if err := s.Verify(cleanBase); err != nil {
			return nil, err
		}
	}
	return matches, nil
}

// LookupDirectoryPerson retrieves signed directory listings for an exact member
// profile ID without sending caller credentials. Every returned entry is
// checked against base and must match person exactly.
func LookupDirectoryPerson(ctx context.Context, base, person string) ([]card.SignedListing, error) {
	person = strings.TrimSpace(person)
	if !card.ValidPersonID(person) {
		return nil, errors.New("expected a valid directory member profile ID")
	}
	cleanBase, err := validSearchBase(base)
	if err != nil {
		return nil, err
	}
	client := Client{BaseURL: cleanBase}
	raw, err := client.do(ctx, http.MethodGet, card.DirectoryPath+"?person="+url.QueryEscape(person), nil)
	if err != nil {
		return nil, err
	}
	var matches []card.SignedListing
	if err := json.Unmarshal(raw, &matches); err != nil {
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
