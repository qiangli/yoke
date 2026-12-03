package contacts

import (
	"crypto/sha256"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/qiangli/yoke/pkg/herald"
	"github.com/qiangli/yoke/pkg/social"
	"github.com/spf13/cobra"
)

type route struct {
	Agent  *social.AgentEntry `json:"agent,omitempty"`
	Email  string             `json:"email,omitempty"`
	Phone  string             `json:"phone,omitempty"`
	Link   string             `json:"link,omitempty"`
	Herald string             `json:"herald,omitempty"`
}

func (r route) String() string {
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

func bestRoute(cmd *cobra.Command, view social.View, addToHerald bool) (route, error) {
	for _, agent := range view.Card.Agents {
		if agent.A2ACardURL != "" {
			result := route{Agent: &agent}
			if addToHerald {
				binding, err := addAgent(cmd, view.ID, agent)
				if err != nil {
					return route{}, err
				}
				result.Herald = binding
			}
			return result, nil
		}
	}
	if addToHerald {
		return route{}, fmt.Errorf("contacts: contact %q has no published A2A card", view.ID)
	}
	for _, agent := range view.Card.Agents {
		if agent.MCPEndpoint != "" || agent.SphereChat {
			return route{Agent: &agent}, nil
		}
	}
	for _, email := range view.Card.Emails {
		if email != "" {
			return route{Email: email}, nil
		}
	}
	for _, phone := range view.Card.Phones {
		if phone != "" {
			return route{Phone: phone}, nil
		}
	}
	for _, link := range view.Card.Links {
		if link != "" {
			return route{Link: link}, nil
		}
	}
	return route{}, fmt.Errorf("contacts: contact %q has no published reach route", view.ID)
}

var peerNamePunctuation = regexp.MustCompile(`[^a-z0-9-]+`)

func addAgent(cmd *cobra.Command, profileID string, agent social.AgentEntry) (string, error) {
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
	heraldCmd.SetErr(cmd.ErrOrStderr())
	heraldCmd.SetArgs([]string{"add", "--card-url", name, agent.A2ACardURL})
	if err := heraldCmd.ExecuteContext(cmd.Context()); err != nil {
		return "", err
	}
	return (herald.Peer{Name: name}).Binding(), nil
}
