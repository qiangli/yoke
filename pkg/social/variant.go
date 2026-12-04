package social

import (
	"context"
	"errors"
	"net/http"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/social/card"
)

// ErrVariantStale means the approved card or publication base has changed.
var ErrVariantStale = errors.New("profile: approved card or current variant changed; create a fresh candidate")

// PairedProfile returns the management client and routing identity of the
// active pairing. No account or credential overrides are used.
func PairedProfile() (*Client, string, error) {
	_, base, token := fleet.PairedMaster()
	_, host := fleet.PairedHostIdentity()
	if base == "" || token == "" || host == "" {
		return nil, "", errors.New("profile: no active owner pairing")
	}
	return &Client{BaseURL: base, Token: token, paired: true}, host, nil
}

// VariantTransition is a previously authorized, immutable publication
// decision. A nil entry means the selected card has its default document.
type VariantTransition struct {
	ProfileID string   `json:"profile_id"`
	Circle    string   `json:"circle"`
	Card      Card     `json:"card"`
	Expected  *Variant `json:"expected,omitempty"`
	Desired   *Variant `json:"desired,omitempty"`
}

// PublishVariant moves a single reference. Unrelated changes can produce a
// new ETag and are preserved. A changed card or same-circle selection makes
// the decision stale, except when the exact desired entry already settled.
func (c *Client) PublishVariant(ctx context.Context, change VariantTransition) error {
	for attempt := 0; ; attempt++ {
		p, etag, err := c.GetSelfWithETag(ctx)
		if err != nil {
			return errors.New("profile: could not read the publication state")
		}
		selected, ok := p.Cards[change.Circle]
		if !ok || p.ID != change.ProfileID || !card.SameCard(selected, change.Card) {
			return ErrVariantStale
		}
		current, exists := p.Variants[change.Circle]
		if sameVariant(current, exists, change.Desired) {
			return nil
		}
		if !sameVariant(current, exists, change.Expected) {
			return ErrVariantStale
		}
		if etag == "" {
			return errors.New("profile: the hub omitted the profile ETag")
		}
		if p.Variants == nil {
			p.Variants = make(map[string]Variant)
		}
		if change.Desired == nil {
			delete(p.Variants, change.Circle)
		} else {
			p.Variants[change.Circle] = *change.Desired
		}
		if err := ValidateProfile(p); err != nil {
			return err
		}
		if c.paired {
			_, err = c.putPairedProfile(ctx, p, etag)
		} else {
			_, _, err = c.PutSelf(ctx, p, etag)
			err = scopedWriteError(err)
		}
		var api *APIError
		if attempt == 0 && errors.As(err, &api) && api.Status == http.StatusPreconditionFailed {
			continue
		}
		return err
	}
}

func sameVariant(current Variant, exists bool, expected *Variant) bool {
	if !exists || expected == nil {
		return !exists && expected == nil
	}
	if current.Current != expected.Current {
		return false
	}
	if current.Previous == nil || expected.Previous == nil {
		return current.Previous == nil && expected.Previous == nil
	}
	return *current.Previous == *expected.Previous
}

// PublicationDetail exposes only T1's validated approval identity or a
// fixed diagnostic. In particular it never propagates a door response.
func PublicationDetail(err error) string {
	var pending approvalPending
	switch {
	case errors.As(err, &pending):
		return pending.Error()
	case errors.Is(err, ErrVariantStale):
		return ErrVariantStale.Error()
	default:
		return "profile write did not settle; retry the same approved transition"
	}
}
