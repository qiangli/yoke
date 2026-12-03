package contacts

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/qiangli/yoke/pkg/herald"
	"github.com/qiangli/yoke/pkg/social"
)

// Route is the best published way to reach a cached contact.
type Route struct {
	Agent  *social.AgentEntry `json:"agent,omitempty"`
	Email  string             `json:"email,omitempty"`
	Phone  string             `json:"phone,omitempty"`
	Link   string             `json:"link,omitempty"`
	Herald string             `json:"herald,omitempty"`
}

func (r Route) String() string {
	if r.Agent == nil {
		return r.Email + r.Phone + r.Link
	}
	fields := []string{r.Agent.Name}
	if r.Agent.A2ACardURL != "" {
		fields = append(fields, r.Agent.A2ACardURL)
	}
	if r.Agent.MCPEndpoint != "" {
		fields = append(fields, r.Agent.MCPEndpoint)
	}
	if r.Agent.SphereChat {
		fields = append(fields, "sphere chat")
	}
	if r.Herald != "" {
		fields = append(fields, r.Herald)
	}
	return strings.Join(fields, "\t")
}

// Reach resolves a cached contact by name or ID. With addToHerald it also
// registers the published A2A card. Diagnostics may be discarded by the caller.
func Reach(ctx context.Context, master, token, name string, addToHerald bool, diagnostics io.Writer) (Route, error) {
	view, err := find(master, token, name)
	if err != nil {
		return Route{}, err
	}
	if diagnostics == nil {
		diagnostics = io.Discard
	}
	for _, agent := range view.Card.Agents {
		if agent.A2ACardURL != "" {
			result := Route{Agent: &agent}
			if addToHerald {
				binding, err := addAgent(ctx, view.ID, agent, diagnostics)
				if err != nil {
					return Route{}, err
				}
				result.Herald = binding
			}
			return result, nil
		}
	}
	if addToHerald {
		return Route{}, fmt.Errorf("contacts: contact %q has no published A2A card", view.ID)
	}
	for _, agent := range view.Card.Agents {
		if agent.MCPEndpoint != "" || agent.SphereChat {
			return Route{Agent: &agent}, nil
		}
	}
	for _, email := range view.Card.Emails {
		if email != "" {
			return Route{Email: email}, nil
		}
	}
	for _, phone := range view.Card.Phones {
		if phone != "" {
			return Route{Phone: phone}, nil
		}
	}
	for _, link := range view.Card.Links {
		if link != "" {
			return Route{Link: link}, nil
		}
	}
	return Route{}, fmt.Errorf("contacts: contact %q has no published reach route", view.ID)
}

var peerNamePunctuation = regexp.MustCompile(`[^a-z0-9-]+`)

func addAgent(ctx context.Context, profileID string, agent social.AgentEntry, diagnostics io.Writer) (string, error) {
	role := strings.TrimPrefix(strings.TrimPrefix(agent.Name, "agent:"), "@")
	role = strings.Trim(peerNamePunctuation.ReplaceAllString(strings.ToLower(role), "-"), "-")
	if len(role) > 32 {
		role = role[:32]
	}
	key := sha256.Sum256([]byte(profileID + "\x00" + agent.Name))
	name := fmt.Sprintf("contact-%s-%x", role, key[:8])
	book := herald.NewBook("")
	if existing, err := book.Get(name); err == nil && existing.AgentCardURL == agent.A2ACardURL {
		return existing.Binding(), nil
	}

	heraldCmd := herald.NewHeraldCmd()
	heraldCmd.SilenceErrors = true
	heraldCmd.SetOut(io.Discard)
	heraldCmd.SetErr(diagnostics)
	heraldCmd.SetArgs([]string{"add", "--card-url", name, agent.A2ACardURL})
	if err := heraldCmd.ExecuteContext(ctx); err != nil {
		return "", err
	}
	return (herald.Peer{Name: name}).Binding(), nil
}
