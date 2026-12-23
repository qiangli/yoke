package fleet

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/qiangli/yoke/pkg/ref"
)

// RegisterRefs extends the core catalog with the records owned by this
// package. A user-defined claim kind is data, never a new URI scheme.
func (c *Catalog) RegisterRefs(g *ref.Registry) {
	c.Catalog.RegisterRefs(g)
	g.Register(ref.Resource, ref.ResolverFunc(c.refResource))
	g.Register(ref.ResourceKind, ref.ResolverFunc(c.refResourceKind))
}

// The display command is a copyable shell invocation. Names are store
// identifiers and may contain shell punctuation or start with a dash.
var plainResourceName = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`)

func resourceOperand(name string) string {
	if plainResourceName.MatchString(name) {
		return name
	}
	return "-- '" + strings.ReplaceAll(name, "'", `'\''`) + "'"
}

func (c *Catalog) refResource(id string) (ref.Node, error) {
	entries, errs := c.Resources()
	lookup := func(name string) (Resource, error) {
		return resolveResourceRecord("resource", name, entries, errs, func(entry Resource) bool {
			return slices.Contains(entry.Names(), name)
		})
	}
	r, err := lookup(id)
	// Both Ref and Open use the canonical name. An otherwise unique alias
	// can point at a name shadowed by another record's alias.
	if err == nil && r.Name != id {
		r, err = lookup(r.Name)
	}
	if err != nil {
		return ref.Node{}, err
	}
	n := ref.NewNode(ref.Resource, r.Name)
	n.Title = firstNonEmpty(r.Title, r.Name)
	n.Status, n.Where = r.Ring.String(), r.Ring.String()
	n.Open = "bashy resource show " + resourceOperand(r.Name)
	return n, nil
}

func (c *Catalog) refResourceKind(id string) (ref.Node, error) {
	entries, errs := c.ResourceKinds()
	k, err := resolveResourceRecord("resourcekind", id, entries, errs, func(entry ResourceKind) bool { return entry.Name == id })
	if err != nil {
		return ref.Node{}, err
	}
	n := ref.NewNode(ref.ResourceKind, k.Name)
	n.Title = k.Name
	n.Status, n.Where = k.Ring.String(), k.Ring.String()
	n.Open = "bashy resource kind show " + resourceOperand(k.Name)
	return n, nil
}

// Read one catalog snapshot and reject conflicting names, including aliases
// imported from separate rings. Never run a probe during lookup.
func resolveResourceRecord[T any](kind, id string, entries []T, errs []error, matches func(T) bool) (T, error) {
	var zero, found T
	for _, err := range errs {
		if pe, ok := err.(parseErr); ok {
			if pe.Name == id {
				return zero, fmt.Errorf("fleet: invalid %s record %q", kind, id)
			}
			continue
		}
		return zero, err
	}
	matched := false
	for _, entry := range entries {
		if !matches(entry) {
			continue
		}
		if matched {
			return zero, fmt.Errorf("fleet: ambiguous %s name %q", kind, id)
		}
		found, matched = entry, true
	}
	if !matched {
		return zero, fmt.Errorf("fleet: %s %q: %w", kind, id, ref.ErrNotFound)
	}
	return found, nil
}
