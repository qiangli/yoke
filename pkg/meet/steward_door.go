package meet

// The Steward window's door (Sprint 975). The standalone server, the one
// `meet serve` listens, is otherwise reached by whoever can reach its port:
// the host check in front of it decides which page a request came from, not
// who sent it. So the door stands in front of every route, sockets and streams
// included, and admits four things and nothing else:
//
//   - the window's cookie, set by one link the opener asked for;
//   - the server's secret in a header, for a caller that read the secret file;
//   - a relayed request outpost signed;
//   - the sign-in page with what it loads, and the health probe.
//
// The secret is new at each start. It lives in the server's memory and in one
// 0600 file in the bashy home, one file per port, and nowhere else: not in an
// address, an argument list, a log, an error or a page. A restart therefore
// ends every cookie and link of the start before. The same design as the
// browser hub's gate token (pkg/browser/live/gate.go); that package is the
// hub's, so the few lines are repeated here rather than imported.

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/qiangli/yoke/pkg/coopauth"
)

const (
	// StewardTokenHeader carries the per-start secret for a caller that read
	// the secret file: the opener command, the tray, a script.
	StewardTokenHeader = "X-Bashy-Steward-Token"
	// StewardCookie is the cookie a one-time link sets. HttpOnly, so the page's
	// own code never holds it; SameSite=Strict, so no other site's page sends
	// it along.
	StewardCookie = "bashy_steward_window"
	// StewardLinkPath mints a one-time link: POST, the secret in the header.
	StewardLinkPath = "/api/steward/link"
	// StewardOpenPath redeems one: GET, the key in the query. It sets the
	// cookie and lands on the Steward app.
	StewardOpenPath = "/steward/open"
	// stewardServeAddr is where the standalone server listens unless
	// BASHY_MEET_ADDR says otherwise. The tray reads the same variable.
	stewardServeAddr = "127.0.0.1:8637"
	// stewardOutpostApp is the name outpost exposes this server under; the key
	// outpost keeps for that name signs a relayed request.
	stewardOutpostApp = "meet"
)

// stewardLinkTTL is how long a link stays good. The opener uses it at once.
// A variable only so a test can shorten it.
var stewardLinkTTL = time.Minute

// OutpostAppKeys returns the keys outpost signs relayed requests with for the
// app named, as this host's outpost config holds them: one for outpost's own
// service, one for an app the owner published under that name. The meet unit is given
// no secret of its own, so without it a relayed request could not be told from
// a local one wearing the relay's headers. webconsole supplies the reader; the
// apps console verifies outpost's stamps with the same file.
var OutpostAppKeys func(app string) [][]byte

// stewardHowToOpen names the two ways to open the window: the tray's item for
// a person, the command for an agent or a script.
const stewardHowToOpen = "Open it from the tray's Steward item, or run: bashy steward window open"

// StewardDoor is the standalone server's door. Build it with
// NewStandaloneServer; nobody constructs it by hand.
type StewardDoor struct {
	secret [32]byte
	hex    string // the secret as the file and the header carry it
	cookie string // what the browser presents: derived from the secret, never the secret
	next   http.Handler

	mu    sync.Mutex
	links []stewardLink // outstanding one-time links, keyed by their digest
	file  string        // the secret file, once announced
}

type stewardLink struct {
	sum   [32]byte
	until time.Time
}

// servingDoor is the door of the standalone server this process listens with,
// nil when it serves none. The sign-in grants the window's cookie through it.
var servingDoor atomic.Pointer[StewardDoor]

// NewStandaloneServer is the room as `meet serve` listens it: the mux behind
// the Steward window's door, the host check in front of both. The room the
// console mounts (MountOptions.Gate set) has no door; the console's own sign-in
// stands there. Call Announce once the port is bound, and Close when the
// server stops.
func NewStandaloneServer(ctx context.Context, opts MountOptions) (*StewardDoor, http.Handler, error) {
	door, err := newStewardDoor(serveMux(ctx, opts))
	if err != nil {
		return nil, nil, err
	}
	return door, hostguardStandalone(opts, door), nil
}

