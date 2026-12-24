package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/qiangli/yoke/pkg/browser/visits"
)

// hub owns the websocket connection to the (one) currently-connected
// browser extension client and routes request/response pairs.
type hub struct {
	addr string
	srv  *http.Server
	up   websocket.Upgrader

	mu      sync.Mutex
	conn    *websocket.Conn // nil when no extension connected
	pending map[int64]chan wsResponse

	// wmu serializes websocket writes: calls and the keepalive ping share
	// the connection, and gorilla allows one concurrent writer.
	wmu sync.Mutex

	// Populated by the extension's `_hello` frame on connect.
	extVersion     string
	extMethods     []string
	extPermissions []string
	extInstallType string

	// helloReceived is closed when the current connection's `_hello`
	// frame has been parsed. Re-created on every handleWS, so each
	// reconnect starts a fresh handshake.
	helloReceived chan struct{}

	// sheets maps a copy-sheet token to its registration (see sheets.go);
	// served holds the sheet secret values handed out, for redaction.
	sheets map[string]*sheetReg
	served map[string]bool

	// port and gate: the logical on/off gate (see gate.go), loaded at start.
	port int
	gate GateState

	// refusedLogged keeps a refused profile's retries from repeating the
	// refusal line; reset when the connection changes.
	refusedLogged bool

	// lastTabURL is the URL the extension last reported. Surfaced in the
	// "extension not connected" error so a fresh agent can re-attach.
	lastTabURL string

	nextID atomic.Int64

	// reloadDir is the unpacked-extension folder the hub refreshes
	// before asking a stale extension to reload itself; reloaded
	// remembers versions already asked, so a folder that still holds
	// the old copy cannot cause a reload loop.
	reloadDir string
	reloaded  map[string]bool

	// shapeMu keeps Shape deliveries in the order pressed (see shape.go).
	shapeMu sync.Mutex

	// own serves this hub's endpoints. The hub that listens also proxies:
	// subs are the browser profiles that dialed /mux, each a hub of its
	// own with no listener (see mux.go). parent, browser, profile and
	// instance are set on those.
	own  *http.ServeMux
	subs map[string]*hub
	// lastDefault is the profile a call naming none last went to.
	lastDefault *hub
	parent      *hub
	browser     string
	profile     int
	instance    string
}

func newHub(port int) *hub {
	h := &hub{
		port:      port,
		addr:      fmt.Sprintf("127.0.0.1:%d", port),
		up:        websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}, // admit checked it
		pending:   make(map[int64]chan wsResponse),
		reloadDir: DefaultExtractDir(),
		reloaded:  make(map[string]bool),
		subs:      make(map[string]*hub),
	}
	h.own = h.routes()
	return h
}

// start binds the listener and spawns the http.Server in the
// background. Returns an error if the port is already in use.
func (h *hub) start(ctx context.Context) error {
	ln, err := net.Listen("tcp", h.addr)
	if err != nil {
		return fmt.Errorf("live: bind %s: %w (pass --port to pick a different one)", h.addr, err)
	}
	h.mu.Lock()
	h.gate = loadGate(h.port)
	h.mu.Unlock()
	// Create the gate control token now: its controllers (the tray, which
	// only reads it, and `bashy browser hub pause|resume`) need it to exist
	// before the first change, and the hub is the one that owns it.
	if _, err := ControlToken(); err != nil {
		logWarn("live: gate control token", "error", err)
	}
	h.srv = &http.Server{Handler: http.HandlerFunc(h.serve), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := h.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logWarn("live: http.Server.Serve", "error", err)
		}
	}()
	logInfo("live: listening for extension", "addr", h.addr)
	return nil
}

