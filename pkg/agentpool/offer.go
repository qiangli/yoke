package agentpool

import (
	"slices"
	"time"

	"github.com/qiangli/yoke/pkg/social/card"
)

// Offer deliberately omits session identifiers, account names and private
// dispatch scores. The audience card names each shared binding by role.
type Offer struct {
	Binding, Tool, Model string
	Band                 int
	Headroom             *float64
	ResetAt              *time.Time
	Terms                card.Terms
}

// Offers is a pull advertisement. Never reconcile or start a process in
// response to discovery. Every read reflects current caps and reservations.
func (p *Pool) Offers(member, sharing bool, c card.Card) ([]Offer, error) {
	if !member || !sharing {
		return nil, nil
	}
	s, err := p.load()
	if err != nil {
		return nil, err
	}
	var out []Offer
	for _, a := range s.enabled {
		if !s.room(a) && !slices.ContainsFunc(s.Sessions, func(x Session) bool {
			return x.Lease == "" && sameBinding(x.Agent, a) && s.Total >= len(s.Sessions) && s.count(a.Tool) <= s.Vendors[a.Tool].Max
		}) {
			continue
		}
		for _, e := range c.Agents {
			if e.Name == "agent:"+a.Name && e.ValidateOffer() == nil {
				out = append(out, Offer{a.Name, a.Tool, a.Model, a.Band, a.Quota.Headroom, a.Quota.ResetAt, *e.Terms})
				break
			}
		}
	}
	return out, nil
}
