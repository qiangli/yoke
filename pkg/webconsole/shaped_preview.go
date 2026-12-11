// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"fmt"
	"net/http"
	"path"
	"strings"

	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/shape"
	"github.com/qiangli/yoke/pkg/shape/appserver"
)

// The console owns this entire first segment under shaped app mounts. App
// assets and app servers never receive it, even for an unknown preview route.
const shapePreviewSegment = ".shape"

// serveMountedShapePreview runs at the console gate, before Mount rewrites
// the signed prefix and before the console-wide guard selects its own key.
func (s *server) serveMountedShapePreview(w http.ResponseWriter, r *http.Request) bool {
	clean := path.Clean(r.URL.Path)
	if !strings.Contains(clean, "/"+shapePreviewSegment) {
		return false
	}
	for _, p := range s.requestPanels(r) {
		if !p.Available || p.ShapedSource == "" {
			continue
		}
		mount := strings.TrimRight(p.Path, "/")
		if mount == "" {
			continue
		}
		reserved := mount + "/" + shapePreviewSegment
		if clean == reserved || strings.HasPrefix(clean, reserved+"/") {
			s.handleMountedShapePreview(w, r, p, reserved)
			return true
		}
	}
	return false
}

func (s *server) handleMountedShapePreview(w http.ResponseWriter, r *http.Request, p Panel, reserved string) {
	w.Header().Set("Cache-Control", "private, no-store")
	appBase := coopauth.BasePrefix(r)
	trust, _ := loadOutpostTrust(p.Name)
	rel, user := signedPreviewCaller(r, p.Name, trust)
	if rel.Kind == "" {
		http.Error(w, "candidate preview requires a signed app session; sign in through the app's outpost route, then retry with `curl -b \"$OUTPOST_COOKIE_JAR\" \"$PREVIEW_URL\"`", http.StatusForbidden)
		return
	}

	a := s.shapedApp(p)
	svc := a.candidateService()
	if svc.Kind() != "web" || svc.ProfilePage() != nil {
		http.Error(w, fmt.Sprintf("this app has no mounted web preview; on the owner host run `bashy shape status %s`", a.name), http.StatusNotFound)
		return
	}
	switch rel.Kind {
	case coopauth.RelOwner:
		// The outpost authenticates its owner for this app.
	case coopauth.RelMember:
		scopes, err := svc.Scopes()
		if err != nil {
			http.Error(w, fmt.Sprintf("app scopes could not be read; the owner can inspect the scope configuration with `bashy shape scope --help` and check `bashy shape status %s`", a.name), http.StatusServiceUnavailable)
			return
		}
		if scopes.AdmitsMember(appserver.ScopeEdit, rel.Circle, rel.Groups, user) {
			break
		}
		fallthrough
	default:
		http.Error(w, fmt.Sprintf("candidate preview requires the owner or a member with edit or shape scope; the owner can grant access with `bashy shape scope set edit --app %s --circle \"$CIRCLE\" --group \"$GROUP\"`", a.name), http.StatusForbidden)
		return
	}

	route := reserved + "/preview/"
	rest, ok := strings.CutPrefix(r.URL.Path, route)
	id, _, _ := strings.Cut(rest, "/")
	if !ok || !shape.ValidID(id) {
		http.Error(w, fmt.Sprintf("preview route or candidate ID is invalid; on the owner host run `bashy shape status %s` to find a candidate", a.name), http.StatusNotFound)
		return
	}
	// Authorization above grants preview access to the owner's queue.
	// Other candidate actions still use their own permissions.
	c, dir, err := a.loadCandidate(a.ownerPrincipal(), id)
	if err != nil || c.App != a.name || c.ID != id {
		http.Error(w, fmt.Sprintf("candidate is unavailable on the owner's app line; on the owner host run `bashy shape show %s %s`", a.name, id), http.StatusNotFound)
		return
	}
	facet := appFacet{Kind: rel.Kind, Principal: "cloud:" + user, Circle: rel.Circle, Groups: rel.Groups}
	externalPrefix := appBase + "/" + shapePreviewSegment + "/preview/" + id
	r = r.Clone(r.Context())
	r.Header.Set(coopauth.HdrForwardedPrefix, externalPrefix)
	s.serveShapePreview(w, withFacet(r, facet), a, c, dir, route+id, externalPrefix)
}

func signedPreviewCaller(r *http.Request, app string, trust outpostTrust) (coopauth.Relationship, string) {
	if !strings.HasSuffix(coopauth.BasePrefix(r), "/app/"+app) || !coopauth.IsLoopbackAddr(r.RemoteAddr) {
		return coopauth.Relationship{}, ""
	}
	user := strings.ToLower(strings.TrimSpace(r.Header.Get(coopauth.HdrRemoteUser)))
	email := strings.TrimSpace(r.Header.Get(coopauth.HdrRemoteEmail))
	if email != "" && !strings.EqualFold(email, user) {
		return coopauth.Relationship{}, ""
	}
	for _, secret := range [][]byte{trust.appSecret, trust.ssoSecret} {
		if coopauth.VerifyOutpost(r, secret) {
			if rel, ok := coopauth.VerifyRelationship(r, secret); ok && (user != "" || rel.Kind == coopauth.RelAccount) {
				return rel, user
			}
		}
	}
	return coopauth.Relationship{}, ""
}
