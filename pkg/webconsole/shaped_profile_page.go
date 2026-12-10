package webconsole

import (
	"context"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/social/profilepage"
)

func writeProfileDocument(w http.ResponseWriter, r *http.Request, body []byte) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src 'self'; base-uri 'none'; form-action 'none'")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

type profilePrincipalKey struct{}

func (s *server) withProfilePrincipal(r *http.Request) *http.Request {
	if !coopauth.ArrivedViaCloud(r) || !coopauth.IsLoopbackAddr(r.RemoteAddr) {
		return r
	}
	// Trust only the authenticated app vouch, even if the console's normal
	// authentication path is configured to admit unsigned callers.
	secret := []byte(nil)
	if t, ok := loadOutpostTrust(path.Base(r.Header.Get(coopauth.HdrForwardedPrefix))); ok {
		secret = t.ssoSecret
		if len(t.profileSecret) != 0 {
			secret = t.profileSecret
		}
	}
	if len(secret) == 0 && s.guard != nil {
		secret = s.guard.Secret
	}
	if len(secret) == 0 || !coopauth.VerifyOutpost(r, secret) {
		return r
	}
	who := r.Header.Get(coopauth.HdrRemoteUser)
	if who == "" {
		who = r.Header.Get(coopauth.HdrRemoteEmail)
	}
	who = strings.ToLower(strings.TrimSpace(who))
	if email := r.Header.Get(coopauth.HdrRemoteEmail); who == "" || email != "" && !strings.EqualFold(who, email) {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), profilePrincipalKey{}, who))
}

func (s *server) shapedAppHandler(p Panel) http.Handler {
	a := s.shapedApp(p)
	if a.candidateService().ProfilePage() != nil {
		return s.profileAppHandler(a)
	}
	h := a.handler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, _ := PrincipalFromRequest(r)
		h.ServeHTTP(w, withFacet(r, s.requestFacet(a, r, principal)))
	})
}

func (s *server) profileAppHandler(a *shapedApp) http.Handler {
	svc := a.candidateService()
	binding := svc.ProfilePage()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		if r.URL.RawQuery != "" {
			http.NotFound(w, r)
			return
		}
		serving, _ := r.Context().Value(profilePrincipalKey{}).(string)
		if profilepage.ReadRoute(r.URL.Path) {
			if r.Context().Value(profileServingKey{}) != svc.App.Name {
				http.NotFound(w, r)
				return
			}
			s.profileReads.Serve(w, r, time.Now, binding.ProfileID+"/"+svc.App.Name, binding.Circle, svc.ProfileReadObject)
			return
		}
		principal, _ := PrincipalFromRequest(r)
		if !binding.OwnsPrincipal(principal) ||
			(strings.HasPrefix(principal, "cloud:") && "cloud:"+serving != principal) || (r.Method != http.MethodGet && r.Method != http.MethodHead) ||
			(r.URL.Path != "/" && r.URL.Path != profilepage.IndexPath) {
			http.NotFound(w, r)
			return
		}
		body, err := svc.OwnerProfilePage(r.Context(), a.caller(principal))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		writeProfileDocument(w, r, body)
	})
}

type profileServingKey struct{}

// admitProfileServing verifies the outpost hop before Mount rewrites the path
// and prefix. The exception is confined to the two routes of a bound app.
func (s *server) admitProfileServing(r *http.Request) *http.Request {
	mount := firstSegment(r.URL.Path)
	rest := strings.TrimPrefix(r.URL.Path, "/"+mount)
	if !profilepage.ReadRoute(rest) || r.Header.Get(profilepage.ServingHeader) != profilepage.ServingStamp ||
		!coopauth.IsLoopbackAddr(r.RemoteAddr) || path.Base(r.Header.Get(coopauth.HdrForwardedPrefix)) != mount {
		return nil
	}
	trust, ok := loadOutpostTrust(mount)
	if !ok || !coopauth.VerifyProfileServing(r, trust.profileSecret) {
		return nil
	}
	for _, p := range s.requestPanels(r) {
		if strings.Trim(p.Path, "/") == mount && p.ShapedSource != "" && p.Shaping != nil && p.Shaping.ProfilePage != nil {
			return r.WithContext(context.WithValue(r.Context(), profileServingKey{}, p.Name))
		}
	}
	return nil
}
