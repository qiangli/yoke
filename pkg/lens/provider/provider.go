// Package provider defines the read-only seam for addressable trees and graphs.
// Core types and Dir live in pkg/lens/provider/core so light commands such as
// tree do not link git or other heavy providers.
package provider

import (
	"errors"

	"github.com/qiangli/yoke/pkg/lens/provider/core"
	"github.com/qiangli/yoke/pkg/ref"
)

const (
	NodeSchema = core.NodeSchema
	EdgeSchema = core.EdgeSchema
)

type (
	Node     = core.Node
	Edge     = core.Edge
	Provider = core.Provider
	Dir      = core.Dir
)

var (
	ErrUnsupported = core.ErrUnsupported
	NewDir         = core.NewDir
)

type Registry struct{ providers map[string]Provider }

func NewRegistry() *Registry { return &Registry{providers: map[string]Provider{}} }
func (r *Registry) Register(scheme string, p Provider) error {
	if scheme == "" || p == nil {
		return errors.New("provider: scheme and provider required")
	}
	if _, exists := r.providers[scheme]; exists {
		return errors.New("provider: duplicate scheme " + scheme)
	}
	r.providers[scheme] = p
	return nil
}
func (r *Registry) Lookup(scheme string) (Provider, bool) { p, ok := r.providers[scheme]; return p, ok }

// Parse applies only schemes registered here in addition to built-in grammar.
func (r *Registry) Parse(s string) (ref.Locator, error) {
	extra := make(map[string]bool, len(r.providers))
	for k := range r.providers {
		extra[k] = true
	}
	return ref.ParseLocatorWithSchemes(s, extra)
}