// routes are the endpoints of one hub: the listening one's own, and each
// proxied profile's, reached through serve.
func (h *hub) routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", h.handleWS)
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	// /connected reports whether the extension's websocket is up without
	// poking the extension itself. Used by `bashy browser doctor`.
	mux.HandleFunc("/connected", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		ver := h.ExtVersion()
		methods := h.ExtMethods()
		stale := ver != "" && versionLess(ver, LiveExtensionMinVersion)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"connected":     h.connected(),
			"version":       ver,
			"methods_count": len(methods),
			"min_version":   LiveExtensionMinVersion,
			"stale":         stale,
			"install_type":  h.ExtInstallType(),
			"paused":        h.isPaused(),
		})
	})
	// /dispatch is the cross-process bridge: a client in a separate
	// process POSTs a {method, params} JSON here instead of binding its
	// own hub. The hub owner forwards over the websocket and returns the
	// extension's response synchronously. 30s ceiling per call.
	mux.HandleFunc("/dispatch", h.handleDispatch)
	mux.HandleFunc("/gate", h.handleGate)
	mux.HandleFunc("/sheet", h.handleSheetRegister)
	mux.HandleFunc("/sheet/", h.handleSheet)
	return mux
}

func (h *hub) stop(ctx context.Context) error {
	h.mu.Lock()
	if h.conn != nil {
		_ = h.conn.Close()
		h.conn = nil
	}
	srv := h.srv
	h.mu.Unlock()
	for _, s := range h.subList() {
		s.drop(websocket.CloseGoingAway, "the bashy hub is stopping")
	}
	if srv != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
	return nil
}

func (h *hub) handleWS(w http.ResponseWriter, r *http.Request) {
	conn, err := h.up.Upgrade(w, r, nil)
	if err != nil {
		logWarn("live: upgrade", "error", err)
		return
	}
	// Each Chrome profile runs its own copy of the extension and keeps
	// reconnecting by itself. If an automatic reconnect could replace the
	// live connection, two profiles would evict each other every second
	// (todo 105a358a). So only an explicit popup Connect (?takeover=1)
	// replaces it; any other dial is refused while a connection is up.
	takeover := r.URL.Query().Get("takeover") == "1" && fromExtension(r)
	if h.isPaused() {
		refuse(conn, CloseHubPaused, pausedMessage)
		return
	}
	if !h.adopt(conn, takeover, r.RemoteAddr) {
		return
	}
	go h.readLoop(conn, r.Header.Get("Origin"))
	go h.keepAlive(conn)
}

// adopt makes conn this hub's extension connection. With a connection
// already up it refuses conn (and reports false) unless takeover is set.
func (h *hub) adopt(conn *websocket.Conn, takeover bool, remote string) bool {
	h.mu.Lock()
	if h.conn != nil && !takeover {
		logOnce := !h.refusedLogged
		h.refusedLogged = true
		h.mu.Unlock()
		refuse(conn, CloseHubBusy, "another browser profile is connected; press Connect in this profile to take over")
		if logOnce {
			logInfo("live: refused extension: another browser profile is connected (press Connect in the wanted profile's popup to take it over)",
				"remote", remote)
		}
		return false
	}
	if h.conn != nil {
		closeWithCode(h.conn, CloseTakenOver, "another browser profile took over the hub")
	}
	h.refusedLogged = false
	h.conn = conn
	h.extVersion = ""
	h.extMethods = nil
	h.extPermissions = nil
	h.extInstallType = ""
	h.helloReceived = make(chan struct{})
	h.mu.Unlock()
	logInfo("live: extension connected", "remote", remote, "takeover", takeover, "profile", h.who())
	return true
}

// Close codes the hub sends to an extension it will not keep. The
// extension backs off on either instead of redialing at once.
const (
	CloseHubBusy   = 4409 // refused: another profile holds the hub
	CloseTakenOver = 4410 // replaced: another profile pressed Connect
)

func closeWithCode(conn *websocket.Conn, code int, reason string) {
	_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(time.Second))
	_ = conn.Close()
}

// refuse closes a connection the hub never took, with code. The extension
// sends its _hello as soon as the socket opens; closing with that unread
// resets the connection, and on Windows a reset discards the close frame
// before the extension reads it, so the code (paused, busy) is lost. So
// refuse reads what the peer sent, up to its answering close, first.
func refuse(conn *websocket.Conn, code int, reason string) {
	_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(time.Second))
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			break
		}
	}
	_ = conn.Close()
}

