package social

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/qiangli/yoke/pkg/social/card"
)

func (c *Client) PublishItem(ctx context.Context, s card.SignedItem) error {
	return c.writeItem(ctx, http.MethodPut, s)
}

func (c *Client) writeItem(ctx context.Context, method string, s card.SignedItem) error {
	if c.Token == "" {
		return errors.New("directory item changes require an account")
	}
	if err := s.Verify(c.BaseURL, time.Now()); err != nil {
		return err
	}
	_, err := c.do(ctx, method, card.ItemPath, s)
	return err
}

func SearchItems(ctx context.Context, base string, q card.ItemFilter) ([]card.SignedItem, error) {
	origin, ok := card.ValidDirectoryOrigin(base)
	if !ok || !q.Valid() {
		return nil, errors.New("invalid item search origin, need or price")
	}
	v := url.Values{"need": {q.Need}}
	if q.Area != "" {
		v.Set("area", q.Area)
	}
	if q.MaxCents > 0 {
		v.Set("max_cents", strconv.FormatInt(q.MaxCents, 10))
	}
	c := Client{BaseURL: origin}
	raw, err := c.do(ctx, http.MethodGet, card.ItemPath+"?"+v.Encode(), nil)
	if err != nil {
		return nil, err
	}
	var rows []json.RawMessage
	if err = json.Unmarshal(raw, &rows); err != nil {
		return nil, err
	}
	matches := []card.SignedItem{}
	now := time.Now()
	for _, row := range rows {
		if s, err := card.DecodeItem(row, origin, now); err == nil && q.Matches(s.Item) {
			matches = append(matches, s)
		}
	}
	return matches, nil
}

func (c *Client) WithdrawItem(ctx context.Context, s card.SignedItem) error {
	return c.writeItem(ctx, http.MethodDelete, s)
}
