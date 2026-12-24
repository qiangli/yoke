package live

// One hub, every browser profile.
//
// A browser gives an extension no name for its profile, and every profile
// of every browser runs its own copy of the extension. Each copy dials
// /mux on the one well-known port and says who it is in its _hello (a
// random id it keeps per installed copy, and its browser's name). The hub
// keeps one connection per copy, numbers the copies of a browser 1, 2, 3 …
// in the order it first met them (remembered in profiles.json, so a number
// stays with its profile) and proxies: a caller names the browser and the
// profile, the hub passes the call to that connection.
//
// /ws is unchanged: the single connection of an extension that predates
// /mux. An extension that knows /mux falls back to /ws on a hub that
// answers 404 there, so either side may be the older one.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Target names one browser profile behind a hub. The zero Target is the
// hub's default: the /ws connection when there is one, else Chrome's lowest
// connected profile, else the only profile connected.
type Target struct {
	Browser string // brave, chrome or edge; "" with a Profile means chrome
	Profile int    // 1, 2, 3 …; 0 with a Browser means 1
}

// IsZero reports whether t names nothing.
func (t Target) IsZero() bool { return t.Browser == "" && t.Profile == 0 }

func (t Target) norm() Target {
	if t.IsZero() {
		return t
	}
	t.Browser = strings.ToLower(strings.TrimSpace(t.Browser))
	if t.Browser == "" || t.Browser == "chromium" {
		t.Browser = "chrome"
	}
	if t.Profile == 0 {
		t.Profile = 1
	}
	return t
}

func (t Target) String() string {
	t = t.norm()
	return t.Browser + " profile " + strconv.Itoa(t.Profile)
}

// Flags is t as `bashy browser` flags.
func (t Target) Flags() string {
	t = t.norm()
	if t.IsZero() {
		return ""
	}
	s := "--browser " + t.Browser
	if t.Profile > 1 {
		s += " --profile " + strconv.Itoa(t.Profile)
	}
	return s
}

const (
	targetBrowserParam = "hub_browser"
	targetProfileParam = "hub_profile"
)

// defaultTarget is the profile this process's hub calls go to.
var defaultTarget Target

// SetTarget sets the browser profile every later hub call of this process
// is for (`bashy browser --browser B --profile N`).
func SetTarget(t Target) { defaultTarget = t.norm() }

// HubURL is the address of a hub endpoint (path starts with "/") on port,
// for the profile SetTarget chose.
func HubURL(port int, path string) string {
	return hubURL(port, path, defaultTarget)
}

func hubURL(port int, path string, t Target) string {
	u := fmt.Sprintf("http://127.0.0.1:%d%s", port, path)
	if t.IsZero() {
		return u
	}
	q := url.Values{targetBrowserParam: {t.Browser}, targetProfileParam: {strconv.Itoa(t.Profile)}}
	return u + "?" + q.Encode()
}

// HubProfile is one browser profile a hub knows.
type HubProfile struct {
	Browser   string `json:"browser"`
	Profile   int    `json:"profile"`
	Connected bool   `json:"connected"`
	Version   string `json:"version,omitempty"`
	// Default marks the profile a call that names none reaches.
	Default bool `json:"default,omitempty"`
}

