// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/shape/appguard"
)

// seenMain is an app server that reports what app code can see: the caller it
// was told about and whether any trace of the key reached it or its child.
const seenMain = `package main

import (
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "child" {
		fmt.Print(strings.Contains(strings.Join(os.Environ(), "\n"), "BASHY_APP_KEY"))
		return
	}
	addr, data := os.Args[2], os.Args[4]
	note := filepath.Join(data, "note.txt")
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_ = os.WriteFile(note, []byte("written"), 0o600)
		}
		saved, _ := os.ReadFile(note)
		child, _ := exec.Command(os.Args[0], "child").Output()
		key := strings.Contains(strings.Join(os.Environ(), "\n"), "BASHY_APP_KEY") ||
			strings.Contains(strings.Join(os.Args, " "), "BASHY_APP_KEY") || r.Header.Get("X-Bashy-App-Key") != ""
		fmt.Fprintf(w, "host=%s facet=%s principal=%s groups=%s note=%s key=%t child-key=%s", r.Host,
			r.Header.Get("X-Bashy-Facet"), r.Header.Get("X-Bashy-Principal"), r.Header.Get("X-Bashy-Groups"), saved, key, child)
	})
	log.Fatal(http.ListenAndServe(addr, nil))
}
`

// rawMain answers without Go's HTTP server, so the check cannot be in it.
const rawMain = `package main

import (
	"log"
	"net"
	"os"
)

func main() {
	ln, err := net.Listen("tcp", os.Args[2])
	if err != nil {
		log.Fatal(err)
	}
	for {
		c, err := ln.Accept()
		if err != nil {
			log.Fatal(err)
		}
		_, _ = c.Read(make([]byte, 4096))
		_, _ = c.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok"))
		_ = c.Close()
	}
}
`

// guardedApp activates a version whose server main is body and returns the
// console and the app's panel.
func guardedApp(t *testing.T, body string) (*serverAppHarness, Panel, string) {
	t.Helper()
	home := t.TempDir()
	source, _, _, _, _ := serverAppSource(t, home)
	rev := commitFile(t, source, "main.go", body+"\nvar _ = version\n")
	panel := serverPanel(source)
	h := newServerAppHarness(t, home, panel)
	activateFor(t, home, "serverapp", rev, "alice")
	return h, panel, home
}

