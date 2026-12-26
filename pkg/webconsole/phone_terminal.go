package webconsole

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"time"
)

const scopePhoneTerminal = "today:terminal"

// Read at startup. A damaged preference must never restore control.
func (p *phoneAccess) readTerminal() {
	b, err := os.ReadFile(p.path + ".terminal")
	var enabled *bool
	switch {
	case os.IsNotExist(err):
		p.terminal = true
	case err == nil && json.Unmarshal(b, &enabled) == nil && enabled != nil:
		p.terminal = *enabled
	default:
		p.terminal = false
		p.terminalError = "Cannot read Terminal settings. Save the switch again to repair them."
	}
}

// Caller holds p.mu. The store mutation serializes changes with CLI removal.
func (p *phoneAccess) setTerminal(id string, on bool) error {
	if id == "" {
		if err := savePhoneSetting(p.path+".terminal", on); err != nil {
			return err
		}
		p.terminal = on
		p.terminalError = ""
	} else {
		err := p.s.pairing.mutate(func(st *pairState) error {
			for i := range st.Devices {
				d := &st.Devices[i]
				if d.ID != id || d.Peer != nil || !st.deviceLive(*d, time.Now()) || !slices.Contains(d.Scope, "today") {
					continue
				}
				d.Scope = slices.DeleteFunc(slices.Clone(d.Scope), func(a string) bool { return a == scopePhoneTerminal })
				if on {
					d.Scope = append(d.Scope, scopePhoneTerminal)
					slices.Sort(d.Scope)
				}
				return nil
			}
			return errors.New("no live Today browser")
		})
		if err != nil {
			return err
		}
	}
	if !on && p.sockets != nil {
		p.sockets.sockets.Range(func(key, _ any) bool {
			c := key.(*phoneConn)
			if c.terminal && (id == "" || c.device == id) {
				c.Close()
			}
			return true
		})
	}
	return nil
}

// Check the accepted socket, live session and live grant together. Register
// before opening a capture so a concurrent revocation closes this socket.
func (s *server) phoneViewer(r *http.Request, upgrade bool) (device, bool) {
	p := s.opts.phone
	c, _ := r.Context().Value(phoneConnKey{}).(*phoneConn)
	d, ok := pairedDevice(r)
	if p == nil || c == nil || !ok || d.ID == "" || d.Peer != nil || phoneForwarded(r) || s.sessions == nil {
		return device{}, false
	}
	if upgrade || len(r.Header.Values("Origin")) != 0 {
		if !phoneOrigin(r) || r.Header.Get("Origin") != "http://"+r.Host {
			return device{}, false
		}
	}
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return device{}, false
	}
	subject, ok := s.sessions.Validate(cookie.Value)
	if !ok || subject != deviceSubject(currentOSUser(), d.ID) {
		return device{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped || !p.terminal || p.lan == nil || p.sockets == nil || p.sockets != c.listener || p.allowed == "" || p.current.id != p.allowed || c.device != d.ID {
		return device{}, false
	}
	if _, ok := p.sockets.sockets.Load(c); !ok {
		return device{}, false
	}
	n, port := p.current, strconv.Itoa(p.port)
	if r.Host != net.JoinHostPort(n.ip, port) && (n.name == "" || r.Host != net.JoinHostPort(n.name, port)) {
		return device{}, false
	}
	st, err := s.pairing.load()
	if err != nil {
		return device{}, false
	}
	live, ok := st.findDevice(d.ID, time.Now())
	if !ok || live.Peer != nil || !s.scopeAllows(live.Scope, "/api/today/terminal") {
		return device{}, false
	}
	if upgrade {
		c.terminal = true
	}
	return live, true
}
