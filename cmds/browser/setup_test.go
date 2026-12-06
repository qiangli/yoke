package browsercmd

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/browser/live"
)

func TestSetupLiveWalksTheHumanThrough(t *testing.T) {
	// The Load-unpacked path: no store listing for this test.
	savedStore := live.ChromeWebStoreURL
	t.Cleanup(func() { live.ChromeWebStoreURL = savedStore })
	live.ChromeWebStoreURL = ""
	var opened, revealed, copied string
	saved := hooks
	t.Cleanup(func() { hooks = saved })
	hooks = setupHooks{
		openExtensions: func() error { opened = "chrome://extensions"; return nil },
		reveal:         func(dir string) error { revealed = dir; return nil },
		copyText:       func(s string) error { copied = s; return nil },
	}
	dir := filepath.Join(t.TempDir(), "ext")
	out, errOut, code := runTool(t, "setup", "live", dir)
	if code != 0 {
		t.Fatalf("setup live exit %d: %s", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, "page.js")); err != nil {
		t.Fatalf("extension not extracted: %v", err)
	}
	abs, _ := filepath.Abs(dir)
	if opened == "" || revealed != abs || copied != abs {
		t.Fatalf("desktop steps not taken: opened=%q revealed=%q copied=%q", opened, revealed, copied)
	}
	for _, want := range []string{"1. chrome://extensions", "2. drag the folder", "3. nothing more: the extension connects by itself", "opened chrome://extensions, opened the folder, copied its path"} {
		if !strings.Contains(out, want) {
			t.Fatalf("setup output lacks %q:\n%s", want, out)
		}
	}
}

func TestSetupLiveNoOpenAndBestEffort(t *testing.T) {
	// The Load-unpacked path: no store listing for this test.
	savedStore := live.ChromeWebStoreURL
	t.Cleanup(func() { live.ChromeWebStoreURL = savedStore })
	live.ChromeWebStoreURL = ""
	calls := 0
	saved := hooks
	t.Cleanup(func() { hooks = saved })
	fail := func() error { calls++; return errors.New("no desktop") }
	hooks = setupHooks{
		openExtensions: fail,
		reveal:         func(string) error { return fail() },
		copyText:       func(string) error { return fail() },
	}
	if _, errOut, code := runTool(t, "--no-open", "setup", "live", filepath.Join(t.TempDir(), "a")); code != 0 || calls != 0 {
		t.Fatalf("--no-open: exit %d, %d desktop calls (%s)", code, calls, errOut)
	}
	// Desktop failures never fail setup; the steps still print.
	out, _, code := runTool(t, "setup", "live", filepath.Join(t.TempDir(), "b"))
	if code != 0 || calls != 3 || !strings.Contains(out, "1. chrome://extensions") || strings.Contains(out, "(opened") {
		t.Fatalf("best-effort desktop steps: exit %d calls %d\n%s", code, calls, out)
	}
}

// With a store listing, setup sends the human to the store (one click, the
// store keeps it current); --unpacked keeps the developer path.
func TestSetupLiveUsesTheStoreWhenListed(t *testing.T) {
	savedHooks, savedURL := hooks, live.ChromeWebStoreURL
	t.Cleanup(func() { hooks, live.ChromeWebStoreURL = savedHooks, savedURL })
	live.ChromeWebStoreURL = "https://chromewebstore.google.com/detail/example"
	var opened string
	hooks = setupHooks{
		openExtensions: func() error { t.Fatal("store path opened chrome://extensions"); return nil },
		openURL:        func(u string) error { opened = u; return nil },
		reveal:         func(string) error { return nil },
		copyText:       func(string) error { return nil },
	}
	dir := filepath.Join(t.TempDir(), "ext")
	out, errOut, code := runTool(t, "setup", "live", dir)
	if code != 0 || opened != live.ChromeWebStoreURL || !strings.Contains(out, "1. Add to Chrome") {
		t.Fatalf("store path: exit %d opened %q\n%s%s", code, opened, out, errOut)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("store path must not extract the unpacked copy")
	}
	hooks.openExtensions = func() error { return nil }
	out, _, code = runTool(t, "--unpacked", "setup", "live", dir)
	if code != 0 || !strings.Contains(out, "1. chrome://extensions") {
		t.Fatalf("--unpacked: exit %d\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "manifest.json")); err != nil {
		t.Fatalf("--unpacked did not extract: %v", err)
	}
}

// With no hub running, pause/resume record the gate and status reads it.
func TestHubGateCommandsWithoutAHub(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	out, errb, code := runTool(t, "--live-port", "1", "hub", "pause")
	if code != 0 || !strings.Contains(out, "paused") || !strings.Contains(out, "next hub") {
		t.Fatalf("pause: exit %d out %q err %q", code, out, errb)
	}
	out, _, code = runTool(t, "--json", "--live-port", "1", "hub", "status")
	var st struct {
		State      string `json:"state"`
		HubRunning bool   `json:"hub_running"`
	}
	if code != 0 || json.Unmarshal([]byte(out), &st) != nil || st.State != "paused" || st.HubRunning {
		t.Fatalf("status: exit %d %q", code, out)
	}
	if out, _, code = runTool(t, "--live-port", "1", "hub", "resume"); code != 0 || !strings.Contains(out, ": on") {
		t.Fatalf("resume: exit %d %q", code, out)
	}
}

// --browser picks 58081 + (first letter - 'b'); --live-port wins.
func TestBrowserEdgePicksTheEdgeHubPort(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	port := func(args ...string) float64 {
		t.Helper()
		out, errb, code := runTool(t, append([]string{"--json"}, append(args, "hub", "status")...)...)
		var st map[string]any
		if code != 0 || json.Unmarshal([]byte(out), &st) != nil {
			t.Fatalf("%v: exit %d %q %q", args, code, out, errb)
		}
		return st["port"].(float64)
	}
	if p := port("--browser", "edge"); p != 58084 {
		t.Fatalf("--browser edge port = %v, want 58084", p)
	}
	if p := port("--browser", "brave"); p != 58081 {
		t.Fatalf("--browser brave port = %v, want 58081", p)
	}
	if p := port("--browser", "chrome"); p != 58082 {
		t.Fatalf("--browser chrome port = %v, want 58082", p)
	}
	if p := port("--browser", "edge", "--live-port", "59999"); p != 59999 {
		t.Fatalf("--live-port must win, got %v", p)
	}
	if p := port("--browser", "safari"); p != 58100 {
		t.Fatalf("--browser safari port = %v, want the reserved 58100", p)
	}
	if _, _, code := runTool(t, "--browser", "netscape", "hub", "status"); code != 2 {
		t.Fatalf("unknown browser: exit %d, want 2", code)
	}
}
