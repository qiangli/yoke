// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/hostauth"
)

// phoneAccess owns only the optional second listener of a loopback console.
// Its mutex orders preference changes, ticket creation and network changes.
type phoneAccess struct {
	mu            sync.Mutex
	port          int
	path          string
	address       func() string
	checked       time.Time
	observed      phoneNetwork
	network       func() (phoneNetwork, error)
	canLogin      func() bool
	s             *server
	handler       http.Handler
	allowed       string
	current       phoneNetwork
	lan           *http.Server
	sockets       *phoneListener
	done          chan struct{}
	stopped       bool
	terminal      bool
	terminalError string
	terminalOff   map[string]bool // phones switched off whose change is not stored
	reason        string
}

func newPhoneAccess(path string, port int) *phoneAccess {
	return &phoneAccess{port: port, path: filepath.Join(filepath.Dir(path), fmt.Sprintf("phones-%d.json", port)),
		address: primaryLANAddr, network: currentPhoneNetwork, canLogin: func() bool {
			return errors.Is(hostauth.DefaultAuthenticator().Authenticate("", ""), hostauth.ErrInvalidCredentials)
		}, done: make(chan struct{})}
}

func (p *phoneAccess) start(s *server, h http.Handler) {
	p.mu.Lock()
	p.s, p.handler = s, h
	p.readTerminal()
	var id string
	b, err := os.ReadFile(p.path)
	if err != nil && !os.IsNotExist(err) || err == nil && json.Unmarshal(b, &id) != nil {
		p.reason = "Cannot read the saved network. Phone access is off."
	} else if id != "" {
		p.allowed = id
		p.refresh()
	}
	p.mu.Unlock()
	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-p.done:
				return
			case <-t.C:
				p.mu.Lock()
				if p.allowed != "" && !p.stopped {
					p.tick(time.Now())
				}
				p.mu.Unlock()
			}
		}
	}()
}
func (p *phoneAccess) stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.stopped {
		p.stopped = true
		close(p.done)
		p.closeLAN()
	}
}

func (p *phoneAccess) save(id string) error {
	return savePhoneSetting(p.path, id)
}
func savePhoneSetting(path string, id any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".phones-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(id)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func (p *phoneAccess) closeLAN() {
	if p.lan != nil {
		_ = p.lan.Close()
		p.sockets.closeRevoked(nil)
		p.sockets = nil
		p.lan = nil
	}
	p.current = phoneNetwork{}
}

func (p *phoneAccess) disarm(reason string) {
	p.closeLAN()
	p.allowed = ""
	p.reason = reason
	if err := p.save(""); err != nil {
		if e := os.Remove(p.path); e != nil && !os.IsNotExist(e) {
			p.reason = "Closed for now. Cannot save the change. Check folder permissions before restarting."
		}
	}
}

// suspend closes the listener without changing the owner's preference.
func (p *phoneAccess) suspend(reason string) {
	p.closeLAN()
	p.reason = reason
}

// tick runs under mu. Recheck grants every tick, even when the network
// has not changed. Only the cheap local address probe runs every two seconds.
func (p *phoneAccess) tick(now time.Time) {
	if now.Sub(p.checked) >= 30*time.Second || p.address() != p.observed.ip {
		p.refresh()
		return
	}
	p.applyNetwork(p.observed)
}

// Only startup, the watcher and authenticated local controls may probe.
func (p *phoneAccess) refresh() phoneNetwork {
	n, err := p.network()
	if err != nil {
		n = phoneNetwork{ip: p.address()}
	}
	p.checked, p.observed = time.Now(), n
	p.applyNetwork(n)
	return n
}

func (p *phoneAccess) applyNetwork(n phoneNetwork) {
	switch {
	case p.allowed == "" || p.stopped:
		p.closeLAN()
	case n.id == "":
		p.suspend("Waiting for the network")
	case n.id != p.allowed:
		p.suspend("Closed: you are not on the network you allowed")
	case !p.canLogin():
		p.suspend("Waiting for system sign-in to become available.")
	default:
		p.reason = ""
		p.reconcile(n)
	}
}

func (p *phoneAccess) reconcile(n phoneNetwork) {
	st, err := p.s.pairing.load()
	if err != nil {
		p.suspend("Cannot read paired phones. Phone access is off.")
		return
	}
	now := time.Now()
	if st.browserDevices(now) == 0 && st.openTickets(now) == 0 {
		p.closeLAN()
		return
	}
	if p.current == n && p.lan != nil {
		p.sockets.closeRevoked(st)
		return
	}
	p.closeLAN()
	target := net.JoinHostPort(n.ip, strconv.Itoa(p.port))
	l, err := net.Listen("tcp4", target)
	if err != nil {
		p.suspend("Cannot open the phone port. Check whether another app is using it.")
		return
	}
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute}
	p.sockets = &phoneListener{Listener: l}
	srv.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		return context.WithValue(ctx, phoneConnKey{}, c)
	}
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { p.servePhone(srv, n, w, r) })
	p.lan, p.current = srv, n
	go func(l net.Listener) {
		if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
			p.mu.Lock()
			defer p.mu.Unlock()
			if p.lan == srv {
				p.suspend("The phone connection stopped. Retrying.")
			}
		}
	}(p.sockets)
}