func newStewardDoor(next http.Handler) (*StewardDoor, error) {
	d := &StewardDoor{next: next}
	if _, err := rand.Read(d.secret[:]); err != nil {
		return nil, fmt.Errorf("meet: the Steward window needs a secret and the system gave none: %w", err)
	}
	d.hex = hex.EncodeToString(d.secret[:])
	// The cookie proves the secret without carrying it: a browser that holds
	// the cookie cannot mint links or call the server as a command would.
	mac := hmac.New(sha256.New, d.secret[:])
	mac.Write([]byte(StewardCookie))
	d.cookie = base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return d, nil
}

func (d *StewardDoor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case answersWithoutCredential(r.Method, r.URL.Path):
		d.next.ServeHTTP(w, r)
	case r.Method == http.MethodPost && r.URL.Path == StewardLinkPath:
		d.mint(w, r)
	case r.Method == http.MethodGet && r.URL.Path == StewardOpenPath:
		d.open(w, r)
	case d.admits(r):
		d.next.ServeHTTP(w, r)
	case coopauth.ArrivedViaCloud(r):
		refuseSteward(w, r, "This request says it came through the relay, but outpost's signature on it does not verify. On the meet service, set BASHY_MEET_SSO_SECRET to the key outpost keeps for its meet app.")
	default:
		refuseSteward(w, r, "This server is private to the Steward window.")
	}
}

// answersWithoutCredential is what the door lets through with none: the health
// probe the supervisor sends (it names no room and says nothing else), the
// sign-in page, and the two scripts that page loads.
func answersWithoutCredential(method, path string) bool {
	switch method + " " + path {
	case "GET /healthz", "GET /login", "POST /api/login",
		"GET /_shape/page.js", "GET /_shape/genie.js":
		return true
	}
	return false
}

// admits names the ways in past the open routes. Each is a constant-time
// compare: sameSecret hashes both sides first, so a presented value of any
// length costs the same and the refusal reads the same.
func (d *StewardDoor) admits(r *http.Request) bool {
	if coopauth.ArrivedViaCloud(r) {
		// A local program can write the relay's headers, so the relay's word
		// alone is worth nothing here: outpost's signature decides.
		return outpostSigned(r)
	}
	if h := r.Header.Get(StewardTokenHeader); h != "" && sameSecret(h, d.hex) {
		return true
	}
	if c, err := r.Cookie(StewardCookie); err == nil && sameSecret(c.Value, d.cookie) {
		return true
	}
	return false
}