// HubPingInterval paces the hub's keepalive frames. Chrome stops an MV3
// service worker after ~30s without an extension event, and the
// extension's own keepalive alarm is clamped to 30s, so on its own it can
// lose that race — typically while the hub is waiting on the human
// operator (the guard's dialog), which is exactly when the next call is the
// one that must land. A frame the hub sends is an event that resets the
// worker's idle timer. A variable only so tests can shorten it.
var HubPingInterval = 20 * time.Second

// keepAlive sends {"id":0,"method":"_ping"} (which every extension
// version ignores) on conn until it is replaced or closed.
func (h *hub) keepAlive(conn *websocket.Conn) {
	t := time.NewTicker(HubPingInterval)
	defer t.Stop()
	ping, _ := json.Marshal(wsRequest{Method: "_ping"})
	for range t.C {
		h.mu.Lock()
		current := h.conn == conn
		h.mu.Unlock()
		if !current || h.write(conn, ping) != nil {
			return
		}
	}
}

func (h *hub) write(conn *websocket.Conn, raw []byte) error {
	h.wmu.Lock()
	defer h.wmu.Unlock()
	return conn.WriteMessage(websocket.TextMessage, raw)
}

// GuardReconnectWait bounds how long a guard follow-up (guard_fill,
// guard_focus) waits for the extension to be connected and handshaken.
// Those calls come after the operator answered a dialog; in that window
// the worker may have been stopped or hot-reloaded and be reconnecting,
// and failing the operator's answer for a gap of a second would stop the
// form. A variable only so tests can shorten it.
var GuardReconnectWait = 15 * time.Second

