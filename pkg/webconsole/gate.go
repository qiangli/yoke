// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/coopauth"
)

// openPaths are reachable before any identity is established: the liveness probe
// (a probe that needs an identity cannot run), the login form itself, and the
// /meta self-description.
//
// /meta is open for the same reason /healthz is: it exists to be polled by
// something that cannot present an identity — outpost dials the console over
// loopback, where the gate's ungated-loopback row is switched OFF as soon as the
// console is LAN-bound. It is defensible ONLY because the payload is a
// projection carrying display metadata and nothing else (no port, no start argv,
// no liveness). A field that would be sensitive belongs on /api/apps, behind the
// gate — not here.
func isOpenPath(p string) bool {
	switch p {
	case "/healthz", "/login", "/api/login", "/api/logout", "/meta":
		return true
	// /pair/redeem is open for the same reason /login is: it is where an
	// identity is ESTABLISHED, so it cannot require one. The ticket in the
	// query string is the credential, it is single-use, it is rate-limited by
	// peer address, and a bad one is refused rather than redirected.
	case pairRedeemPath:
		return true
	}
	if strings.HasPrefix(p, "/login/") {
		return true
	}
	// The common Genie button is embedded, static and identical for
	// everyone; the sign-in page carries it too (protected mode), so it
	// cannot wait for an identity any more than the page can. Exactly that
	// one file: nothing else under the prefix, and no admission change.
	if p == "/"+genieMount+"/"+genieAsset || p == "/"+genieMount+"/page.js" {
		return true
	}
	if rest := strings.TrimPrefix(p, "/meta/"); rest != p {
		return !strings.ContainsRune(rest, '/') && validMount(rest) == nil
	}
	return false
}

// firstSegment returns the leading path segment ("/meet/api/x" -> "meet").
func firstSegment(p string) string {
	p = strings.TrimPrefix(p, "/")
	if i := strings.IndexByte(p, '/'); i >= 0 {
		p = p[:i]
	}
	return p
}

// panelTier reports the declared auth tier for the panel owning this request
// path, and whether a panel owns it at all.
//
// Resolution is on the FIRST SEGMENT ONLY, and that is the security property:
// a public app opens its own mount and nothing else. /api/*, /login*, the
// launcher at / and every other panel keep the console-wide ladder, so a public
// tile can never become a hole into the Terminal.
func (s *server) panelTier(r *http.Request) (string, bool) {
	seg := firstSegment(r.URL.Path)
	if seg == "" {
		return "", false
	}
	tier, ok := s.panelAuth[seg]
	if !ok {
		for _, p := range s.requestPanels(r) {
			if p.Source == "registered" && strings.Trim(p.Path, "/") == seg {
				return p.Auth, true
			}
		}
	}
	return tier, ok
}

type pairedDeviceKey struct{}

func pairedDevice(r *http.Request) (device, bool) {
	d, ok := r.Context().Value(pairedDeviceKey{}).(device)
	return d, ok
}

func (s *server) deviceAllows(d device, path string) bool {
	if scopeSegment(path) == "team" || path == "/team.js" {
		if !d.TeamRead {
			return false
		}
		if path == "/api/team/add" || path == "/api/team/stop" || path == "/api/team/remove" {
			return d.TeamWrite && s.scopeAllows(d.Scope, path)
		}
	}
	if path == "/api/today/chat/session" {
		return d.TeamRead && d.TeamWrite && s.scopeAllows(d.Scope, path)
	}
	return s.scopeAllows(d.Scope, path)
}

type todayDeviceKey struct{}

func todayDevice(r *http.Request) string {
	id, _ := r.Context().Value(todayDeviceKey{}).(string)
	return id
}

