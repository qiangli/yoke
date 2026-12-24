// Package hostguard sits in front of a whole local web server and answers only
// requests made to this computer's own names, from the server's own pages.
//
// It is not a sign-in. It decides from which browser page a request may come;
// who may do what stays with the server behind it.
package hostguard

import (
	"errors"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// Options is what a server adds to the rule. The zero value is the strict rule.
type Options struct {
	// Names are further host names the operator gave this server, for example
	// the name it is bound to. A name from a request never belongs here.
	Names []string
	// Origins are further exact origins, such as "https://app.example" or
	// "chrome-extension://ID". They never widen which Host is accepted.
	Origins []string
	// AllowOrigin is asked only after the Host passed and the Origin is neither
	// the server's own nor in Origins. A server behind a relay uses it. It must
	// not answer yes for a request a foreign web page can make.
	AllowOrigin func(r *http.Request, origin string) bool
	// Refuse writes the refusal. Nil writes status 403 and the error as text.
	Refuse func(w http.ResponseWriter, r *http.Request, err error)
}

var (
	// ErrHost is a request made to a name that is not this computer's.
	ErrHost = errors.New("this address is not one of this computer's own names; use http://localhost, this computer's IP address or its own name, with the same port. A proxy in front must send its request to 127.0.0.1")
	// ErrOrigin is a request from a page this server did not serve.
	ErrOrigin = errors.New("this request comes from another web page; open this server's own page and repeat the action there, or use the bashy command for it")
)

// Wrap puts the check in front of next: every route, sockets included.
func Wrap(o Options, next http.Handler) http.Handler {
	refuse := o.Refuse
	if refuse == nil {
		refuse = func(w http.ResponseWriter, _ *http.Request, err error) {
			http.Error(w, err.Error(), http.StatusForbidden)
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := Check(r, o); err != nil {
			refuse(w, r, err)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Check returns nil, ErrHost or ErrOrigin. The Host line alone decides the
// name: a page can set the forwarded headers itself.
func Check(r *http.Request, o Options) error {
	if !OwnName(r.Host) && !listed(r.Host, o.Names) {
		return ErrHost
	}
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		if isUpgrade(r) && fromBrowser(r) || isWrite(r) && fromOtherSite(r) {
			return ErrOrigin
		}
		return nil
	}
	if len(origins) != 1 {
		return ErrOrigin
	}
	origin := origins[0]
	if ownOrigin(r, origin) {
		return nil
	}
	for _, allowed := range o.Origins {
		if allowed != "" && allowed != "null" && strings.EqualFold(origin, allowed) {
			return nil
		}
	}
	if o.AllowOrigin != nil && o.AllowOrigin(r, origin) {
		return nil
	}
	return ErrOrigin
}

// OwnName reports whether hostport names this computer: localhost, a plain IP
// address, or the computer's own name. The port is ignored. Any other name is
// refused, because whoever owns a name decides where it points.
func OwnName(hostport string) bool {
	self, _ := os.Hostname()
	return ownName(hostport, self)
}

func ownName(hostport, self string) bool {
	host := bareHost(hostport)
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") || net.ParseIP(host) != nil {
		return true
	}
	self = strings.TrimSuffix(self, ".")
	short, _, _ := strings.Cut(self, ".")
	if short == "" {
		return false
	}
	return strings.EqualFold(host, self) || strings.EqualFold(host, short) || strings.EqualFold(host, short+".local")
}

func bareHost(hostport string) string {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	} else if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	return strings.TrimSuffix(host, ".")
}

// ownOrigin compares scheme, name and port exactly with what was asked for.
func ownOrigin(r *http.Request, origin string) bool {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || !strings.EqualFold(u.Scheme, scheme) ||
		u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	return strings.EqualFold(withPort(u.Host, scheme), withPort(r.Host, scheme))
}

func withPort(host, scheme string) string {
	if _, port, err := net.SplitHostPort(host); err == nil && port != "" {
		return host
	}
	port := "80"
	if scheme == "https" {
		port = "443"
	}
	return strings.TrimSuffix(host, ":") + ":" + port
}

func listed(hostport string, names []string) bool {
	host := bareHost(hostport)
	for _, name := range names {
		if name = bareHost(name); name != "" && strings.EqualFold(host, name) {
			return true
		}
	}
	return false
}

// JSONBody reports whether the request says its body is JSON. A web page
// cannot send that type to another site without asking the server first.
func JSONBody(r *http.Request) bool {
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && kind == "application/json"
}

func isWrite(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return false
	}
	return true
}

func fromOtherSite(r *http.Request) bool {
	site := r.Header.Get("Sec-Fetch-Site")
	return site != "" && site != "same-origin" && site != "none"
}

func isUpgrade(r *http.Request) bool {
	return r.Header.Get("Upgrade") != "" || r.Header.Get("Sec-WebSocket-Key") != "" ||
		r.Header.Get("Sec-WebSocket-Version") != "" || (r.ProtoMajor >= 2 && r.Method == http.MethodConnect)
}

// fromBrowser reads headers a page cannot remove. A program that sends them is
// only refused, never let in, by this.
func fromBrowser(r *http.Request) bool {
	for _, name := range []string{"Sec-Fetch-Site", "Sec-Fetch-Mode", "Sec-Fetch-Dest"} {
		if len(r.Header.Values(name)) > 0 {
			return true
		}
	}
	return strings.HasPrefix(r.Header.Get("User-Agent"), "Mozilla/")
}