// direct sends a request straight to the app's port, not through the console.
func direct(t *testing.T, addr, method, host string, hdr map[string]string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, "http://"+addr+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	if host != "" {
		req.Host = host
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := (&http.Transport{DisableKeepAlives: true}).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func appServer(t *testing.T, h *serverAppHarness) *serverProc {
	t.Helper()
	h.s.servers.mu.Lock()
	defer h.s.servers.mu.Unlock()
	for _, p := range h.s.servers.procs {
		return p
	}
	t.Fatal("no app server is running")
	return nil
}

// startedApp serves seenMain once through the console and returns its server.
func startedApp(t *testing.T) (*serverAppHarness, Panel, *serverProc) {
	t.Helper()
	h, panel, _ := guardedApp(t, seenMain)
	if w := h.do(panel, "alice", http.MethodGet, "/serverapp/", "", nil); w.Code != http.StatusOK {
		t.Fatalf("through the console: %d %s", w.Code, w.Body)
	}
	return h, panel, appServer(t, h)
}

// refusedDirect sends each request as a read and as a write, and checks that
// both are refused with a way on and that nothing was written.
func refusedDirect(t *testing.T, addr string, cases map[string]directCase) {
	t.Helper()
	for name, tc := range cases {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			if code, body := direct(t, addr, method, tc.host, tc.hdr); code != http.StatusForbidden || !strings.Contains(body, "bashy app list") {
				t.Errorf("%s %s: %d %s", method, name, code, body)
			}
		}
	}
	if _, body := direct(t, addr, http.MethodGet, "", nil); !strings.Contains(body, "note= ") {
		t.Fatalf("a refused request wrote data: %s", body)
	}
}

type directCase struct {
	host string
	hdr  map[string]string
}

func portOf(addr string) string { return addr[strings.LastIndex(addr, ":")+1:] }

// S-56: a request through the console arrives unchanged, a public name
// included, with the caller the console knows and not the one it claims.
func TestAppServerConsoleNamesTheCaller(t *testing.T) {
	h, panel, _ := startedApp(t)
	w := h.do(panel, "alice", http.MethodGet, "http://app.example/serverapp/", "", http.Header{
		"Origin": {"https://app.example"}, "X-Bashy-Principal": {"mallory"}, appguard.KeyHeader: {"guess"}})
	if body := w.Body.String(); w.Code != http.StatusOK || !strings.Contains(body, "host=app.example") || !strings.Contains(body, "principal=alice") {
		t.Fatalf("through the console: %d %s", w.Code, body)
	}
}

// S-57
func TestAppServerDirectRequestHasNoCaller(t *testing.T) {
	_, _, p := startedApp(t)
	for name, key := range map[string]string{"no key": "", "wrong key": "guess"} {
		hdr := map[string]string{"X-Bashy-Facet": "owner", "X-Bashy-Principal": "alice", "X-Bashy-Groups": "admin"}
		if key != "" {
			hdr[appguard.KeyHeader] = key
		}
		if code, body := direct(t, p.addr, http.MethodGet, "", hdr); code != http.StatusOK || !strings.Contains(body, "facet= principal= groups= ") {
			t.Errorf("%s: caller believed: %d %s", name, code, body)
		}
	}
}

// S-58: a command, and a page opened at the address itself.
func TestAppServerAnswersThisComputer(t *testing.T) {
	_, _, p := startedApp(t)
	port := portOf(p.addr)
	for name, tc := range map[string]directCase{
		"command":      {"", nil},
		"by localhost": {"localhost:" + port, nil},
		"by IPv6":      {"[::1]:" + port, nil},
		"own page":     {"", map[string]string{"Origin": "http://" + p.addr, "Sec-Fetch-Site": "same-origin"}},
		"typed in":     {"", map[string]string{"Sec-Fetch-Site": "none"}},
	} {
		if code, body := direct(t, p.addr, http.MethodPost, tc.host, tc.hdr); code != http.StatusOK || !strings.Contains(body, "note=written") {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
}

// S-59
func TestAppServerRefusesOtherNames(t *testing.T) {
	_, _, p := startedApp(t)
	port := portOf(p.addr)
	refusedDirect(t, p.addr, map[string]directCase{
		"other name":              {"other.example:" + port, nil},
		"other name, own page":    {"other.example:" + port, map[string]string{"Origin": "http://other.example:" + port}},
		"name that looks local":   {"localhost.other.example", nil},
		"address of another host": {"192.0.2.7:" + port, nil},
	})
}

// S-60
func TestAppServerRefusesOtherPages(t *testing.T) {
	_, _, p := startedApp(t)
	other := "https://other.example"
	refusedDirect(t, p.addr, map[string]directCase{
		"another site":              {"", map[string]string{"Origin": other}},
		"another local port":        {"", map[string]string{"Origin": "http://127.0.0.1:1"}},
		"page without an origin":    {"", map[string]string{"Origin": "null"}},
		"marked, another site":      {"", map[string]string{"Sec-Fetch-Site": "cross-site"}},
		"marked, another port":      {"", map[string]string{"Sec-Fetch-Site": "same-site"}},
		"socket":                    {"", map[string]string{"Origin": other, "Connection": "Upgrade", "Upgrade": "websocket"}},
		"another site with a guess": {"", map[string]string{"Origin": other, appguard.KeyHeader: "guess"}},
	})
}

// S-62
func TestAppServerKeyStaysPrivate(t *testing.T) {
	h, panel, p := startedApp(t)
	w := h.do(panel, "alice", http.MethodGet, "/serverapp/", "", nil)
	if !strings.Contains(w.Body.String(), "key=false child-key=false") {
		t.Fatalf("the key reached app code or its child: %s", w.Body)
	}
	for k, v := range w.Header() {
		if strings.Contains(strings.Join(v, " "), p.secret) {
			t.Fatalf("the key is in the response header %s", k)
		}
	}
	if p.secret == "" || strings.Contains(p.stderr.String(), p.secret) {
		t.Fatal("the key is missing or in the server's log")
	}
}

// S-63: a server built before the check is left alone and a new one is built.
func TestAppServerOldBuildNotReused(t *testing.T) {
	h, panel, home := guardedApp(t, seenMain)
	first := h.do(panel, "alice", http.MethodGet, "/serverapp/", "", nil)
	if first.Code != http.StatusOK {
		t.Fatal(first.Body)
	}
	builds, _ := filepath.Glob(filepath.Join(home, "shape-cache", "serverapp", "*", "server*"))
	if len(builds) != 1 || !strings.HasPrefix(filepath.Base(builds[0]), appguard.Binary()) {
		t.Fatalf("want one build named %s, got %v", appguard.Binary(), builds)
	}
	ext := filepath.Ext(builds[0])
	if ext != ".exe" {
		ext = ""
	}
	old := filepath.Join(filepath.Dir(builds[0]), "server"+ext)
	if err := os.WriteFile(old, []byte("not a program"), 0o700); err != nil {
		t.Fatal(err)
	}
	h2 := newServerAppHarness(t, home, panel)
	if w := h2.do(panel, "alice", http.MethodGet, "/serverapp/", "", nil); w.Code != http.StatusOK {
		t.Fatalf("console after an update: %d %s", w.Code, w.Body)
	}
}

// S-61
func TestAppServerWithoutGuardIsNotServed(t *testing.T) {
	h, panel, _ := guardedApp(t, rawMain)
	w := h.do(panel, "alice", http.MethodGet, "/serverapp/", "", nil)
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "Fix: listen on $ADDR") {
		t.Fatalf("want a refusal that names the fix: %d %s", w.Code, w.Body)
	}
	if n := h.s.servers.running(); n != 0 {
		t.Fatalf("%d unprotected servers left running", n)
	}
}

// S-64: an app whose go.mod asks for a toolchain go keeps in its module cache is
// protected like any other.
func TestAppServerGuardWithDownloadedToolchain(t *testing.T) {
	t.Setenv("GOTOOLCHAIN", "go1.27.0")
	h, panel, _ := guardedApp(t, seenMain)
	if w := h.do(panel, "alice", http.MethodGet, "/serverapp/", "", nil); w.Code != http.StatusOK {
		t.Fatalf("through the console: %d %s", w.Code, w.Body)
	}
	if code, _ := direct(t, appServer(t, h).addr, http.MethodGet, "other.example", nil); code != http.StatusForbidden {
		t.Fatalf("foreign name: %d", code)
	}
}

// A Go version that cannot be downloaded is named, with the reason and a fix.
func TestAppServerBuildNamesTheMissingToolchain(t *testing.T) {
	h, panel, _ := guardedApp(t, seenMain)
	t.Setenv("GOTOOLCHAIN", "go1.27.99")
	t.Setenv("GOPROXY", "off")
	w := h.do(panel, "alice", http.MethodGet, "/serverapp/", "", nil)
	for _, want := range []string{"go1.27.99", "toolchain not available", "Fix: "} {
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), want) {
			t.Errorf("want %q in the refusal: %d %s", want, w.Code, w.Body)
		}
	}
}
