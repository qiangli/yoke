// Package card implements the contact-card profile model (Sprint 777 story 2):
// one profile per owner, a visibility level, and a complete card per audience
// (a circle name, "public", or a group audience). Cards never inherit from each other.
package card

import (
	"fmt"
	"strings"
)

// Visibility levels.
const (
	VisibilityPrivate = "private"
	VisibilityMembers = "members"
	VisibilityPublic  = "public"
)

const (
	PublicAudience = "public"
	OwnerAudience  = "owner"
)

// GroupAudiencePrefix separates group cards from circle cards with the same name.
const GroupAudiencePrefix = "group:"

// ValidGroupName reports whether name can identify an owner group.
func ValidGroupName(name string) bool {
	if name == "public" || name == "owner" || len(name) < 1 || len(name) > 32 {
		return false
	}
	return strings.IndexFunc(name, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-')
	}) == -1
}

// Size caps (no upload; hosted delta stays small).
const (
	MaxDisplayName = 200
	MaxListItems   = 10
	MaxItemLen     = 500
	MaxURLLen      = 2048
	MaxAgents      = 20
	MaxAgentName   = 128
	MaxCards       = 64
	MaxAudienceLen = 64
)

// AgentEntry is one agent-reach entry: a role address, never a vendor/binding.
type AgentEntry struct {
	Name        string  `json:"name"`
	Skills      []Skill `json:"skills,omitempty"`
	Terms       *Terms  `json:"terms,omitempty"`
	A2ACardURL  string  `json:"a2a_card_url,omitempty"`
	MCPEndpoint string  `json:"mcp_endpoint,omitempty"`
	SphereChat  bool    `json:"sphere_chat"` // always sent: the hub card contract requires it on every agent entry
}

// ValidAgentRole accepts the stable addresses published by contact hosts.
func ValidAgentRole(address string) bool {
	name, named := strings.CutPrefix(address, "agent:")
	return address == "@steward" || (named && name != "" && strings.TrimSpace(name) == name &&
		!strings.ContainsAny(name, ":\r\n\x00"))
}

// LinkProof is derived on the reading seat. The author cannot assert it.
type LinkProof struct {
	URL         string `json:"url"`
	State       string `json:"state"`
	Method      string `json:"method,omitempty"`
	Unavailable bool   `json:"unavailable,omitempty"`
}

// Card is one complete audience card.
type Card struct {
	LinkProofs  []LinkProof  `json:"link_proofs,omitempty"`
	DisplayName string       `json:"display_name,omitempty"`
	Emails      []string     `json:"emails,omitempty"`
	Phones      []string     `json:"phones,omitempty"`
	Links       []string     `json:"links,omitempty"`
	Agents      []AgentEntry `json:"agents,omitempty"`
	Bio         string       `json:"bio,omitempty"`
	Tags        []string     `json:"tags,omitempty"`
	Embed       string       `json:"embed,omitempty"`
}

// Profile is the owner's full profile (owner view; all cards).
type Profile struct {
	ID         string             `json:"id"`
	Email      string             `json:"email"`
	Visibility string             `json:"visibility"`
	Cards      map[string]Card    `json:"cards,omitempty"`
	Variants   map[string]Variant `json:"variants,omitempty"`
}

// View is what a viewer is entitled to see: exactly one card. The wire
// form is only {"id","card"}: never the account email, visibility, or
// audience/circle name. Audience is internal only.
type View struct {
	ID       string `json:"id"`
	Audience string `json:"-"`
	Card     Card   `json:"card"`
}

func ValidVisibility(v string) bool {
	return v == VisibilityPrivate || v == VisibilityMembers || v == VisibilityPublic
}

