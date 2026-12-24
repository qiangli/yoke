package ask

import (
	"strings"

	"github.com/qiangli/yoke/pkg/fleet"
)

// NeedContext is the display-safe part shared by approve and the board.
// Only the store serving the request identifies its outpost.
type NeedContext struct {
	Outpost     string   `json:"outpost"`
	Description string   `json:"description"`
	Full        string   `json:"full_text,omitempty"`
	Chain       []string `json:"reporting_chain,omitempty"`
	History     []string `json:"routing_history,omitempty"`
	Answer      string   `json:"answer"`
}

func DescribeNeed(r Request) NeedContext {
	a := r.Approval
	n := a.Need
	_, host := fleet.PairedHostIdentity()
	if host == "" {
		host = "local"
	}
	c := NeedContext{Outpost: host}
	if !r.ClearableReport() {
		c.Answer = "bashy approve allow " + shortID(r.ID)
	}
	if id := n.Recommend; c.Answer != "" && id != "" {
		if !plainOptionID.MatchString(id) {
			id = "'" + strings.ReplaceAll(id, "'", "'\\''") + "'"
		}
		c.Answer += " --option " + id
	}
	if n.RequestRoute != nil {
		for _, label := range n.Chain {
			if who := n.Occupants[label]; who != "" {
				label += " (" + who + ")"
			}
			c.Chain = append(c.Chain, label)
		}
		for _, hop := range n.Hops {
			why := strings.ReplaceAll(hop.Why, "-", " ")
			if hop.Why == "tag-to-final" {
				why = "risk requires final review"
			}
			c.History = append(c.History, hop.Link+" ("+why+")")
		}
	} else if n.Delegate != "" {
		c.Chain = []string{n.Delegate, "owner"}
	}
	var parts []string
	if n.From != "" {
		parts = append(parts, "From "+n.From)
	}
	if a.Sprint != "" {
		parts = append(parts, "sprint "+a.Sprint)
	}
	for _, ref := range n.Refs {
		if strings.HasPrefix(ref, "story:") {
			parts = append(parts, ref)
		}
	}
	text := n.Title
	if n.Question != "" {
		text = n.Question
	}
	if len(parts) > 0 {
		text = strings.Join(parts, ", ") + ". " + text
	}
	text = sanitizeText(text)
	words := strings.Fields(text)
	c.Description = text
	if len(words) > 100 {
		c.Description = strings.Join(words[:100], " ") + "…"
		c.Full = text
	}
	return c
}