// consoleGate decides who may reach the console, first match wins:
//
//  0. an open path                          -> admit
//  1. a panel declaring public/custom       -> admit, that mount's subtree only
//  2. arrived through outpost's tunnel      -> RequireAuth (meet's rule, verbatim)
//  3. a valid console session cookie        -> admit as that OS user
//  4. a loopback peer, login not required   -> admit ungated (the dev path)
//  5. anything else                         -> login redirect, or 403
//
// Row 1 is per-panel and never a global downgrade: it is reached only when the
// request path's FIRST SEGMENT names a panel that declared `public` (no identity
// wanted) or `custom` (the app runs its own login, so the console must not
// intercept the redirect). Everything else still walks the original ladder.
//
// Row 3 is why `bashy app` on 127.0.0.1 never asks for a password: it is
// the same rule pkg/meet already applies, and the machine owner authenticating
// to their own machine to see their own files buys nothing. Row 4 is what makes
// a LAN bind safe to offer at all.
func (s *server) consoleGate(next http.Handler) http.Handler {
	guard := s.guard
	// RequireAuth stays the cloud rung's gate. A verified owner additionally
	// earns the Host bridge; everyone else it admits (a sharee, an unsigned
	// stamp) reaches the tile exactly as before, with no local credential.
	vouched := guard.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if cloudOwnerVerified(r, s.cloudApp()) {
			r = markHostBridge(r, bridgeCloudOwner)
		}
		r = withPrincipal(r, cloudPrincipal(r))
		// Verify the relationship stamp here, before a panel mount rewrites
		// X-Forwarded-Prefix: the stamp is signed over the prefix outpost
		// forwarded, so a check inside a mounted app always failed and an
		// owner or member reached their app as a plain account.
		if rel, ok := s.verifyRelationship(r); ok {
			r = withCloudRelationship(r, rel, ok)
		}
		r = s.withProfilePrincipal(r)
		next.ServeHTTP(w, r)
	}))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only this gate's verdict on a relationship stamp counts, never one a
		// re-dispatched request (the console preview) carried in.
		r = r.WithContext(context.WithValue(r.Context(), cloudRelationshipKey{}, nil))
		if s.liveRegistered {
			r = r.WithContext(context.WithValue(r.Context(), registeredPanelsKey{}, s.currentPanels()))
		}
		if s.serveMountedShapePreview(w, r) {
			return
		}
		if serving := s.admitProfileServing(r); serving != nil {
			next.ServeHTTP(w, serving)
			return
		}
		if isOpenPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		if tier, ok := s.panelTier(r); ok && (tier == AuthPublic || tier == AuthCustom) {
			// A public app still knows a vouched owner or member, and the
			// owner on their own machine: admit everyone, but keep the
			// identity a credential proves, so the app can tell its owner
			// from a stranger. No credential still means anonymous.
			if coopauth.ArrivedViaCloud(r) {
				if rel, ok := s.verifyRelationship(r); ok {
					r = withCloudRelationship(r, rel, ok)
					r = withPrincipal(r, publicCloudPrincipal(r, rel))
				}
			} else if p := s.publicLocalPrincipal(r); p != "" {
				r = withPrincipal(r, p)
			}
			next.ServeHTTP(w, r)
			return
		}
		if coopauth.ArrivedViaCloud(r) {
			vouched.ServeHTTP(w, r)
			return
		}
		if s.sessions != nil {
			if c, err := r.Cookie(sessionCookie); err == nil {
				if subject, ok := s.sessions.Validate(c.Value); ok {
					// A device session is a NARROWING of the operator session
					// that minted it. It is checked after the cookie, never
					// instead of it: a scope can only remove reach.
					if _, deviceID, isDevice := splitDeviceSubject(subject); isDevice {
						d, ok := s.deviceAdmits(w, r, deviceID)
						if !ok {
							return
						}
						// deviceAdmits has just re-checked liveness, expiry, the
						// operator grant and that this path is in the device's scope.
						r = r.WithContext(context.WithValue(r.Context(), pairedDeviceKey{}, d))
						r = markHostBridge(r, bridgeDevice)
						r = withPrincipal(r, devicePrincipal(d.Principal))
						for _, app := range d.Scope {
							if app == "today" {
								r = r.WithContext(context.WithValue(r.Context(), todayDeviceKey{}, deviceID))
								break
							}
						}
						next.ServeHTTP(w, r)
						return
					}
					r = markHostBridge(r, bridgeOperator)
					r = withPrincipal(r, osPrincipal(subject))
					next.ServeHTTP(w, r)
					return
				}
			}
		}
		if !s.requireLogin && coopauth.IsLoopbackAddr(r.RemoteAddr) {
			r = markHostBridge(r, bridgeOperator)
			r = withPrincipal(r, osPrincipal(currentOSUser()))
			next.ServeHTTP(w, r)
			return
		}
		s.denied(w, r)
	})
}