// HubProfiles asks the hub on port which browser profiles it proxies. ok is
// false when no hub answers there or it is one that predates /mux.
func HubProfiles(ctx context.Context, port int) (list []HubProfile, ok bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/hubs", port), nil)
	if err != nil {
		return nil, false
	}
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	var body struct {
		Profiles []HubProfile `json:"profiles"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&body) != nil {
		return nil, false
	}
	return body.Profiles, true
}

// Route is where a call for t goes: the hub port to use and the target to
// name there. main is the port of the proxying hub (DefaultPort when 0).
//
// A profile the hub on main knows is reached through it. Otherwise profile
// 1 of a browser falls back to that browser's own port (BrowserPort), where
// an extension that predates /mux connects; a further profile exists only
// behind a proxying hub.
func Route(ctx context.Context, main int, t Target) (int, Target, error) {
	if main == 0 {
		main = DefaultPort
	}
	t = t.norm()
	if t.IsZero() {
		return main, t, nil
	}
	own := BrowserPort(t.Browser)
	if own == 0 {
		return 0, t, fmt.Errorf("--browser %q: expected brave, chrome, edge or safari", t.Browser)
	}
	if t.Profile < 1 {
		return 0, t, fmt.Errorf("--profile %d: expected 1 or more; list the connected profiles with: bashy browser hub status", t.Profile)
	}
	known, ok := HubProfiles(ctx, main)
	if !ok {
		if t.Profile == 1 {
			return own, Target{}, nil
		}
		return 0, t, fmt.Errorf("%s needs a bashy hub on 127.0.0.1:%d and none answers there (or it is an older bashy); start one with: bashy browser hub", t, main)
	}
	for _, p := range known {
		if p.Browser == t.Browser && p.Profile == t.Profile {
			return main, t, nil
		}
	}
	if t.Profile == 1 && own != main {
		return own, Target{}, nil
	}
	return main, t, nil
}

// --- the hub's side ---

// CloseNoInstance refuses a /mux connection whose _hello names no copy.
const CloseNoInstance = 4400

// muxHelloWait bounds how long /mux waits for the _hello that says which
// profile is connecting.
var muxHelloWait = 5 * time.Second

// who names this hub in logs and errors: "edge profile 2", or "" for the
// listening hub's own /ws connection.
func (h *hub) who() string {
	if h.parent == nil {
		return ""
	}
	return Target{Browser: h.browser, Profile: h.profile}.String()
}

func (h *hub) notConnectedHint() string {
	if h.parent == nil {
		return ""
	}
	return fmt.Sprintf(". This is %s: open that profile's window; its bashy live extension reconnects by itself, unless Disconnect was pressed in its popup (then press Connect there). Other profiles: bashy browser hub status", h.who())
}

func (h *hub) subList() []*hub {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]*hub, 0, len(h.subs))
	for _, s := range h.subs {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].browser != out[j].browser {
			return out[i].browser < out[j].browser
		}
		return out[i].profile < out[j].profile
	})
	return out
}

// drop closes this hub's extension connection, if any, with code.
func (h *hub) drop(code int, reason string) {
	h.mu.Lock()
	conn := h.conn
	h.conn = nil
	h.mu.Unlock()
	if conn != nil {
		closeWithCode(conn, code, reason)
	}
}

// serve is the listening hub's handler: its own endpoints, and every
// proxied profile's.
func (h *hub) serve(w http.ResponseWriter, r *http.Request) {
	if !h.admit(w, r) {
		return
	}
	switch p := r.URL.Path; {
	case p == "/mux":
		h.handleMux(w, r)
	case p == "/hubs":
		h.handleHubs(w, r)
	case p == "/ws", p == "/health", p == "/gate":
		h.own.ServeHTTP(w, r)
	case strings.HasPrefix(p, "/sheet/"):
		// A sheet is opened by its unguessable address alone: it belongs
		// to whichever profile registered it.
		token, _, _ := strings.Cut(strings.TrimPrefix(p, "/sheet/"), "/")
		for _, s := range h.subList() {
			if _, ok := s.lookupSheet(token); ok {
				s.own.ServeHTTP(w, r)
				return
			}
		}
		h.own.ServeHTTP(w, r)
	default:
		t, err := h.pick(r)
		if err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		t.own.ServeHTTP(w, r)
	}
}

// pick is the hub a request is for: the profile it names, or the default.
func (h *hub) pick(r *http.Request) (*hub, error) {
	q := r.URL.Query()
	t := Target{Browser: q.Get(targetBrowserParam)}
	if s := q.Get(targetProfileParam); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			return nil, fmt.Errorf("live: %s=%q: expected a profile number, 1 or more", targetProfileParam, s)
		}
		t.Profile = n
	}
	return h.pickTarget(t)
}

// pickTarget is the hub for t: the profile it names, or for the zero
// Target this hub's own /ws connection when there is one, else Chrome's
// lowest connected profile, else the only profile connected.
func (h *hub) pickTarget(t Target) (*hub, error) {
	t = t.norm()
	subs := h.subList()
	if t.IsZero() {
		if h.connected() {
			return h, nil
		}
		return h.pickDefault(subs), nil
	}
	for _, s := range subs {
		if s.browser == t.Browser && s.profile == t.Profile {
			return s, nil
		}
	}
	own := BrowserName(h.port)
	if own == "" {
		own = "chrome"
	}
	// A browser's first profile that never dialed /mux is this hub's own
	// /ws connection: on that browser's port, or on a port of the user's
	// choosing, which names no browser.
	if t.Profile == 1 && (t.Browser == own || BrowserName(h.port) == "") {
		return h, nil
	}
	var have []string
	for _, s := range subs {
		state := "connected"
		if !s.connected() {
			state = "not connected"
		}
		have = append(have, fmt.Sprintf("%s (%s; bashy browser %s)", s.who(), state, Target{Browser: s.browser, Profile: s.profile}.Flags()))
	}
	known := "no profile has connected to this hub yet"
	if len(have) > 0 {
		known = "this hub knows: " + strings.Join(have, ", ")
	}
	return nil, fmt.Errorf("live: %s has never connected to the bashy hub on 127.0.0.1:%d; %s. Ask the person to add the bashy live extension in that browser profile (it connects by itself), then rerun", t, h.port, known)
}

// pickDefault is the hub for a call that names no profile. It stays with
// the profile it chose before while that one is connected, and when nothing
// is connected: a worker that restarts is gone for a moment, and the call
// waiting for it (a guard follow-up) must wait on the same profile.
func (h *hub) pickDefault(subs []*hub) *hub {
	h.mu.Lock()
	last := h.lastDefault
	h.mu.Unlock()
	choose := func(s *hub) *hub {
		h.mu.Lock()
		h.lastDefault = s
		h.mu.Unlock()
		return s
	}
	if last != nil && last.connected() {
		return last
	}
	// subs are in profile order, so the first connected Chrome is its
	// lowest connected profile: 1 unless that copy is gone.
	// With no Chrome connected it is the first connected profile of the
	// first other browser, so a machine with only Edge has a default too.
	var first *hub
	n := 0
	for _, s := range subs {
		if !s.connected() {
			continue
		}
		if s.browser == "chrome" {
			return choose(s)
		}
		if first == nil {
			first = s
		}
		n++
	}
	if first != nil {
		return choose(first)
	}
	if n == 0 && last != nil {
		return last
	}
	if n == 0 && len(subs) > 0 {
		for _, s := range subs {
			if s.browser == "chrome" {
				return s
			}
		}
		if len(subs) == 1 {
			return subs[0]
		}
	}
	return h
}

func (h *hub) handleHubs(w http.ResponseWriter, _ *http.Request) {
	list := []HubProfile{}
	subs := h.subList()
	def := h.pickDefault(subs)
	for _, s := range subs {
		list = append(list, HubProfile{Browser: s.browser, Profile: s.profile, Connected: s.connected(), Version: s.ExtVersion(), Default: s == def})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"profiles": list, "legacy_connected": h.connected(), "paused": h.isPaused()})
}

// handleMux takes one browser profile's connection: it reads the _hello
// that says which copy this is and hands the connection to that profile's
// hub. A redial by the same copy replaces its old socket.
func (h *hub) handleMux(w http.ResponseWriter, r *http.Request) {
	conn, err := h.up.Upgrade(w, r, nil)
	if err != nil {
		logWarn("live: upgrade", "error", err)
		return
	}
	if h.isPaused() {
		refuse(conn, CloseHubPaused, pausedMessage)
		return
	}
	var first wsResponse
	var hi extHello
	_ = conn.SetReadDeadline(time.Now().Add(muxHelloWait))
	for hi.Instance == "" {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			refuse(conn, CloseNoInstance, "bashy live: no _hello naming this copy arrived; update the extension: bashy browser setup live")
			return
		}
		if json.Unmarshal(raw, &first) != nil || first.ID != 0 || first.Method != "_hello" {
			continue
		}
		if json.Unmarshal(first.Result, &hi) != nil || hi.Instance == "" {
			refuse(conn, CloseNoInstance, "bashy live: the _hello names no copy; update the extension: bashy browser setup live")
			return
		}
	}
	_ = conn.SetReadDeadline(time.Time{})
	browser := strings.ToLower(strings.TrimSpace(hi.Browser))
	if BrowserPort(browser) == 0 {
		browser = "chrome"
	}
	sub := h.subFor(browser, hi.Instance)
	if !sub.adopt(conn, true, r.RemoteAddr) {
		return
	}
	sub.handleUnsolicited(first)
	// Tell the copy which profile it is, for its popup.
	if frame, err := json.Marshal(wsRequest{Method: "_profile", Params: map[string]any{"browser": sub.browser, "profile": sub.profile}}); err == nil {
		_ = sub.write(conn, frame)
	}
	go sub.readLoop(conn, r.Header.Get("Origin"))
	go sub.keepAlive(conn)
}

// subFor is the hub of one installed copy, made on first sight.
func (h *hub) subFor(browser, instance string) *hub {
	h.mu.Lock()
	defer h.mu.Unlock()
	key := browser + "\x00" + instance
	if s := h.subs[key]; s != nil {
		return s
	}
	s := newHub(h.port)
	s.parent, s.browser, s.instance = h, browser, instance
	s.reloadDir = h.reloadDir
	s.profile = profileNumber(browser, instance)
	h.subs[key] = s
	return s
}

// profilesPath records the number of every copy seen, by browser and
// instance id, beside the gate state.
func profilesPath() string { return filepath.Join(gateDir(), "profiles.json") }

// profileNumber is the number of one copy of a browser: the one recorded
// for it, or the lowest not yet taken, recorded now. A record that cannot
// be written still yields a number, good until the hub restarts.
func profileNumber(browser, instance string) int {
	all := map[string]map[string]int{}
	if b, err := os.ReadFile(profilesPath()); err == nil {
		_ = json.Unmarshal(b, &all)
	}
	if n := all[browser][instance]; n > 0 {
		return n
	}
	taken := map[int]bool{}
	for _, n := range all[browser] {
		taken[n] = true
	}
	n := 1
	for taken[n] {
		n++
	}
	if all[browser] == nil {
		all[browser] = map[string]int{}
	}
	all[browser][instance] = n
	if err := writeProfiles(all); err != nil {
		logWarn("live: record browser profile number", "error", err)
	}
	return n
}

func writeProfiles(all map[string]map[string]int) error {
	p := profilesPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return errors.New("replace " + p + ": " + err.Error())
	}
	return nil
}