// awaitExtension waits (bounded by d and ctx) until an extension is
// connected and its _hello parsed.
func (h *hub) awaitExtension(ctx context.Context, d time.Duration) {
	deadline := time.Now().Add(d)
	for {
		h.mu.Lock()
		ok := h.conn != nil && h.extVersion != ""
		h.mu.Unlock()
		if ok || time.Now().After(deadline) || ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// guardFollowUp reports whether method continues the guard's human path.
func guardFollowUp(method string) bool {
	return method == fillMethod || method == focusMethod
}

// readLoop routes conn's frames; origin is its handshake's Origin header,
// which decides whether a `shape` frame is believed.
func (h *hub) readLoop(conn *websocket.Conn, origin string) {
	defer func() {
		h.mu.Lock()
		if h.conn == conn {
			h.conn = nil
			h.refusedLogged = false
		}
		// Fail any in-flight requests for this connection.
		for id, ch := range h.pending {
			ch <- wsResponse{ID: id, Error: "extension disconnected"}
			delete(h.pending, id)
		}
		h.mu.Unlock()
		_ = conn.Close()
		logInfo("live: extension disconnected")
	}()

	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var resp wsResponse
		if err := json.Unmarshal(raw, &resp); err != nil {
			logWarn("live: bad response from extension", "raw", string(raw), "error", err)
			continue
		}
		// Visits terminate here. Never reply, deliver to Shape or include
		// the address or title in a hub diagnostic or connected status.
		if resp.ID == 0 && resp.Method == "_visit" {
			var v struct{ Address, Title string }
			if extensionOrigin(origin) && json.Unmarshal(resp.Result, &v) == nil {
				if visits.Record("", v.Address, v.Title) != nil {
					logWarn("live: cannot save a visit; check write access to the private shape directory")
				}
			}
			continue
		}
		if resp.ID == 0 && resp.Method == shapeMethod {
			go h.handleShape(conn, origin, resp.Result)
			continue
		}
		if resp.ID == 0 && resp.Method == shapeHandoffMethod {
			go h.handleShapeHandoff(conn, origin, resp.Result)
			continue
		}
		if resp.ID == 0 && resp.Method != "" {
			h.handleUnsolicited(resp)
			continue
		}
		h.mu.Lock()
		ch, ok := h.pending[resp.ID]
		if ok {
			delete(h.pending, resp.ID)
		}
		h.mu.Unlock()
		if ok {
			ch <- resp
		}
	}
}

func (h *hub) handleUnsolicited(resp wsResponse) {
	if resp.Method != "_hello" {
		return
	}
	var hi extHello
	if err := json.Unmarshal(resp.Result, &hi); err != nil {
		logWarn("live: bad _hello payload", "error", err)
		return
	}
	h.mu.Lock()
	firstHello := h.extVersion == ""
	h.extVersion = hi.Version
	h.extMethods = hi.Methods
	h.extPermissions = hi.Permissions
	h.extInstallType = hi.InstallType
	hr := h.helloReceived
	h.mu.Unlock()
	if firstHello && hr != nil {
		close(hr)
	}
	logInfo("live: extension hello", "version", hi.Version, "methods", len(hi.Methods), "install_type", hi.InstallType)
	if dir, ok := h.planReload(hi); ok {
		go h.hotReload(dir, hi.Version)
	}
}

// planReload decides whether a connecting extension is older than the
// one this binary ships AND can reload itself (it advertises
// "reload"; 0.8.0+). Once per version per hub, so a folder that still
// holds the old copy cannot cause a loop.
func (h *hub) planReload(hi extHello) (string, bool) {
	want := EmbeddedVersion()
	if hi.Version == "" || want == "" || !versionLess(hi.Version, want) {
		return "", false
	}
	// Only an unpacked copy runs the folder the hub refreshes. A store
	// install is updated by the store; reloading it would just restart the
	// same version (todo b4e290d6).
	if hi.InstallType != "" && hi.InstallType != "development" {
		logInfo("live: extension is older than this bashy; the store updates it",
			"version", hi.Version, "shipped", want, "install_type", hi.InstallType)
		return "", false
	}
	if !slices.Contains(hi.Methods, "reload") {
		logInfo("live: extension is older than this bashy and cannot self-reload; reload it once at chrome://extensions",
			"version", hi.Version, "shipped", want)
		return "", false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.reloaded[hi.Version+"|"+hi.Instance] {
		logWarn("live: extension still stale after a reload; it was loaded from another folder — run `bashy browser setup live`",
			"version", hi.Version, "shipped", want)
		return "", false
	}
	h.reloaded[hi.Version+"|"+hi.Instance] = true
	return h.reloadDir, true
}

// hotReload refreshes the unpacked folder and asks the extension to
// chrome.runtime.reload(); it reconnects by itself with the new code.
func (h *hub) hotReload(dir, from string) {
	if dir != "" {
		if wrote, err := RefreshIfStale(dir); err != nil {
			logWarn("live: refresh extension folder", "dir", dir, "error", err)
		} else if wrote {
			logInfo("live: refreshed extension folder", "dir", dir)
		}
	}
	h.mu.Lock()
	old := h.conn
	h.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err := h.call(ctx, "reload", nil)
	logInfo("live: asked extension to reload", "from", from, "to", EmbeddedVersion(), "ack_error", err)
	if err != nil || old == nil {
		return
	}
	// The reloading worker redials without ?takeover; release its old
	// socket now so that dial is not refused as another profile.
	h.mu.Lock()
	if h.conn == old {
		h.conn = nil
		h.refusedLogged = false
	}
	h.mu.Unlock()
	_ = old.Close()
}

// ExtVersion returns the version reported by the extension's _hello
// frame, or "" if no _hello has been received (older extension).
func (h *hub) ExtVersion() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.extVersion
}

// ExtInstallType returns the connected extension's install type
// ("development" for Load unpacked, "normal" for a store install), or ""
// before its _hello or from an extension older than 0.11.0.
func (h *hub) ExtInstallType() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.extInstallType
}

// ExtMethods returns the dispatch table reported by the extension's
// _hello frame; empty for older extensions.
func (h *hub) ExtMethods() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.extMethods == nil {
		return nil
	}
	out := make([]string, len(h.extMethods))
	copy(out, h.extMethods)
	return out
}

// LastTabURL returns the most recent URL the extension reported.
func (h *hub) LastTabURL() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lastTabURL
}

// RecordLastTab updates the last-known tab URL.
func (h *hub) RecordLastTab(url string) {
	if url == "" {
		return
	}
	h.mu.Lock()
	h.lastTabURL = url
	h.mu.Unlock()
}

