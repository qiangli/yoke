package secrets

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
)

// ProjectAgentEnv restores only the resolved binding's credential contract.
// Parent entries win. Missing entries resolve through the same secrets.map
// parser, vault render, and offline cache used by secret env; neither the
// process environment nor the shared cache is modified by a launch.
func ProjectAgentEnv(child, parent, names []string, aliases map[string][]string) []string {
	return ProjectAgentEnvFor("", child, parent, names, aliases)
}

// ProjectAgentEnvFor uses the destination identity provided by the launcher.
// An unnamed launch is a worker, even when its parent holds the steward seat.
func ProjectAgentEnvFor(agent string, child, parent, names []string, aliases map[string][]string) []string {
	marks, err := readLevels()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return []string{}
	}
	bs, err := readTemplate(defaultTemplatePath())
	if err != nil && !os.IsNotExist(err) && len(marks) > 0 {
		fmt.Fprintln(os.Stderr, "cannot read secret bindings; repair the template and retry")
		return []string{}
	}
	blocked := marks.withheld(bs, destination{agent: agent})
	for target, candidates := range aliases {
		for _, source := range candidates {
			if e := blocked[strings.TrimSpace(source)]; e != nil {
				blocked[strings.TrimSpace(target)] = e
				break
			}
		}
	}
	child = cleanEnv(child, blocked)
	parent = cleanEnv(parent, blocked)
	sources := append([]string(nil), names...)
	for _, candidates := range aliases {
		sources = append(sources, candidates...)
	}
	wanted := map[string]bool{}
	for _, name := range sources {
		name = strings.TrimSpace(name)
		if err := blocked[name]; err != nil {
			fmt.Fprintln(os.Stderr, err)
		} else {
			wanted[name] = true
		}
	}
	for _, kv := range parent {
		k, _, _ := strings.Cut(kv, "=")
		delete(wanted, k)
	}
	projected := projectBindings(parent, wanted, bs)
	child = PreserveEnvNames(child, projected, names)
	return cleanEnv(PreserveEnvAliases(child, projected, aliases), blocked)
}

func projectMissingBindings(parent, names []string) []string {
	wanted := make(map[string]bool, len(names))
	for _, name := range names {
		if name = strings.TrimSpace(name); name != "" {
			wanted[name] = true
		}
	}
	for _, kv := range parent {
		if name, _, ok := strings.Cut(kv, "="); ok {
			delete(wanted, name)
		}
	}
	if len(wanted) == 0 {
		return parent
	}
	bindings, err := readTemplate(defaultTemplatePath())
	if err != nil {
		return parent
	}
	return projectBindings(parent, wanted, bindings)
}

// projectBindings renders the wanted names from the given binding lines
// (vault refs through the vault or the offline cache, commands minted per
// launch) and appends them to parent. Split out of projectMissingBindings so
// a caller with an implicit binding (ResolveTokenRef) shares the same path.
func projectBindings(parent []string, wanted map[string]bool, bindings []binding) []string {
	var err error
	selected := make([]binding, 0, len(wanted))
	needsVault := false
	for _, b := range bindings {
		if wanted[b.local] {
			selected = append(selected, b)
			needsVault = needsVault || b.isRef
		}
	}
	if len(selected) == 0 {
		return parent
	}
	var items []Item
	var cached map[string]string
	if needsVault {
		client, resolveErr := (Config{}).Resolve()
		err = resolveErr
		if err == nil {
			items, err = client.listContext(context.Background())
			if err == nil {
				items, _ = openBindings(items, selected, os.Stderr)
			}
		}
		if err != nil {
			if data, cacheErr := os.ReadFile(cacheFile()); cacheErr == nil {
				marks, e := readLevels()
				if e == nil && strings.HasPrefix(string(data), cacheHeader(marks, bindings)) {
					cached = ParseEnv(data)
				}
			}
		}
	}
	rendered, missing := renderEnv(selected, items)
	values := ParseEnv(rendered)
	// Command bindings mint a fresh value per launch (a short-lived token);
	// a failing one stays unbound, and its stderr is not the child's.
	minted, _ := renderCmds(selected, io.Discard)
	for k, v := range ParseEnv(minted) {
		values[k] = v
	}
	// A reachable vault is authoritative, including deletion. Only an
	// unavailable vault uses cached values, and only for still-declared refs.
	if err != nil {
		for _, b := range missing {
			if value, ok := cached[b.local]; ok {
				values[b.local] = value
			}
		}
	}
	out := append([]string(nil), parent...)
	for _, b := range selected {
		if value, ok := values[b.local]; ok && wanted[b.local] {
			out = append(out, b.local+"="+value)
			delete(wanted, b.local)
		}
	}
	return out
}