type browserGrant struct {
	LastSeen time.Time `json:"last_seen"`
	TicketID string    `json:"ticket_id,omitempty"`
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Apps     []string  `json:"apps"`
	Expires  time.Time `json:"expires"`
}
type phoneStatus struct {
	Terminal      bool           `json:"terminal"`
	TerminalError string         `json:"terminal_error,omitempty"`
	Remembered    bool           `json:"remembered"`
	Enabled       bool           `json:"enabled"`
	Active        bool           `json:"active"`
	Review        string         `json:"review"`
	Devices       []browserGrant `json:"devices"`
	Error         string         `json:"error,omitempty"`
}

func (p *phoneAccess) status() (phoneStatus, phoneNetwork) {
	return p.statusOn(p.refresh())
}

// A panel watching for a scan only needs the grant list. Network changes
// are already handled by the watcher, without a route lookup per poll.
func (p *phoneAccess) statusOn(n phoneNetwork) (phoneStatus, phoneNetwork) {
	result := phoneStatus{Terminal: p.terminal, TerminalError: p.terminalError, Remembered: p.allowed != "", Enabled: p.allowed != "" && p.reason == "", Active: p.lan != nil, Error: p.reason, Devices: []browserGrant{}}
	st, readErr := p.s.pairing.load()
	if readErr != nil {
		result.Error = "Cannot read the paired phone list."
		return result, n
	}
	redeemed := make(map[string]string)
	for _, t := range st.Tickets {
		if t.Peer == nil && t.Redeemed != nil {
			redeemed[t.DeviceID] = t.ID
		}
	}
	for _, d := range st.liveDevices(time.Now()) {
		if d.Peer == nil {
			result.Devices = append(result.Devices, browserGrant{LastSeen: d.LastSeen, ID: d.ID, Name: d.Name, Apps: d.Scope, Expires: d.Expires, TicketID: redeemed[d.ID]})
		}
	}
	if n.id == "" {
		if result.Error == "" {
			result.Error = errHomeNetwork.Error()
		}
		return result, n
	}
	// Bind consent to the displayed phones and current network.
	// Polling a paired phone updates LastSeen without changing its rights.
	rows := slices.Clone(result.Devices)
	for i := range rows {
		rows[i].LastSeen = time.Time{}
	}
	b, _ := json.Marshal(rows)
	result.Review = fmt.Sprintf("%x", sha256.Sum256(append(b, n.id...)))
	return result, n
}

func phoneForwarded(r *http.Request) bool {
	if coopauth.ArrivedViaCloud(r) {
		return true
	}
	for key := range r.Header {
		k := strings.ToLower(key)
		if k == "forwarded" || strings.HasPrefix(k, "x-forwarded-") {
			return true
		}
	}
	return false
}
func phoneOrigin(r *http.Request) bool {
	return len(r.Header.Values("Origin")) == 1 && strings.EqualFold(r.Header.Get("Origin"), "http://"+r.Host) && isSameOrigin(r)
}

func (s *server) phoneOwner(r *http.Request) bool {
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil || !coopauth.IsLoopbackAddr(r.RemoteAddr) || phoneForwarded(r) || (!coopauth.IsLoopbackAddr(host) && !strings.EqualFold(host, "localhost")) {
		return false
	}
	if addr, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
		_, actual, _ := net.SplitHostPort(addr.String())
		if port != actual {
			return false
		}
	}
	if r.Method != http.MethodGet && !phoneOrigin(r) {
		return false
	}
	user, via := s.userOf(r)
	_, _, paired := splitDeviceSubject(user)
	return via == "session" && !paired && hostauth.SameUser(user, currentOSUser())
}

type phoneAccessAction struct {
	Terminal       *bool
	Device         string
	Enabled        *bool
	Review, Remove string
	All            bool
}

