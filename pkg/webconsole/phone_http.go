// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// The LAN listener has no login ladder. Only the ticket exchange is open.
// Validate a paired browser before any launcher, public tile or proxy route.
func (p *phoneAccess) servePhone(srv *http.Server, n phoneNetwork, w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	refuse := func() { http.Error(w, "Phone access refused", http.StatusForbidden) }
	port := strconv.Itoa(p.port)
	if phoneForwarded(r) || !(r.Host == net.JoinHostPort(n.ip, port) || n.name != "" && strings.EqualFold(r.Host, net.JoinHostPort(n.name, port))) {
		refuse()
		return
	}
	if (r.Method != "GET" && r.Method != "HEAD" || isWebSocketUpgrade(r) || r.Header.Get("Origin") != "") && !phoneOrigin(r) {
		refuse()
		return
	}
	conn, ok := r.Context().Value(phoneConnKey{}).(*phoneConn)
	if !ok {
		refuse()
		return
	}
	p.mu.Lock()
	active := p.lan == srv && !p.stopped
	p.mu.Unlock()
	if !active {
		refuse()
		return
	}
	if r.URL.Path == pairRedeemPath {
		p.s.exchangePhoneCode(w, r)
		return
	}
	user, via := p.s.userOf(r)
	_, id, ok := splitDeviceSubject(user)
	d, live := device{}, false
	if via == "session" && ok {
		if st, err := p.s.pairing.load(); err == nil {
			d, live = st.findDevice(id, time.Now())
			live = live && d.Peer == nil
		}
	}
	if isOpenPath(r.URL.Path) || strings.HasPrefix(r.URL.Path, "/api/pair") || strings.HasPrefix(r.URL.Path, "/api/phone") {
		if live && phoneWantsPage(r) {
			phoneRefusal(w, "This phone is already connected. It cannot sign in as the owner: do that on your computer.", landingFor(d.Scope))
			return
		}
		refuse()
		return
	}
	if !live && phoneWantsPage(r) {
		phoneRefusal(w, "This phone is not connected, or its connection has ended. On your computer open Brief, choose Phone access and make a code. Then scan it with this phone.", "")
		return
	}
	if via != "session" || !ok {
		refuse()
		return
	}
	p.mu.Lock()
	if p.lan != srv {
		p.mu.Unlock()
		refuse()
		return
	}
	conn.device = id
	p.mu.Unlock()
	if _, ok := p.s.deviceAdmits(w, r, id); !ok {
		return
	}
	p.handler.ServeHTTP(w, r)
}

func phoneWantsPage(r *http.Request) bool {
	return (r.Method == "GET" || r.Method == "HEAD") && strings.Contains(r.Header.Get("Accept"), "text/html")
}

// phoneRefusal says what to do instead of a bare refusal. It names neither the
// owner nor the computer: a stranger on the network reads it too.
func phoneRefusal(w http.ResponseWriter, text, back string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	link := ""
	if back != "" {
		link = `<p><a href="` + back + `">Go back</a></p>`
	}
	io.WriteString(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Phone access</title></head><body style="font:1.1rem/1.5 system-ui;margin:2rem auto;max-width:28rem;padding:0 1rem"><p>`+text+`</p>`+link+`</body></html>`)
}

// The fragment stays in the scanner's browser. Erase it before any request,
// then exchange it in a POST body. Never put a ticket in a request URL.
const phoneExchangePage = `<!doctype html><html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>Phone access</title></head><body><p id="message">Connecting…</p>
<script>
(async () => {
 const ticket=location.hash.slice(1);
 history.replaceState(null,"","/pair/redeem");
 try {
   if (!ticket) throw Error();
   const r=await fetch("/pair/redeem",{method:"POST",headers:{"Content-Type":"application/json"},body:JSON.stringify({ticket}),cache:"no-store"});
   if (!r.redirected || !r.ok) throw Error();
   const u=new URL(r.url);
   if(u.origin!==location.origin || !["/","/today/"].includes(u.pathname)) throw Error();
   location.replace(u.pathname);
 } catch {
   document.getElementById("message").textContent="Could not pair. Ask for a fresh code on your computer.";
 }
})();
</script></body></html>`

func (s *server) exchangePhoneCode(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		http.Error(w, "Scan a fresh code.", 400)
		return
	}
	if r.Method == "GET" {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, phoneExchangePage)
		return
	}
	var req struct{ Ticket string }
	if r.Method != "POST" || json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req) != nil || req.Ticket == "" {
		http.Error(w, "Scan a fresh code.", 400)
		return
	}
	s.redeemTicket(w, r, req.Ticket)
}

func (p *phoneAccess) addresses(secret string) []pairAddress {
	var out []pairAddress
	add := func(kind, label, host string) {
		if host == "" {
			return
		}
		u := url.URL{Scheme: "http", Host: net.JoinHostPort(host, strconv.Itoa(p.port)), Path: pairRedeemPath, Fragment: secret}
		raw := u.String()
		qr, _ := qrPNGDataURI(raw)
		out = append(out, pairAddress{Kind: kind, Label: label, Host: host, AccessURL: "http://" + u.Host + "/", URL: raw, QR: qr})
	}
	add("mdns", "Hostname (.local)", p.current.name)
	add("lan", "LAN address", p.current.ip)
	return out
}
