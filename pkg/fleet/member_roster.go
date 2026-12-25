package fleet

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/spf13/cobra"
)

// MemberLabel is for readers only. Addresses and historical stamps stay intact.
func MemberLabel(a Agent, role string) string {
	nick := firstNonEmpty(a.NickName(), a.Display, a.Name)
	if a.Role != nil && a.Role.Scope != "" {
		role = a.Role.Scope
	}
	vendor := map[string]string{"codex": "Codex", "agy": "Gemini", "claude": "Claude", "opencode": "OpenCode"}[a.Tool]
	return strings.Join([]string{nick, firstNonEmpty(role, "member"), firstNonEmpty(vendor, a.Tool)}, " · ")
}

func DisplayMember(cat *Catalog, name, role string) string {
	if id, ok := ParseInstanceAddress(name); ok {
		if inst, err := NewInstanceStore("").Get(id); err == nil {
			if a, ok := cat.Agent(inst.Family); ok {
				return MemberLabel(a, role)
			}
		}
		return firstNonEmpty(role, "member")
	}
	if a, ok := cat.Agent(name); ok {
		if a.Ephemeral && a.ClonedFrom != "" {
			if parent, ok := cat.Agent(a.ClonedFrom); ok {
				a = parent
			}
		}
		return MemberLabel(a, role)
	}
	if isSessionName(name) {
		return firstNonEmpty(role, "member")
	}
	return name
}

// isSessionName tells a running session's entry from a lasting agent's.
func isSessionName(name string) bool {
	return strings.HasPrefix(name, "pool-") || strings.HasPrefix(name, "instance/")
}

type rosterRow struct {
	ID      string     `json:"id"`
	Name    string     `json:"name"`
	Label   string     `json:"label"`
	Display string     `json:"display,omitempty"`
	Model   string     `json:"model"`
	Team    string     `json:"team"`
	Home    string     `json:"home"`
	State   string     `json:"state"`
	Ring    string     `json:"ring"`
	Role    *AgentRole `json:"role,omitempty"`
}

func newMemberRoster(opts []Option) *cobra.Command {
	var jsonOut bool
	cmd := &cobra.Command{Use: "roster", Short: "List team members across the catalog, including retired members", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		c := New(opts...)
		agents, errs := c.AgentEntries()
		teams, issues := c.Rosters()
		for _, err := range append(errs, issues...) {
			fmt.Fprintln(cmd.ErrOrStderr(), err)
		}
		home, _, _ := PairedOutpost()
		rows := []rosterRow{}
		groups := map[string][]string{}
		for _, team := range teams {
			if team.IsRetired() {
				continue
			}
			seen := map[string]bool{}
			for _, name := range team.Members {
				if a, ok := c.Agent(name); ok && !seen[a.ID] {
					groups[a.ID] = append(groups[a.ID], team.Name)
					seen[a.ID] = true
				}
			}
		}
		for _, a := range agents {
			if a.Ephemeral {
				continue
			}
			state := "active"
			if a.IsRetired() {
				state = "retired"
			}
			names := groups[a.ID]
			if len(names) == 0 {
				names = []string{"unassigned"}
			}
			for _, team := range names {
				rows = append(rows, rosterRow{ID: a.ID, Name: a.Name, Display: a.Display, Label: MemberLabel(a, ""), Team: team, Home: firstNonEmpty(home, "local"), Ring: fmt.Sprint(a.Ring), State: state, Model: a.Model, Role: a.Role})
			}
		}
		sort.Slice(rows, func(i, j int) bool {
			if rows[i].Team != rows[j].Team {
				return rows[i].Team < rows[j].Team
			}
			return rows[i].Label < rows[j].Label
		})
		out := cmd.OutOrStdout()
		if jsonOut {
			return json.NewEncoder(out).Encode(rows)
		}
		var previous string
		for _, r := range rows {
			if previous != r.Team {
				fmt.Fprintln(out, r.Team)
				previous = r.Team
			}
			fmt.Fprintf(out, "  %s · %s · %s · %s\n", r.Label, r.Model, r.Home, r.State)
		}
		return nil
	}}
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Include canonical names, IDs and catalog sources")
	return cmd
}
