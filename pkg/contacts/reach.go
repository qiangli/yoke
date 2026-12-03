package contacts

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/herald"
	"github.com/qiangli/yoke/pkg/social"
)

// Route is the best published way to reach a cached contact.
type Route struct {
	Agent    *social.AgentEntry `json:"agent,omitempty"`
	Email    string             `json:"email,omitempty"`
	Phone    string             `json:"phone,omitempty"`
	Link     string             `json:"link,omitempty"`
	SphereTo string             `json:"sphere_to,omitempty"`
	Contact  string             `json:"contact,omitempty"`
	Herald   string             `json:"herald,omitempty"`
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
	if r.SphereTo != "" {
		fields = append(fields, "bashy sphere chat send --to "+r.SphereTo+" -- "+r.Contact+" TEXT")
	}
	if r.Herald != "" {
		fields = append(fields, r.Herald)
	}
	return strings.Join(fields, "\t")
}

// Reach resolves a cached contact by name or ID. With addToHerald it also
// registers the published A2A card. Diagnostics may be discarded by the caller.
func Reach(ctx context.Context, master, token, name string, addToHerald bool, diagnostics io.Writer) (Route, error) {
	cached, err := book.Load(master, token)
	if err != nil {
		return Route{}, err
	}
	view, err := cached.Find(name)
	if err != nil {
		return Route{}, err
	}
	if diagnostics == nil {
		diagnostics = io.Discard
	}
	for _, agent := range view.Card.Agents {
		if social.ValidAgentRole(agent.Name) && agent.A2ACardURL != "" {
			result := agentRoute(view.ID, agent)
			if addToHerald {
				route := "herald:" + book.HeraldPeerName(view.ID, agent.Name)
				if err := book.Authorize(book.Agent(ctx), book.Reach, cached.Target(view.ID), route); err != nil {
					return Route{}, err
				}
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
		if err := book.Authorize(book.Agent(ctx), book.Reach, cached.Target(view.ID), "herald"); err != nil {
			return Route{}, err
		}
		return Route{}, fmt.Errorf("contacts: contact %q has no published A2A card", view.ID)
	}
	for _, agent := range view.Card.Agents {
		if social.ValidAgentRole(agent.Name) && (agent.MCPEndpoint != "" || agent.SphereChat) {
			return agentRoute(view.ID, agent), nil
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

func agentRoute(id string, agent social.AgentEntry) Route {
	route := Route{Agent: &agent}
	if agent.SphereChat {
		route.SphereTo = "steward"
		route.Contact = id
	}
	return route
}

func addAgent(ctx context.Context, profileID string, agent social.AgentEntry, diagnostics io.Writer) (string, error) {
	name := book.HeraldPeerName(profileID, agent.Name)
	peers := herald.NewBook("")
	if existing, err := peers.Get(name); err == nil && existing.AgentCardURL == agent.A2ACardURL {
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