// sameSecret compares two secrets without saying where they differ.
func sameSecret(presented, want string) bool {
	a, b := sha256.Sum256([]byte(presented)), sha256.Sum256([]byte(want))
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

// outpostSigned reports whether outpost's signature on a relayed request
// verifies under a key this server holds or can read.
func outpostSigned(r *http.Request) bool {
	keys := [][]byte{
		[]byte(strings.TrimSpace(os.Getenv("BASHY_MEET_SSO_SECRET"))),
		[]byte(strings.TrimSpace(os.Getenv("BASHY_MEET_KLATCH_SECRET"))),
	}
	if OutpostAppKeys != nil {
		keys = append(keys, OutpostAppKeys(stewardOutpostApp)...)
	}
	for _, key := range keys {
		if len(key) > 0 && coopauth.VerifyOutpost(r, key) {
			return true
		}
	}
	return false
}

// mint answers the opener: the secret in the header buys one link.
func (d *StewardDoor) mint(w http.ResponseWriter, r *http.Request) {
	if !coopauth.IsLoopbackAddr(r.RemoteAddr) || !sameSecret(r.Header.Get(StewardTokenHeader), d.hex) {
		refuseSteward(w, r, "A Steward window link is given only to this computer, for the server's secret.")
		return
	}
	token := make([]byte, 32)
	if _, err := rand.Read(token); err != nil {
		writeErr(w, http.StatusInternalServerError, errors.New("meet: the Steward window link could not be made; run the opener again"))
		return
	}
	sum := sha256.Sum256(token)
	d.mu.Lock()
	now := time.Now()
	kept := d.links[:0]
	for _, l := range d.links {
		if now.Before(l.until) {
			kept = append(kept, l)
		}
	}
	d.links = append(kept, stewardLink{sum: sum, until: now.Add(stewardLinkTTL)})
	d.mu.Unlock()
	// The opener's own address for this server (the host check above the door
	// made sure it is this computer's name).
	writeJSON(w, http.StatusOK, map[string]string{
		"url": "http://" + r.Host + StewardOpenPath + "?k=" + base64.RawURLEncoding.EncodeToString(token),
	})
}

// open redeems a link once: it sets the window's cookie and lands on the app.
func (d *StewardDoor) open(w http.ResponseWriter, r *http.Request) {
	if !coopauth.IsLoopbackAddr(r.RemoteAddr) || !d.take(r.URL.Query().Get("k")) {
		refuseSteward(w, r, "That link has been used, has expired, or was never issued.")
		return
	}
	// The answer carries the cookie and is good once: no cache keeps it.
	w.Header().Set("Cache-Control", "no-store")
	d.setCookie(w)
	http.Redirect(w, r, coopauth.PrefixPath(r, "/?app=steward"), http.StatusSeeOther)
}

// take reports whether the key is an outstanding link, and spends it. Every
// outstanding link is compared, so the time does not say which one matched.
func (d *StewardDoor) take(key string) bool {
	raw, err := base64.RawURLEncoding.DecodeString(key)
	if err != nil || len(raw) == 0 {
		return false
	}
	sum := sha256.Sum256(raw)
	d.mu.Lock()
	defer d.mu.Unlock()
	now, found := time.Now(), false
	kept := d.links[:0]
	for _, l := range d.links {
		if !now.Before(l.until) {
			continue
		}
		if !found && subtle.ConstantTimeCompare(sum[:], l.sum[:]) == 1 {
			found = true
			continue
		}
		kept = append(kept, l)
	}
	d.links = kept
	return found
}

// setCookie opens the window for the browser that receives this response. The
// cookie has no age of its own: it is good for exactly as long as this start
// of the server, since the secret it is derived from dies with it.
func (d *StewardDoor) setCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     StewardCookie,
		Value:    d.cookie,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}

// GrantStewardWindow opens the door for the browser that just signed in as the
// host owner: the sign-in's response also sets the window's cookie, so the
// owner's password is the second way in. It does nothing in a process that
// serves no standalone server.
func GrantStewardWindow(w http.ResponseWriter) {
	if d := servingDoor.Load(); d != nil {
		d.setCookie(w)
	}
}

