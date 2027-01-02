// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/binmgr"
)

// The page-test helper must refuse every installed Chrome, above all Google
// Chrome.app on macOS: chromedp falls back to it when no ExecPath is set, and
// starting it is what opened a window for each page test. Nothing here
// launches a browser; the fakes only hand back paths.
func TestDOMBrowserHelperRefusesInstalledChrome(t *testing.T) {
	for _, path := range []string{
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		"/Applications/Chromium.app/Contents/MacOS/Chromium",
		"/Applications/Google Chrome for Testing.app/Contents/MacOS/chrome-headless-shell",
		`C:\Program Files\Google\Chrome\Application\chrome.exe`,
		"/usr/bin/google-chrome",
		"google-chrome", // chromedp's last-resort default
		"",
	} {
		if err := checkHeadlessShell(path); err == nil {
			t.Errorf("checkHeadlessShell(%q) accepted a browser that is not the managed chrome-headless-shell", path)
		}
		cached := func(binmgr.Tool) (string, bool) { return path, true }
		ensure := func(context.Context, binmgr.Tool) (string, error) {
			t.Fatal("ensure called although the cache answered")
			return "", nil
		}
		if _, err := resolveHeadlessShell(t.Context(), cached, ensure); err == nil {
			t.Errorf("resolveHeadlessShell handed out %q", path)
		}
	}
	for _, path := range []string{
		"/cache/chrome-headless-shell/156/chrome-headless-shell-mac-arm64/chrome-headless-shell",
		`C:\cache\chrome-headless-shell-win64\chrome-headless-shell.exe`,
	} {
		if err := checkHeadlessShell(path); err != nil {
			t.Errorf("checkHeadlessShell(%q) refused the managed shell: %v", path, err)
		}
	}

	// No cache and no download: a clear failure that names the fix, never a
	// quiet switch to an installed browser.
	missing := func(binmgr.Tool) (string, bool) { return "", false }
	offline := func(context.Context, binmgr.Tool) (string, error) { return "", errors.New("offline") }
	_, err := resolveHeadlessShell(t.Context(), missing, offline)
	if err == nil || !strings.Contains(err.Error(), "chrome-headless-shell") || !strings.Contains(err.Error(), "BASHY_BIN_CACHE") {
		t.Errorf("failed provisioning must name chrome-headless-shell and the fix, got %v", err)
	}
}

// The browser the helper really starts is chrome-headless-shell.
func TestDOMBrowserHelperStartsHeadlessShell(t *testing.T) {
	path, _, err := headlessShellPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := checkHeadlessShell(path); err != nil {
		t.Fatal(err)
	}
	tab, _ := newTestTab(t)
	if err := chromedp.Run(tab); err != nil {
		t.Fatal(err)
	}
	if goruntime.GOOS == "windows" {
		return
	}
	proc := chromedp.FromContext(tab).Browser.Process()
	if proc == nil {
		t.Fatal("shared browser has no process")
	}
	out, err := exec.Command("ps", "-o", "comm=", "-p", strconv.Itoa(proc.Pid)).Output()
	if err != nil {
		t.Fatalf("ps %d: %v", proc.Pid, err)
	}
	comm := strings.TrimSpace(string(out))
	if strings.Contains(comm, "Google Chrome") || filepath.Base(comm) != "chrome-headless-shell" {
		t.Fatalf("page-test browser process is %q, want chrome-headless-shell", comm)
	}
}

// Every page test reaches its browser through the helper. A direct
// chromedp.NewExecAllocator with chromedp's defaults, or a chromedp.NewContext
// on a bare context (which makes chromedp allocate with its defaults), would
// start the installed Google Chrome.app again.
func TestDOMBrowserEveryAllocatorUsesHelper(t *testing.T) {
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	alloc := regexp.MustCompile(`chromedp\.NewExecAllocator\([^\n]*`)
	bare := regexp.MustCompile(`chromedp\.NewContext\((context\.Background\(\)|context\.TODO\(\)|t\.Context\(\))`)
	for _, name := range files {
		if name == "browser_shared_dom_test.go" || name == "browser_guard_dom_test.go" {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		src := string(data)
		for _, call := range alloc.FindAllString(src, -1) {
			if !strings.Contains(call, "browserOpts(t)") {
				t.Errorf("%s: %s bypasses browserOpts/newTestTab", name, call)
			}
		}
		if bare.MatchString(src) {
			t.Errorf("%s: chromedp.NewContext on a bare context allocates chromedp's default browser", name)
		}
		if strings.Contains(src, "DefaultExecAllocatorOptions") {
			t.Errorf("%s: uses chromedp.DefaultExecAllocatorOptions directly; use browserOpts(t)", name)
		}
	}
}
