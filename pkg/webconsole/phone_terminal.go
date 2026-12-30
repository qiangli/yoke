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

const terminalOffUnsaved = "Terminal on phones is off now, but the setting could not be saved. It may be on again after a restart. Check free space and folder permissions, then switch it off again."

// Caller holds p.mu. The store mutation serializes changes with CLI removal.
func (p *phoneAccess) setTerminal(id string, on bool) error {
	if id == "" {
		if !on {
			// Off never waits for the disk: close first, then store.
			p.terminal = false
			p.closeTerminals("")
		}
		if err := savePhoneSetting(p.path+".terminal", on); err != nil {
			if on {
				return errors.New("Could not save the setting, so Terminal on phones was not turned on. Check free space and folder permissions, then try again.")
			}
			p.terminalError = terminalOffUnsaved
			return nil
		}
		p.terminal = on
		p.terminalError = ""
		return nil
	}
	if !on {
		// As above: this phone is off at once, and stays off until its right
		// is stored, one way or the other.
		if p.terminalOff == nil {
			p.terminalOff = map[string]bool{}
		}
		p.terminalOff[id] = true
		p.closeTerminals(id)
	}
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
		return errors.New("no live Brief browser")
	})
	if err != nil {
		if on {
			return errors.New("Could not turn Terminal on for this phone. Check free space and folder permissions, then try again.")
		}
		return errors.New("Terminal is off for this phone now, but the change could not be saved. It may be on again after a restart. Check free space and folder permissions, then switch it off again.")
	}
	delete(p.terminalOff, id)
	return nil
}

// closeTerminals ends the live viewers of one phone, or of all when id is
// empty. A viewer releases its keyboard as it ends. Caller holds p.mu.
func (p *phoneAccess) closeTerminals(id string) {
	if p.sockets == nil {
		return
	}
	p.sockets.sockets.Range(func(key, _ any) bool {
		c := key.(*phoneConn)
		if c.terminal && (id == "" || c.device == id) {
			c.Close()
		}
		return true
	})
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
	if p.stopped || !p.terminal || p.lan == nil || p.sockets == nil || p.sockets != c.listener || p.allowed == "" || p.current.id != p.allowed || c.device != d.ID || p.terminalOff[d.ID] {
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
