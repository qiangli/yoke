// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"context"
	"net/http"
	"strings"

	"github.com/qiangli/yoke/pkg/coopauth"
)

// The console-to-app facet headers. A shaped app's server reads them to
// decide what each caller may create, read, update or delete. They are
// never accepted from an inbound request: the proxy deletes every one and
// sets fresh values from the console's own authentication.
const (
	// FacetHeader is the caller's facet of the app: owner, member, account,
	// visitor or anonymous.
	FacetHeader = "X-Bashy-Facet"
	// CircleHeader is a member's circle.
	CircleHeader = "X-Bashy-Circle"
	// GroupsHeader is a member's groups, comma-separated, as the owner
	// defined them (admin, contractor, ...).
	GroupsHeader = "X-Bashy-Groups"
)

// The facets, in the relationship stamps' vocabulary.
const (
	FacetOwner     = "owner"
	FacetMember    = "member"
	FacetAccount   = "account"
	FacetVisitor   = "visitor"
	FacetAnonymous = "anonymous"
)

// appFacet is who a request comes from, as the app sees it.
type appFacet struct {
	Kind      string
	Principal string
	Circle    string
	Groups    []string
}

type facetContextKey struct{}

func withFacet(r *http.Request, f appFacet) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), facetContextKey{}, f))
}

// ownerPrincipal is the principal the app's data belongs to: the declared
// owner, else the console's own OS user.
func (a *shapedApp) ownerPrincipal() string {
	if o := strings.TrimSpace(a.owner); o != "" {
		return o
	}
	return osPrincipal(currentOSUser())
}

// baseFacet derives the facet from the principal alone, for a request the
// server-level resolver did not see.
func (a *shapedApp) baseFacet(principal string) appFacet {
	p := strings.TrimSpace(principal)
	switch {
	case p == "":
		return appFacet{Kind: FacetAnonymous}
	case strings.EqualFold(p, a.ownerPrincipal()):
		return appFacet{Kind: FacetOwner, Principal: p}
	case strings.HasPrefix(p, "visitor:"):
		return appFacet{Kind: FacetVisitor, Principal: p}
	default:
		return appFacet{Kind: FacetAccount, Principal: p}
	}
}

// requestFacet resolves the caller's facet: a verified relationship stamp
// wins (owner, member with circle and groups, account), else the principal.
func (s *server) requestFacet(a *shapedApp, r *http.Request, principal string) appFacet {
	f := a.baseFacet(principal)
	if principal == "" || f.Kind == FacetOwner {
		return f
	}
	c := s.requestShapeCaller(a, r, principal)
	switch c.Tier {
	case coopauth.RelOwner:
		f.Kind = FacetOwner
	case coopauth.RelMember:
		f.Kind, f.Circle, f.Groups = FacetMember, c.Circle, append([]string(nil), c.Groups...)
	}
	return f
}

// facetFor is the facet the server-level handler stored, else the base.
func (a *shapedApp) facetFor(r *http.Request, principal string) appFacet {
	if f, ok := r.Context().Value(facetContextKey{}).(appFacet); ok {
		return f
	}
	return a.baseFacet(principal)
}

// setFacetHeaders replaces any inbound facet headers with the console's.
func setFacetHeaders(h http.Header, f appFacet) {
	for _, k := range []string{FacetHeader, PrincipalHeader, CircleHeader, GroupsHeader} {
		h.Del(k)
	}
	if f.Kind == "" {
		f.Kind = FacetAnonymous
	}
	h.Set(FacetHeader, f.Kind)
	if f.Principal != "" {
		h.Set(PrincipalHeader, f.Principal)
	}
	if f.Circle != "" {
		h.Set(CircleHeader, f.Circle)
	}
	var groups []string
	for _, g := range f.Groups {
		if g = strings.TrimSpace(g); g != "" && !strings.ContainsAny(g, ",\r\n") {
			groups = append(groups, g)
		}
	}
	if len(groups) > 0 {
		h.Set(GroupsHeader, strings.Join(groups, ","))
	}
}