// ValidateProfile checks visibility, audience keys and every card's caps.
func ValidateProfile(p Profile) error {
	if !ValidVisibility(p.Visibility) {
		return fmt.Errorf("profile: visibility must be private, members or public")
	}
	if len(p.Cards) > MaxCards {
		return fmt.Errorf("profile: too many cards (max %d)", MaxCards)
	}
	for aud, c := range p.Cards {
		if aud == "" || len(aud) > MaxAudienceLen {
			return fmt.Errorf("profile: invalid audience %q", aud)
		}
		if group, ok := strings.CutPrefix(aud, GroupAudiencePrefix); ok && !ValidGroupName(group) {
			return fmt.Errorf("profile: invalid group audience %q; use a valid group name", aud)
		}
		if err := ValidateCard(c); err != nil {
			return fmt.Errorf("profile: card %q: %w", aud, err)
		}
	}
	return ValidateVariants(p.Cards, p.Variants)
}

func ValidateCard(c Card) error {
	if err := c.validateData(false); err != nil {
		return err
	}
	if len(c.Bio) > MaxItemLen {
		return fmt.Errorf("bio too long (max %d)", MaxItemLen)
	}
	if len(c.DisplayName) > MaxDisplayName {
		return fmt.Errorf("display_name too long (max %d)", MaxDisplayName)
	}
	for name, items := range map[string][]string{"emails": c.Emails, "phones": c.Phones, "links": c.Links, "tags": c.Tags} {
		if len(items) > MaxListItems {
			return fmt.Errorf("%s: too many items (max %d)", name, MaxListItems)
		}
		for _, it := range items {
			if len(it) > MaxItemLen {
				return fmt.Errorf("%s: item too long (max %d)", name, MaxItemLen)
			}
		}
	}
	if len(c.Embed) > MaxURLLen {
		return fmt.Errorf("embed too long (max %d)", MaxURLLen)
	}
	if len(c.Agents) > MaxAgents {
		return fmt.Errorf("too many agents (max %d)", MaxAgents)
	}
	for _, a := range c.Agents {
		if a.Name == "" || len(a.Name) > MaxAgentName {
			return fmt.Errorf("agent name required (max %d chars)", MaxAgentName)
		}
		if !ValidAgentRole(a.Name) {
			return fmt.Errorf("agent %q: expected @steward or agent:<name>", a.Name)
		}
		if len(a.A2ACardURL) > MaxURLLen || len(a.MCPEndpoint) > MaxURLLen {
			return fmt.Errorf("agent %q: URL too long (max %d)", a.Name, MaxURLLen)
		}
	}
	return nil
}

// SelectCard picks the entitled card. circle is the viewer's circle relative
// to the owner ("" when the viewer has no circle). isMember reports an ACTIVE
// membership; pending invitations are not members. An active member with no
// circle, or whose circle has no card, gets the public card under members
// and public visibility. Nonmembers get only what public visibility allows.
// Returns audience, card, ok.
func SelectCard(p Profile, viewerEmail string, circle string, isOwner bool, isMember bool) (string, Card, bool) {
	if isOwner {
		// Owner preview defaults to the public card; callers needing all
		// cards use the owner view, not SelectCard.
		if c, ok := p.Cards[PublicAudience]; ok {
			return PublicAudience, c, true
		}
		return "", Card{}, false
	}
	if circle == OwnerAudience || strings.HasPrefix(circle, GroupAudiencePrefix) {
		circle = ""
	}
	switch p.Visibility {
	case VisibilityPrivate:
		return "", Card{}, false
	case VisibilityMembers:
		if !isMember {
			return "", Card{}, false
		}
		if circle != "" {
			if c, ok := p.Cards[circle]; ok {
				return circle, c, true
			}
		}
		if c, ok := p.Cards[PublicAudience]; ok {
			return PublicAudience, c, true
		}
		return "", Card{}, false
	case VisibilityPublic:
		if isMember && circle != "" {
			if c, ok := p.Cards[circle]; ok {
				return circle, c, true
			}
		}
		if c, ok := p.Cards[PublicAudience]; ok {
			return PublicAudience, c, true
		}
		return "", Card{}, false
	}
	return "", Card{}, false
}
