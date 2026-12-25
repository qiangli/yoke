package book

import (
	"context"
	"crypto/sha256"
	"fmt"
	"regexp"
	"strings"

	"github.com/qiangli/yoke/pkg/social/card"
)

var peerNamePunctuation = regexp.MustCompile(`[^a-z0-9-]+`)

// HeraldPeerName preserves the handles already registered from contact cards.
func HeraldPeerName(profileID, address string) string {
	role := strings.TrimPrefix(strings.TrimPrefix(address, "agent:"), "@")
	role = strings.Trim(peerNamePunctuation.ReplaceAllString(strings.ToLower(role), "-"), "-")
	if len(role) > 32 {
		role = role[:32]
	}
	key := sha256.Sum256([]byte(profileID + "\x00" + address))
	return fmt.Sprintf("contact-%s-%x", role, key[:8])
}

// AuthorizeHerald uses the current cached card so an old address-book entry
// cannot inherit a scope after the role's published URL has changed.
func AuthorizeHerald(ctx context.Context, name, cardURL string) error {
	agent := Agent(ctx)
	if agent == "" || !strings.HasPrefix(name, "contact-") {
		return nil
	}
	route := "herald:" + name
	cached, err := Load("", "")
	if err != nil {
		return fmt.Errorf("contacts: read contact cache: %w", err)
	}
	for id, view := range cached.Cards {
		for _, entry := range view.Card.Agents {
			if card.ValidAgentRole(entry.Name) && entry.A2ACardURL != "" && entry.A2ACardURL == cardURL && HeraldPeerName(id, entry.Name) == name {
				return Authorize(agent, HeraldSend, cached.Target(id), route)
			}
		}
	}
	return Authorize(agent, HeraldSend, Target{}, route)
}