// refuseSteward says why, and how the window opens. A browser navigation gets
// a page with the sign-in on it; anything else gets the one error shape.
func refuseSteward(w http.ResponseWriter, r *http.Request, why string) {
	w.Header().Set("Cache-Control", "no-store")
	if !strings.Contains(r.Header.Get("Accept"), "text/html") {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": why + " " + stewardHowToOpen})
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	_, _ = fmt.Fprintf(w, `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Steward window</title></head>
<body style="font:15px/1.5 system-ui,sans-serif;max-width:34rem;margin:12vh auto;padding:0 1.25rem">
<p>%s</p>
<p><a href="%s">Sign in as the host owner</a></p>
</body></html>`, html.EscapeString(why+" "+stewardHowToOpen), html.EscapeString(coopauth.PrefixPath(r, "/login")))
}

// stewardSecretDir is where the secret file lives: $BASHY_HOME/meet, else
// ~/.bashy/meet, the room's own directory. A variable only so a test can
// redirect it.
var stewardSecretDir = func() string {
	if h := strings.TrimSpace(os.Getenv("BASHY_HOME")); h != "" {
		return filepath.Join(h, "meet")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = "."
	}
	return filepath.Join(home, ".bashy", "meet")
}

// StewardSecretFile is the secret file of the server listening on port. One
// file per port: a second server on another port never replaces the first's.
func StewardSecretFile(port int) (string, error) {
	if port <= 0 {
		return "", fmt.Errorf("meet: the Steward window's secret file is named after the server's port, and %d is none", port)
	}
	return filepath.Join(stewardSecretDir(), fmt.Sprintf("steward-window-%d.secret", port)), nil
}

// Announce writes the secret file for the listener on port, so the opener can
// read it. Call it once the port is bound: a server that cannot bind never
// replaces the secret of the one that holds the port. The file is a new file
// every time, 0600, so one written with wider rights never survives.
func (d *StewardDoor) Announce(port int) error {
	path, err := StewardSecretFile(port)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return d.secretFileError(path, err)
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".steward-window-*.tmp")
	if err != nil {
		return d.secretFileError(path, err)
	}
	tmp := f.Name()
	if _, err := f.WriteString(d.hex + "\n"); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return d.secretFileError(path, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return d.secretFileError(path, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return d.secretFileError(path, err)
	}
	d.mu.Lock()
	d.file = path
	d.mu.Unlock()
	servingDoor.Store(d)
	return nil
}

// secretFileError names the cause and the fix, never the secret.
func (d *StewardDoor) secretFileError(path string, err error) error {
	return fmt.Errorf("meet: the Steward window's secret could not be written to %s, so no tray or opener could open it: %w", path, err)
}

// Close removes the secret file when it is still this start's, and ends the
// links this start issued. It runs when the server ends by its command's end.
// A server killed by a signal never runs it: the file then holds a dead secret
// until the next start replaces it, and nothing accepts a dead secret.
func (d *StewardDoor) Close() {
	servingDoor.CompareAndSwap(d, nil)
	d.mu.Lock()
	d.links = nil
	file := d.file
	d.file = ""
	d.mu.Unlock()
	if file == "" {
		return
	}
	if b, err := os.ReadFile(file); err == nil && strings.TrimSpace(string(b)) == d.hex {
		_ = os.Remove(file)
	}
}

// StewardServeAddr is where the standalone server listens: $BASHY_MEET_ADDR,
// else 127.0.0.1:8637. The tray reads the same variable.
func StewardServeAddr() (string, error) {
	addr := strings.TrimSpace(os.Getenv("BASHY_MEET_ADDR"))
	if addr == "" {
		addr = stewardServeAddr
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host == "" || port == "" || strings.ContainsAny(addr, "/?#@") {
		return "", fmt.Errorf("meet: BASHY_MEET_ADDR must be host:port, got %q; unset it for %s", addr, stewardServeAddr)
	}
	return addr, nil
}

// OpenStewardWindow asks the running server on addr for one link that opens
// the Steward window. It is what `bashy steward window open` does: read the
// secret file, present the secret in the header, and return the link. The
// secret is returned to nobody and appears in no error.
func OpenStewardWindow(ctx context.Context, addr string) (string, error) {
	_, portText, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("meet: the Steward window's server is named host:port, got %q: %w", addr, err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return "", fmt.Errorf("meet: the Steward window's server is named host:port, got %q", addr)
	}
	path, err := StewardSecretFile(port)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("meet: no Steward window secret at %s; it is written when the server starts: %w (start it with: bashy service enable meet)", path, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+StewardLinkPath, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set(StewardTokenHeader, strings.TrimSpace(string(b)))
	resp, err := stewardClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("meet: no Steward window server answered on %s: %w (start it with: bashy service enable meet)", addr, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("meet: the server on %s gave no Steward window link (%s); it may be another start than the one that wrote %s", addr, resp.Status, path)
	}
	var out struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&out); err != nil || !strings.HasPrefix(out.URL, "http://"+addr+StewardOpenPath+"?") {
		return "", fmt.Errorf("meet: the server on %s answered no Steward window link", addr)
	}
	return out.URL, nil
}

// stewardClient follows no redirect: a link is spent by opening it, and that
// is the window's doing, never the opener's.
var stewardClient = &http.Client{
	Timeout:       5 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}
