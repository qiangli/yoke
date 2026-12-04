package webconsole

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/shape"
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
	return a.handler()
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
		if r.URL.Path == profilepage.IndexPath && serving != "" && strings.EqualFold(serving, binding.ServingPrincipal) {
			s.serveProfileRead(w, r, svc, serving)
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

func (s *server) serveProfileRead(w http.ResponseWriter, r *http.Request, svc shape.Service, serving string) {
	binding := svc.ProfilePage()
	now := time.Now()
	switch r.Method {
	case http.MethodPost:
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
		decoder.DisallowUnknownFields()
		var selection profilepage.Selection
		if decoder.Decode(&selection) != nil || decoder.Decode(new(any)) != io.EOF ||
			selection.ProfileID != binding.ProfileID || selection.Circle != binding.Circle {
			break
		}
		if _, err := svc.ProfileObject(selection.Reference); err != nil {
			break
		}
		if grant, err := s.profileReads.Issue(now, serving, selection); err == nil {
			w.Header().Set(profilepage.ReadHeader, grant)
			w.WriteHeader(http.StatusNoContent)
			return
		}
	case http.MethodGet:
		ref, ok := s.profileReads.Redeem(now, serving, r.Header.Get(profilepage.RequestHeader),
			r.Header.Get(profilepage.ReadHeader), binding.ProfileID, binding.Circle, svc.App.Name)
		if ok {
			if body, err := svc.ProfileObject(ref); err == nil {
				writeProfileDocument(w, r, body)
				return
			}
		}
	}
	http.NotFound(w, r)
}
