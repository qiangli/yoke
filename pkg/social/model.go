package social

import (
	"fmt"
	"sort"
	"strings"

	"github.com/qiangli/yoke/pkg/social/card"
)

const (
	VisibilityPrivate = card.VisibilityPrivate
	VisibilityMembers = card.VisibilityMembers
	VisibilityPublic  = card.VisibilityPublic
	PublicAudience    = card.PublicAudience
	MaxDisplayName    = card.MaxDisplayName
	MaxListItems      = card.MaxListItems
	MaxItemLen        = card.MaxItemLen
	MaxURLLen         = card.MaxURLLen
	MaxAgents         = card.MaxAgents
	MaxAgentName      = card.MaxAgentName
	MaxCards          = card.MaxCards
	MaxAudienceLen    = card.MaxAudienceLen
)

type (
	AgentEntry      = card.AgentEntry
	Card            = card.Card
	Profile         = card.Profile
	View            = card.View
	Variant         = card.Variant
	ArtifactRef     = card.ArtifactRef
	ArtifactVersion = card.ArtifactVersion
)

func ValidVisibility(v string) bool      { return card.ValidVisibility(v) }
func ValidAgentRole(address string) bool { return card.ValidAgentRole(address) }
func ValidateProfile(p Profile) error    { return card.ValidateProfile(p) }
func ValidateCard(c Card) error          { return card.ValidateCard(c) }
func SelectCard(p Profile, viewerEmail, circle string, isOwner, isMember bool) (string, Card, bool) {
	return card.SelectCard(p, viewerEmail, circle, isOwner, isMember)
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
	for i, l := range v.Card.Links {
		if !card.IsPlain(l) {
			b.WriteString("- Link: (unsafe link hidden)\n")
			continue
		}
		label := "self-claimed"
		if i < len(v.Card.LinkProofs) && v.Card.LinkProofs[i].URL == l {
			p := v.Card.LinkProofs[i]
			if p.State == "verified" {
				label = "verified by " + p.Method
			} else if p.Unavailable {
				label += " (check unavailable)"
			}
		}
		fmt.Fprintf(&b, "- Link: %s (%s)\n", l, label)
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
			for _, skill := range a.Skills {
				fmt.Fprintf(&b, "  - Request: %s\n", skill.Sentence)
			}
			if terms := a.Terms; terms != nil {
				fmt.Fprintf(&b, "  - Autonomous: %s\n  - Owner approval: %s\n  - Response: %s\n", terms.Autonomous, terms.Approval, terms.Response)
			}
		}
	}
	if v.Card.Bio != "" {
		fmt.Fprintf(&b, "\n%s\n", v.Card.Bio)
	}
	if len(v.Card.Tags) > 0 {
		fmt.Fprintf(&b, "\nTags: %s\n", strings.Join(v.Card.Tags, ", "))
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
		if !card.IsPlain(l) {
			b.WriteString("NOTE:unsafe link hidden\r\n")
			continue
		}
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
