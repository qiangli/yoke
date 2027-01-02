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
// starting it is what opened a window for each page test. It knows exactly two
// programs, each from binmgr's cache: chrome-headless-shell, and Chrome for
// Testing for the five tests in fullChromeTests. Nothing here launches a
// browser; the fakes only hand back paths.
func TestDOMBrowserHelperRefusesInstalledChrome(t *testing.T) {
	v := binmgr.ChromeForTestingVersion
	installed := []string{
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		"/Applications/Chromium.app/Contents/MacOS/Chromium",
		"/Applications/Google Chrome for Testing.app/Contents/MacOS/chrome-headless-shell",
		"/Applications/Google Chrome for Testing.app/Contents/MacOS/Google Chrome for Testing",
		`C:\Program Files\Google\Chrome\Application\chrome.exe`,
		"/usr/bin/google-chrome",
		"/usr/bin/chrome",
		"/opt/chrome-linux64/chrome",
		"/cache/chrome-for-testing/1.0.0.0/chrome-linux64/chrome", // another build
		"google-chrome",                                           // chromedp's last-resort default
		"",
	}
	shells := []string{
		"/cache/chrome-headless-shell/" + v + "/chrome-headless-shell-mac-arm64/chrome-headless-shell",
		`C:\cache\chrome-headless-shell-win64\chrome-headless-shell.exe`,
	}
	fulls := []string{
		"/cache/chrome-for-testing/" + v + "/chrome-mac-arm64/Google Chrome for Testing.app/Contents/MacOS/Google Chrome for Testing",
		"/cache/chrome-for-testing/" + v + "/chrome-mac-x64/Google Chrome for Testing.app/Contents/MacOS/Google Chrome for Testing",
		"/cache/chrome-for-testing/" + v + "/chrome-linux64/chrome",
		"/cache/chrome-for-testing/" + v + "/chrome-linux-arm64/chrome",
		`C:\cache\chrome-for-testing\` + v + `\chrome-win64\chrome.exe`,
	}
	for _, tool := range []binmgr.Tool{binmgr.ChromeHeadlessShellTool(), binmgr.ChromeForTestingTool()} {
		allowed, other := shells, fulls
		if tool.Name == "chrome-for-testing" {
			allowed, other = fulls, shells
		}
		// Installed browsers, and the other program where it was not asked
		// for, are refused.
		for _, path := range append(append([]string{}, installed...), other...) {
			if err := checkPageBrowser(path, tool.Name); err == nil {
				t.Errorf("checkPageBrowser(%q, %s) accepted it", path, tool.Name)
			}
			cached := func(binmgr.Tool) (string, bool) { return path, true }
			ensure := func(context.Context, binmgr.Tool) (string, error) {
				t.Fatal("ensure called although the cache answered")
				return "", nil
			}
			if _, err := resolvePageBrowser(t.Context(), tool, cached, ensure); err == nil {
				t.Errorf("resolvePageBrowser(%s) handed out %q", tool.Name, path)
			}
		}
		for _, path := range allowed {
			if err := checkPageBrowser(path, tool.Name); err != nil {
				t.Errorf("checkPageBrowser(%q, %s) refused the managed browser: %v", path, tool.Name, err)
			}
		}

		// No cache and no download: a clear failure that names the fix, never
		// a quiet switch to an installed browser.
		missing := func(binmgr.Tool) (string, bool) { return "", false }
		offline := func(context.Context, binmgr.Tool) (string, error) { return "", errors.New("offline") }
		_, err := resolvePageBrowser(t.Context(), tool, missing, offline)
		if err == nil || !strings.Contains(err.Error(), tool.Name) || !strings.Contains(err.Error(), "BASHY_BIN_CACHE") {
			t.Errorf("failed provisioning must name %s and the fix, got %v", tool.Name, err)
		}
	}
}

// Chrome for Testing serves exactly the five tests that need it, and each of
// them exists; every other test stays on chrome-headless-shell.
func TestDOMBrowserFullChromeOnlyForFive(t *testing.T) {
	want := []string{"TestDOMChatEightTabsDoNotStall", "TestDOMHiddenTabClosesStreamAndRefreshesOnReturn",
		"TestNeedsDiscuss", "TestDOMRepairIgnoresUnloadAborts", "TestDOMGenieEditSession"}
	if len(fullChromeTests) != len(want) {
		t.Fatalf("fullChromeTests has %d names, want exactly %v", len(fullChromeTests), want)
	}
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	var src strings.Builder
	for _, name := range files {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		src.Write(data)
	}
	for _, name := range want {
		if !fullChromeTests[name] {
			t.Errorf("%s is not in fullChromeTests", name)
		}
		if !strings.Contains(src.String(), "func "+name+"(t *testing.T)") {
			t.Errorf("%s: no such test", name)
		}
	}
	if browserFor(t) != shellBrowser {
		t.Errorf("%s got Chrome for Testing", t.Name())
	}
}

// A run that must not start Chrome for Testing skips with shellOnlySkip: it
// names every test that starts it (the five and the guard below) and nothing
// that runs on chrome-headless-shell.
func TestDOMBrowserShellOnlySkip(t *testing.T) {
	re := regexp.MustCompile(shellOnlySkip)
	for name := range fullChromeTests {
		if !re.MatchString(name) {
			t.Errorf("shellOnlySkip does not skip %s", name)
		}
	}
	for _, name := range []string{"TestDOMBrowserHelperStartsChromeForTesting"} {
		if !re.MatchString(name) {
			t.Errorf("shellOnlySkip does not skip %s", name)
		}
	}
	for _, name := range []string{"TestDOMBrowserHelperStartsHeadlessShell", "TestDOMBrowserHelperRefusesInstalledChrome",
		"TestDOMBrowserFullChromeOnlyForFive", "TestDOMBrowserShellOnlySkip", "TestNeedsDiscussX"} {
		if re.MatchString(name) {
			t.Errorf("shellOnlySkip skips %s, which needs no Chrome for Testing", name)
		}
	}
}

// browserProcess reports the command name and arguments of the process behind
// a started tab.
func browserProcess(t *testing.T, tab context.Context) (comm, args string) {
	t.Helper()
	proc := chromedp.FromContext(tab).Browser.Process()
	if proc == nil {
		t.Fatal("shared browser has no process")
	}
	pid := strconv.Itoa(proc.Pid)
	out, err := exec.Command("ps", "-o", "comm=", "-p", pid).Output()
	if err != nil {
		t.Fatalf("ps %s: %v", pid, err)
	}
	all, err := exec.Command("ps", "-o", "args=", "-p", pid).Output()
	if err != nil {
		t.Fatalf("ps %s: %v", pid, err)
	}
	return strings.TrimSpace(string(out)), string(all)
}

// The browser the helper really starts is chrome-headless-shell.
func TestDOMBrowserHelperStartsHeadlessShell(t *testing.T) {
	path, _, err := shellBrowser.resolve()
	if err != nil {
		t.Fatal(err)
	}
	if err := checkPageBrowser(path, "chrome-headless-shell"); err != nil {
		t.Fatal(err)
	}
	tab, _ := newTestTab(t)
	if err := chromedp.Run(tab); err != nil {
		t.Fatal(err)
	}
	if goruntime.GOOS == "windows" {
		return
	}
	if comm, _ := browserProcess(t, tab); strings.Contains(comm, "Google Chrome") || filepath.Base(comm) != "chrome-headless-shell" {
		t.Fatalf("page-test browser process is %q, want chrome-headless-shell", comm)
	}
}

// The second program really is the managed Chrome for Testing, started with
// --headless=new. This starts the full browser: run it only where that is
// allowed (BROWSER2.run.sh runs it with the five).
func TestDOMBrowserHelperStartsChromeForTesting(t *testing.T) {
	path, _, err := fullBrowser.resolve()
	if err != nil {
		t.Fatal(err)
	}
	if err := checkPageBrowser(path, "chrome-for-testing"); err != nil {
		t.Fatal(err)
	}
	tab, cancel := fullBrowser.newTab(t)
	defer cancel()
	if err := chromedp.Run(tab); err != nil {
		t.Fatal(err)
	}
	if goruntime.GOOS == "windows" {
		return
	}
	comm, args := browserProcess(t, tab)
	base := filepath.Base(comm)
	if base != "Google Chrome for Testing" && base != "chrome" {
		t.Fatalf("full page-test browser process is %q, want Chrome for Testing", comm)
	}
	if !strings.Contains(comm, "/chrome-for-testing/") && !strings.Contains(args, "/chrome-for-testing/") {
		t.Fatalf("full page-test browser %q (%s) is not from binmgr's cache", comm, args)
	}
	if !strings.Contains(args, "--headless=new") {
		t.Fatalf("full page-test browser started without --headless=new: %s", args)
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