// publicCloudPrincipal is the principal a verified relationship stamp
// proves on a public mount: the stamped account, else its visitor
// pseudonym. The name comes from the stamp only: the relationship
// signature covers Remote-User (coopauth.VerifyRelationship signs
// "v2\n…\n<Remote-User>\n<prefix>\n<ts>") and outpost sets Remote-Email
// to that same value when it stamps (it deletes inbound copies first),
// but Remote-Email itself is never signed — a copy a visitor supplies
// beside the stamp proves nothing and is ignored here. cloudPrincipal
// on the login-required rung can afford to compare the two because it
// first asks IdentityOf().Authenticated(), i.e. the identity signature
// has also verified; this rung has only the relationship stamp.
func publicCloudPrincipal(r *http.Request, rel coopauth.Relationship) string {
	if user := strings.TrimSpace(r.Header.Get(coopauth.HdrRemoteUser)); user != "" {
		return "cloud:" + strings.ToLower(user)
	}
	if rel.Visitor != "" {
		return "visitor:" + rel.Visitor
	}
	return ""
}

// hasProxySign reports whether the request carries any sign that a proxy
// or tunnel handled it before this hop: a forwarded header, a Via, or a
// CDN/tunnel vendor header. Header names are matched case-insensitively
// and by family, so a vendor header nobody listed still counts.
func hasProxySign(r *http.Request) bool {
	for name := range r.Header {
		switch n := strings.ToLower(name); {
		case n == "forwarded" || n == "via" || n == "x-real-ip",
			strings.HasPrefix(n, "forwarded-"),
			strings.HasPrefix(n, "x-forwarded-"),
			strings.HasPrefix(n, "x-original-"),
			strings.HasPrefix(n, "cf-"),
			strings.HasPrefix(n, "tailscale-"),
			strings.HasPrefix(n, "x-tailscale-"),
			n == "x-client-ip" || n == "true-client-ip" || n == "x-cluster-client-ip",
			n == "fastly-client-ip" || n == "x-proxyuser-ip":
			return true
		}
	}
	return false
}

// publicLocalPrincipal is the principal a local request to a public mount
// proves without the cloud: an operator session, else the ungated loopback
// owner. A paired device proves nothing extra here; it stays anonymous on
// a public mount, exactly as a stranger does. The loopback owner holds
// only when the request carries no sign of a proxy at all: other tunnels
// also connect from 127.0.0.1, and a stranger behind one is not the owner.
func (s *server) publicLocalPrincipal(r *http.Request) string {
	if s.sessions != nil {
		if c, err := r.Cookie(sessionCookie); err == nil {
			if subject, ok := s.sessions.Validate(c.Value); ok {
				if _, _, isDevice := splitDeviceSubject(subject); !isDevice {
					return osPrincipal(subject)
				}
				return ""
			}
		}
	}
	if !s.requireLogin && !hasProxySign(r) && coopauth.IsLoopbackAddr(r.RemoteAddr) {
		return osPrincipal(currentOSUser())
	}
	return ""
}

// denied sends a browser to the login page and anything else a bare 403 — a
// fetch() that follows a redirect to an HTML form reports a confusing parse
// error rather than the authentication failure that actually happened.
func (s *server) denied(w http.ResponseWriter, r *http.Request) {
	if s.requireLogin && strings.Contains(r.Header.Get("Accept"), "text/html") {
		http.Redirect(w, r, coopauth.PrefixPath(r, "/login"), http.StatusFound)
		return
	}
	http.Error(w, "authentication required", http.StatusForbidden)
}

// passthrough is the gate a mounted panel gets: the console has already decided
// who this caller is, and the panel's own gate would re-read the
// X-Forwarded-Prefix the mount just stamped and 403 a loopback owner. See
// coopauth.Mount and meet.MountOptions.
func passthrough(h http.Handler) http.Handler { return h }

