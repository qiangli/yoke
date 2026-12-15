package social

import (
	"context"
	"github.com/qiangli/yoke/pkg/social/card"
	"net/http"
)

func (c *Client) PublishListing(ctx context.Context, listing card.SignedListing) error {
	if err := listing.Verify(c.BaseURL); err != nil {
		return err
	}
	_, err := c.do(ctx, http.MethodPut, card.DirectoryPath, listing)
	return err
}