// awaitHello blocks until the extension's `_hello` frame is parsed for
// the current connection, the ctx deadline expires, or
// LiveHandshakeTimeout elapses.
func (h *hub) awaitHello(ctx context.Context) error {
	h.mu.Lock()
	ver := h.extVersion
	ch := h.helloReceived
	h.mu.Unlock()
	if ver != "" {
		return nil
	}
	if ch == nil {
		return errors.New("live: extension connection missing handshake channel")
	}
	timer := time.NewTimer(LiveHandshakeTimeout)
	defer timer.Stop()
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return errors.New("live: extension did not send _hello within 3s — likely an older extension. " +
			"Reload it at chrome://extensions, or run: bashy browser setup live")
	}
}

// call sends a request and waits for the matching response or ctx
// cancellation. Gated by awaitHello so we never dispatch against a
// pre-handshake extension.
func (h *hub) call(ctx context.Context, method string, params map[string]any) (wsResponse, error) {
	if h.isPaused() {
		return wsResponse{}, errors.New(pausedMessage)
	}
	if guardFollowUp(method) {
		h.awaitExtension(ctx, GuardReconnectWait)
	}
	h.mu.Lock()
	conn := h.conn
	lastTab := h.lastTabURL
	h.mu.Unlock()
	if conn == nil {
		return wsResponse{}, errors.New(notConnectedError(lastTab) + h.notConnectedHint())
	}
	if err := h.awaitHello(ctx); err != nil {
		return wsResponse{}, err
	}

	id := h.nextID.Add(1)
	req := wsRequest{ID: id, Method: method, Params: params}
	raw, err := json.Marshal(req)
	if err != nil {
		return wsResponse{}, err
	}

	ch := make(chan wsResponse, 1)
	h.mu.Lock()
	h.pending[id] = ch
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.pending, id)
		h.mu.Unlock()
	}()

	if err := h.write(conn, raw); err != nil {
		return wsResponse{}, fmt.Errorf("live: write: %w", err)
	}

	select {
	case resp := <-ch:
		resp.Result = h.redactServed(resp.Result)
		return resp, nil
	case <-ctx.Done():
		return wsResponse{}, ctx.Err()
	}
}

// connected reports whether an extension is currently attached.
func (h *hub) connected() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.conn != nil
}

// notConnectedError builds the user-facing "extension not connected"
// message with as much actionable context as we have.
func notConnectedError(lastTab string) string {
	base := "live: extension not connected. " +
		"(a) reload at chrome://extensions if recently updated; " +
		"(b) open the popup on your target tab and click Connect; " +
		"(c) first-time setup: bashy browser setup live"
	if lastTab != "" {
		base += " — last tab: " + lastTab
	}
	return base
}

// handleDispatch is the cross-process forwarder. Body:
//
//	{"method": "navigate", "params": {"url": "..."}}
//
// Response:
//
//	{"result": {...}}        // success
//	{"error":  "..."}        // failure (HTTP 200 with error field)
//
// Returns 503 when no extension is currently connected.
func (h *hub) handleDispatch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, fmt.Sprintf("bad json: %v", err), http.StatusBadRequest)
		return
	}
	if req.Method == "" {
		http.Error(w, "method required", http.StatusBadRequest)
		return
	}
	if h.isPaused() {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"error": pausedMessage})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	// The sensitive-input guard holds at the hub too: a client that
	// skipped bashy's gate (an older binary, a raw POST) cannot carry a
	// guarded value through, nor type into an extension without the
	// page-side field check.
	if msg := h.guardDispatch(ctx, req.Method, req.Params); msg != "" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"error": msg})
		return
	}

	resp, err := h.call(ctx, req.Method, req.Params)
	if req.Method == fillMethod {
		// The client's outcome is generic; the hub's log says why, by code.
		cerr := err
		if cerr == nil && resp.Error != "" {
			cerr = errors.New(resp.Error)
		}
		var verr error
		if cerr == nil {
			_, verr = fillVerdict(resp.Result)
		}
		if cause := fillCause(resp.Result, cerr, verr); cause != "" {
			logWarn("live: guard_fill failed", "cause", cause, "via", "dispatch")
		}
	}
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"result": resp.Result,
		"error":  resp.Error,
	})
}