func (cmd phoneAccessAction) valid() bool {
	if cmd.Terminal != nil {
		return cmd.Enabled == nil && cmd.Remove == "" && !cmd.All && cmd.Review == ""
	}
	if cmd.Device != "" {
		return false
	}
	if cmd.Enabled != nil {
		return !cmd.All && cmd.Remove == ""
	}
	return cmd.All != (cmd.Remove != "")
}
func (s *server) handlePhones(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	p := s.opts.phone
	if !s.phoneOwner(r) {
		writeJSON(w, 403, map[string]any{"sign_in_required": true, "error": "Sign in on this computer to manage phones."})
		return
	}
	if r.Method == "GET" {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.stopped {
			http.Error(w, "Console closing", 503)
			return
		}

		network := p.observed
		if r.URL.Query().Get("watch") != "1" || p.allowed == "" {
			network = p.refresh()
		}
		result, _ := p.statusOn(network)
		writeJSON(w, 200, result)
		return
	}
	var cmd phoneAccessAction
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if dec.Decode(&cmd) != nil || dec.Decode(new(any)) != io.EOF || !cmd.valid() {
		writeJSON(w, 400, map[string]string{"error": "Choose one phone action."})
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped {
		http.Error(w, "Console closing", 503)
		return
	}
	if cmd.Terminal != nil {
		if !s.localViewer(r, true) {
			http.Error(w, "Local owner required", 403)
			return
		}
		err := p.setTerminal(cmd.Device, *cmd.Terminal)
		state, _ := p.status()
		if err != nil {
			state.Error = err.Error()
			writeJSON(w, 409, state)
			return
		}
		auditPairEvent("pair.terminal", map[string]string{"device": cmd.Device, "enabled": strconv.FormatBool(*cmd.Terminal), "saved": strconv.FormatBool(cmd.Device != "" || state.TerminalError == "")})
		writeJSON(w, 200, state)
		return
	}
	status := 200
	var problem string
	switch {
	case cmd.Enabled == nil:
		if err := s.removePhones(cmd.Remove, cmd.All, false); err != nil {
			problem = "Could not remove that phone."
		}
	case !*cmd.Enabled:
		p.disarm("")
		if p.reason != "" {
			problem = p.reason
		}
		if err := s.removePhones("", false, true); err != nil {
			problem = "Phone access is off. Could not cancel unused passes."
		}
	default:
		state, n := p.status()
		switch {
		case state.Review == "":
			problem = state.Error
		case state.Review != cmd.Review:
			problem = "The network or list changed. Review the phones and try again."
		case !p.canLogin():
			problem = "System sign-in is unavailable. Phone access is off."
		case p.save(n.id) != nil:
			problem = "Cannot save phone access. Check folder permissions."
		default:
			p.allowed = n.id
			p.reason = ""
			p.applyNetwork(n)
			if p.reason != "" {
				problem = p.reason
			}
		}
	}
	state, _ := p.status()
	if problem != "" {
		status = 409
		state.Error = problem
	}
	auditPairEvent("pair.access", map[string]string{"enabled": strconv.FormatBool(state.Enabled), "result": strconv.Itoa(status), "removed": strconv.FormatBool(cmd.Enabled == nil)})
	writeJSON(w, status, state)
}

// Removing phones must not revoke the messenger peers sharing the grant.
func (s *server) removePhones(id string, all, codes bool) error {
	now := time.Now().UTC()
	return s.pairing.mutate(func(st *pairState) error {
		found := false
		for i := range st.Devices {
			d := &st.Devices[i]
			if d.Peer == nil && !codes && (all || d.ID == id) {
				d.Revoked = true
				d.RevokedAt = now
				found = true
			}
		}
		if !all && !codes && !found {
			return errors.New("phone not found")
		}
		if all || codes {
			for i := range st.Tickets {
				t := &st.Tickets[i]
				if t.Peer == nil && t.open(now) {
					t.Expires = now
				}
			}
		}
		return nil
	})
}

// net/http stops tracking upgraded sockets. Keep them until the actual
// connection closes so expiry and removal also end a live terminal.
type phoneListener struct {
	net.Listener
	sockets sync.Map
}
type phoneConnKey struct{}
type phoneConn struct {
	net.Conn
	listener *phoneListener
	terminal bool   // under phoneAccess.mu
	device   string // under phoneAccess.mu
}

func (l *phoneListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	pc := &phoneConn{Conn: c, listener: l}
	l.sockets.Store(pc, true)
	return pc, nil
}
func (c *phoneConn) Close() error {
	c.listener.sockets.Delete(c)
	return c.Conn.Close()
}
func (l *phoneListener) closeRevoked(st *pairState) {
	now := time.Now()
	l.sockets.Range(func(key, _ any) bool {
		c := key.(*phoneConn)
		if st == nil {
			c.Close()
		} else if c.device != "" {
			if d, ok := st.findDevice(c.device, now); !ok || d.Peer != nil {
				c.Close()
			}
		}
		return true
	})
}
