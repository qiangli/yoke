// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package team

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/spf13/pflag"
)

// AssistantCandidate is one enabled team member that may be seated as the
// person's assistant from the Today page.
type AssistantCandidate struct {
	AgentKey string `json:"agent_key,omitempty"`
	Name     string `json:"name"`
	Nick     string `json:"nick"`
	Tool     string `json:"tool,omitempty"`
	Label    string `json:"label"`
	Badge    *Badge `json:"badge,omitempty"`
}

func friendlyToolName(tool string) string {
	switch strings.ToLower(strings.TrimSpace(tool)) {
	case "agy":
		return "Antigravity"
	case "claude":
		return "Claude"
	case "codex":
		return "Codex"
	case "gemini":
		return "Gemini"
	case "ycode":
		return "ycode"
	case "":
		return ""
	default:
		return strings.ToUpper(tool[:1]) + tool[1:]
	}
}

// AssistantDisplayName returns the human-friendly member name for a raw agent
// or holder name, falling back to "Assistant" so raw ids never leak to the UI.
func AssistantDisplayName(holder string) string {
	holder = strings.TrimSpace(holder)
	if holder == "" || strings.EqualFold(holder, "assistant") {
		return "Assistant"
	}
	if a, ok := fleet.New().Agent(holder); ok {
		if nick := strings.TrimSpace(a.NickName()); nick != "" {
			return nick
		}
	}
	return "Assistant"
}

// AssistantCandidates lists enabled team members (on the bench) that can hold
// the assistant seat, plus whoever already holds it.
func AssistantCandidates() ([]AssistantCandidate, error) {
	g, err := loadGraph(time.Now())
	if err != nil {
		return nil, err
	}
	all, err := members(g)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	out := []AssistantCandidate{}
	for _, m := range all {
		if !m.Bench || seen[m.Name] {
			continue
		}
		seen[m.Name] = true
		nick := strings.TrimSpace(m.Nick)
		if nick == "" {
			nick = m.Name
		}
		label := m.Label
		if label == "" {
			label = nick
		}
		out = append(out, AssistantCandidate{
			AgentKey: ConversationKey(m.Name),
			Name:     m.Name,
			Nick:     nick,
			Tool:     m.Tool,
			Label:    label,
		})
	}
	return out, nil
}

// FriendlyToolName maps a raw tool identifier to a plain app name for display.
func FriendlyToolName(tool string) string {
	return friendlyToolName(tool)
}

// TeamMemberList returns the current team members (same shape as `team show
// --json`) and the active, steerable members with an installed tool that can
// be added to the team. Friendly names match AssistantCandidates.
func TeamMemberList() ([]Member, []AssistantCandidate, error) {
	g, err := loadTeamView(time.Now())
	if err != nil {
		return nil, nil, err
	}
	current, err := members(g)
	if err != nil {
		return nil, nil, err
	}
	already := map[string]bool{}
	for _, m := range current {
		if m.Bench {
			already[m.Name] = true
		}
	}
	cat := fleet.New()
	agents, _ := cat.Agents()
	labels := fleet.Labels()
	addable := []AssistantCandidate{}
	for _, a := range agents {
		if already[a.Name] || a.Retired != nil || a.Ephemeral || a.ClonedFrom != "" || !cat.AgentActive(a) {
			continue
		}
		// The pool runs only tools it can steer; it refuses any other.
		if _, tool, _, err := cat.Binding(a.Name); err != nil || tool.CLI.Launch.SteerExec == "" {
			continue
		}
		nick := strings.TrimSpace(a.NickName())
		if nick == "" {
			nick = a.Name
		}
		label := labels(a.Name)
		addable = append(addable, AssistantCandidate{
			Name:  a.Name,
			Nick:  nick,
			Tool:  a.Tool,
			Label: label.Text(),
			Badge: NewBadge(label),
		})
	}
	return current, addable, nil
}

// CurrentAssistant returns the holder currently seated on the fixed assistant
// seat and its human-friendly display name.
func CurrentAssistant() (holder, displayName string) {
	g, err := loadGraph(time.Now())
	if err != nil {
		return "", "Assistant"
	}
	if e, ok := g["assistant"]; ok && strings.TrimSpace(e.Holder) != "" {
		return e.Holder, AssistantDisplayName(e.Holder)
	}
	return "", "Assistant"
}

// AssignAssistant seats name on the fixed assistant role using the exact same
// mutation.apply write path as `team assign assistant --to NAME`, acting as the
// console's verified owner. Only names returned by AssistantCandidates are accepted.
func AssignAssistant(owner, name string) (AssistantCandidate, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return AssistantCandidate{}, fmt.Errorf("choose a team member first")
	}
	candidates, err := AssistantCandidates()
	if err != nil {
		return AssistantCandidate{}, err
	}
	var chosen *AssistantCandidate
	for i := range candidates {
		if candidates[i].Name == name {
			chosen = &candidates[i]
			break
		}
	}
	if chosen == nil {
		return AssistantCandidate{}, fmt.Errorf("team member %q is not in your enabled team; choose one from the list", name)
	}
	path, err := storePath()
	if err != nil {
		return AssistantCandidate{}, err
	}
	flags := pflag.NewFlagSet("assign", pflag.ContinueOnError)
	flags.String("to", chosen.Name, "")
	_ = flags.Set("to", chosen.Name)
	change := mutation{
		verb:  "assign",
		role:  Role{Label: "assistant"},
		flags: flags,
		actor: caller{name: owner, person: true},
	}
	if _, err := update(path, func(r *roster, g graph) (mutation, error) {
		return change.apply(r, g)
	}); err != nil {
		return AssistantCandidate{}, err
	}
	return *chosen, nil
}

// ConversationKey lets the console join a person's seats to one contact
// without using a nickname as an address. It grants no delivery authority.
func ConversationKey(name string) string {
	if name == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(name))
	return fmt.Sprintf("%x", sum[:16])
}
