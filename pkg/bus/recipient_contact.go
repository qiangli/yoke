package bus

import (
	"fmt"
	"sort"
	"strings"

	"github.com/qiangli/yoke/pkg/contacts/book"
)

const (
	TargetContact = "contact"

	ReasonNotInCircle     = "recipient-not-in-circle"
	ReasonMembershipEnded = "recipient-membership-ended"
	ReasonContactRoute    = "recipient-contact-route"
)

func resolveContact(name string) (Recipient, error) {
	cached, err := book.Load("", "")
	if err != nil {
		return Recipient{}, recipientFailure(ReasonStore, name,
			fmt.Sprintf("contact book unreadable (%v)", err), "bashy contacts sync")
	}
	matches := cached.Recipients(name)
	switch len(matches) {
	case 0:
		return Recipient{}, nil
	case 1:
		c := matches[0]
		if c.Ended {
			return Recipient{}, recipientFailure(ReasonMembershipEnded, name, "contact membership ended",
				"bashy member invite -- "+shellQuoteRef(c.Email))
		}
		if c.Email == "" {
			next := "bashy contacts show -- " + shellQuoteRef(c.ID)
			if email := book.Email(name); email != "" {
				next = "bashy member invite -- " + shellQuoteRef(email)
			} else if c.PublishedEmail != "" {
				next = "bashy member invite -- " + shellQuoteRef(c.PublishedEmail)
			}
			return Recipient{}, recipientFailure(ReasonNotInCircle, name, "contact is not in the circle", next)
		}
		label := c.Name
		if label == "" {
			label = c.ID
		}
		return Recipient{Addr: c.ID, Kind: TargetContact, Label: label, Contact: &c}, nil
	default:
		ids := make([]string, 0, len(matches))
		for _, c := range matches {
			ids = append(ids, c.ID)
		}
		sort.Strings(ids)
		return Recipient{}, recipientFailure(ReasonAmbiguous, name,
			"contact matches multiple profile IDs ("+strings.Join(ids, ", ")+")",
			"bashy contacts list")
	}
}

// ContactRouteError refuses a known contact on a transport that cannot reach it.
func ContactRouteError(rec Recipient) error {
	return recipientFailure(ReasonContactRoute, rec.Addr, "this transport cannot reach the contact",
		"bashy contacts reach -- "+shellQuoteRef(rec.Addr))
}

func recipientFailure(reason, target, cause, next string) *RecipientError {
	return &RecipientError{Reason: reason, Target: target, Next: next, msg: fmt.Sprintf(
		"failed: [%s] %q: %s — nothing was posted\n  run: %s", reason, target, cause, next)}
}
