// Package social implements the contact-card profile model (Sprint 777 story 2):
// one profile per owner, a visibility level, and a complete card per audience
// (a circle name or "public"). Cards never inherit from each other.
package social

import (
	"fmt"
	"sort"
	"strings"
)

// Visibility levels.
const (
	VisibilityPrivate = "private"
	VisibilityMembers = "members"
	VisibilityPublic  = "public"
)

// PublicAudience is the cards-map key for the public card.
const PublicAudience = "public"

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
	Name        string `json:"name"`
	A2ACardURL  string `json:"a2a_card_url,omitempty"`
	MCPEndpoint string `json:"mcp_endpoint,omitempty"`
	SphereChat  bool   `json:"sphere_chat,omitempty"`
}

// ValidAgentRole accepts the stable addresses published by contact hosts.
func ValidAgentRole(address string) bool {
	name, named := strings.CutPrefix(address, "agent:")
	return address == "@steward" || (named && name != "" && strings.TrimSpace(name) == name &&
		!strings.ContainsAny(name, ":\r\n\x00"))
}

// Card is one complete audience card.
type Card struct {
	DisplayName string       `json:"display_name,omitempty"`
	Emails      []string     `json:"emails,omitempty"`
	Phones      []string     `json:"phones,omitempty"`
	Links       []string     `json:"links,omitempty"`
	Agents      []AgentEntry `json:"agents,omitempty"`
	Embed       string       `json:"embed,omitempty"`
}

// Profile is the owner's full profile (owner view; all cards).
type Profile struct {
	ID         string          `json:"id"`
	Email      string          `json:"email"`
	Visibility string          `json:"visibility"`
	Cards      map[string]Card `json:"cards,omitempty"`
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
		if err := ValidateCard(c); err != nil {
			return fmt.Errorf("profile: card %q: %w", aud, err)
		}
	}
	return nil
}

func ValidateCard(c Card) error {
	if len(c.DisplayName) > MaxDisplayName {
		return fmt.Errorf("display_name too long (max %d)", MaxDisplayName)
	}
	for name, items := range map[string][]string{"emails": c.Emails, "phones": c.Phones, "links": c.Links} {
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

// RenderMarkdown renders one entitled view as Markdown. It never adds
// the account email; only the card's own emails are rendered.
func RenderMarkdown(v View) string {
	var b strings.Builder
	name := v.Card.DisplayName
	if name == "" && len(v.Card.Emails) > 0 {
		name = v.Card.Emails[0]
	}
	if name == "" {
		name = v.ID
	}
	fmt.Fprintf(&b, "# %s\n\n", name)
	for _, e := range v.Card.Emails {
		fmt.Fprintf(&b, "- Email: %s\n", e)
	}
	for _, p := range v.Card.Phones {
		fmt.Fprintf(&b, "- Phone: %s\n", p)
	}
	for _, l := range v.Card.Links {
		fmt.Fprintf(&b, "- Link: %s\n", l)
	}
	if v.Card.Embed != "" {
		fmt.Fprintf(&b, "\n%s\n", v.Card.Embed)
	}
	if len(v.Card.Agents) > 0 {
		b.WriteString("\n## For agents\n\n")
		for _, a := range v.Card.Agents {
			fmt.Fprintf(&b, "- %s", a.Name)
			if a.A2ACardURL != "" {
				fmt.Fprintf(&b, " — A2A: %s", a.A2ACardURL)
			}
			if a.MCPEndpoint != "" {
				fmt.Fprintf(&b, " — MCP: %s", a.MCPEndpoint)
			}
			if a.SphereChat {
				b.WriteString(" — sphere chat: open")
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}

func vcardEscape(s string) string {
	r := strings.NewReplacer("\\", "\\\\", "\n", "\\n", ",", "\\,", ";", "\\;")
	return r.Replace(s)
}

// RenderVCard renders one entitled view as a vCard 4.0. It never adds
// the account email; only the card's own emails are rendered.
func RenderVCard(v View) string {
	var b strings.Builder
	b.WriteString("BEGIN:VCARD\r\nVERSION:4.0\r\n")
	name := v.Card.DisplayName
	if name == "" && len(v.Card.Emails) > 0 {
		name = v.Card.Emails[0]
	}
	if name == "" {
		name = v.ID
	}
	fmt.Fprintf(&b, "FN:%s\r\n", vcardEscape(name))
	seen := map[string]bool{}
	for _, e := range v.Card.Emails {
		if e == "" || seen[e] {
			continue
		}
		seen[e] = true
		fmt.Fprintf(&b, "EMAIL:%s\r\n", vcardEscape(e))
	}
	for _, p := range v.Card.Phones {
		fmt.Fprintf(&b, "TEL:%s\r\n", vcardEscape(p))
	}
	for _, l := range v.Card.Links {
		fmt.Fprintf(&b, "URL:%s\r\n", vcardEscape(l))
	}
	if v.Card.Embed != "" {
		fmt.Fprintf(&b, "URL:%s\r\n", vcardEscape(v.Card.Embed))
	}
	for _, a := range v.Card.Agents {
		if a.A2ACardURL != "" {
			fmt.Fprintf(&b, "URL:%s\r\n", vcardEscape(a.A2ACardURL))
		}
		if a.MCPEndpoint != "" {
			fmt.Fprintf(&b, "X-MCP-ENDPOINT:%s\r\n", vcardEscape(a.MCPEndpoint))
		}
		fmt.Fprintf(&b, "X-AGENT:%s\r\n", vcardEscape(a.Name))
	}
	b.WriteString("END:VCARD\r\n")
	return b.String()
}

// SortedAudiences returns card keys sorted, public first.
func SortedAudiences(cards map[string]Card) []string {
	keys := make([]string, 0, len(cards))
	for k := range cards {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if (keys[i] == PublicAudience) != (keys[j] == PublicAudience) {
			return keys[i] == PublicAudience
		}
		return keys[i] < keys[j]
	})
	return keys
}