// deviceAdmits applies the paired-device rules to a request that already
// presented a valid session cookie. It writes the refusal itself and returns
// false when the request must not proceed.
//
// Three ways a device is refused, each named rather than collapsed into one
// opaque 403 — a phone's owner cannot read a server log:
//
//   - the device was revoked, expired, or its operator grant ended
//   - the panel is outside the device's scope
//   - the pairing store is unreadable, in which case we FAIL CLOSED
func (s *server) deviceAdmits(w http.ResponseWriter, r *http.Request, deviceID string) (device, bool) {
	if s.pairing == nil {
		// A device cookie exists but this console serves no pairing state.
		// Nothing can vouch for it, so nothing does.
		s.clearSession(w, r)
		http.Error(w, "this device pairing is no longer recognised; scan a fresh code from `bashy app pair`", http.StatusForbidden)
		return device{}, false
	}
	st, err := s.pairing.load()
	if err != nil {
		http.Error(w, "pairing state is unreadable; refusing rather than guessing", http.StatusServiceUnavailable)
		return device{}, false
	}
	d, live := st.findDevice(deviceID, time.Now())
	if !live || d.Peer != nil {
		s.clearSession(w, r)
		http.Error(w, "this device pairing has ended (revoked or expired); scan a fresh code from `bashy app pair`", http.StatusForbidden)
		return device{}, false
	}
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	todayAllowedPost := r.Method == http.MethodPost && (r.URL.Path == "/api/today/chat/messages" || r.URL.Path == "/api/today/chat/session")
	if !read && (scopeSegment(r.URL.Path) == "today" || r.URL.Path == "/today.js" || r.URL.Path == "/today_chat.js" || r.URL.Path == "/pulse.js") && !todayAllowedPost {
		http.Error(w, "This action is available only on the computer.", http.StatusForbidden)
		return device{}, false
	}
	teamAllowedPost := r.Method == http.MethodPost && (r.URL.Path == "/api/team/add" || r.URL.Path == "/api/team/stop" || r.URL.Path == "/api/team/remove")
	teamWrite := !read && (scopeSegment(r.URL.Path) == "team" || r.URL.Path == "/team.js") && !teamAllowedPost
	if teamWrite || !s.deviceAllows(d, r.URL.Path) {
		if action, ok := phoneTeamActionFor(r); ok {
			auditPhoneTeam(action, d, "refused_scope", "")
		}
		seg := scopeSegment(r.URL.Path)
		// Name the panel the way the operator types it in --allow. The gate
		// sees the MOUNT segment ("term"); the flag takes the panel NAME
		// ("terminal"). Echoing the segment back would be a remedy the reader
		// has to translate.
		name := s.panelNameFor(seg)
		auditPairEvent("pair.scope_denied", map[string]string{
			"device": deviceID, "panel": name, "path": r.URL.Path,
		})
		_, managed := r.Context().Value(phoneConnKey{}).(*phoneConn)
		if read && (r.URL.Path == "/"+seg || r.URL.Path == "/"+seg+"/") && (name == "team" || managed || strings.Contains(r.Header.Get("Accept"), "text/html")) {
			s.refusePhonePage(w, d, name)
			return device{}, false
		}
		if name == "team" {
			http.Error(w, "Pair again with Team selected to manage members.", http.StatusForbidden)
			return device{}, false
		}
		http.Error(w, fmt.Sprintf(
			"this device is paired for %s and %q is not in that scope; re-pair with: bashy app pair --allow %s",
			strings.Join(d.Scope, ", "), name, name), http.StatusForbidden)
		return device{}, false
	}
	s.pairing.touch(deviceID)
	return d, true
}

// clearSession removes a cookie whose backing device is gone, so the phone
// stops re-presenting a credential that can never work again.
func (s *server) clearSession(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: "", Path: coopauth.BasePrefix(r) + "/", MaxAge: -1,
	})
}

// panelNameFor maps a mount segment back to the panel name an operator types.
// They differ (terminal is served at /term/) and only the name is valid in
// --allow.
func (s *server) panelNameFor(seg string) string {
	for name, mount := range s.scopeSegments {
		if mount == seg {
			return name
		}
	}
	return seg
}

func (s *server) refusePhonePage(w http.ResponseWriter, d device, name string) {
	back := `<a href="/">Back to Apps</a>`
	if s.deviceAllows(d, "/today/") {
		back = `<a href="/today/">Back to Today</a>`
	}
	label := name
	if name == "team" {
		label = "Team"
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	fmt.Fprintf(w, `<!doctype html><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Phone access</title><p>This phone may not open %[1]s. Make a new code on your computer and tick %[1]s under More choices.</p>%[2]s`, html.EscapeString(label), back)
}
