package fleet

import (
	"context"
	"fmt"
	"strings"
)

// RenameAgent leaves the original slug (and therefore every pre-id mailbox
// and filename) in place. Prior names remain reserved for historical events.
func (c *Catalog) RenameAgent(ctx context.Context, name, next string) error {
	a, ok := c.Agent(name)
	if !ok {
		return fmt.Errorf("fleet: no unique agent %q", name)
	}
	if err := c.guardExisting(ctx, KindAgent, a.Name, false); err != nil {
		return err
	}
	if err := ValidName(next); err != nil {
		return err
	}
	if strings.TrimSpace(next) != next || strings.ContainsAny(next, "@:+") {
		return fmt.Errorf("fleet: use a local agent name without address syntax")
	}
	entries, _ := c.AgentEntries()
	for _, other := range entries {
		if other.ID == a.ID {
			continue
		}
		for _, n := range other.Names() {
			if strings.EqualFold(n, next) {
				return fmt.Errorf("fleet: %q already belongs to %q", next, other.Name)
			}
		}
	}
	before := a
	a.Previous = MergeAliases(a.Previous, []string{a.Name}, []string{next, a.ID})
	a.Name = next
	if _, _, lower := c.LowerEntry(dirAgents, a.ID); lower {
		return c.SaveChanged(dirAgents, a.ID, before, a, nil)
	}
	return c.saveAgent(a)
}
