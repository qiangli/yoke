// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

// One browser for the whole page-test program.
//
// Every page test used to call chromedp.NewExecAllocator with chromedp's
// defaults. Those defaults set no ExecPath, so chromedp picked the installed
// "/Applications/Google Chrome.app" on macOS, and they pass the bare --headless
// flag, which current Chrome no longer treats as the old windowless mode.
// About 180 tests each started their own Google Chrome that way.
//
// Now every test gets its browser from here:
//   - the browser is always the checksum-pinned chrome-headless-shell that
//     pkg/binmgr provisions, never an installed Chrome; it has no window mode;
//   - one process serves the whole test program (closed from TestMain);
//   - each test gets a fresh browser context (own cookies, storage and cache),
//     disposed when the test ends.
//
// Tests that need launch flags of their own (host_guard_dom_test.go maps a
// host name with --host-resolver-rules) start their own process with
// browserOpts, still on chrome-headless-shell.
//
// Known limits of chrome-headless-shell (checked 2 Jan 2027, build 156): a
// tab behind another never becomes document.hidden, and history.back()
// never restores from the back/forward cache (BrowsingInstanceNotSwapped).
// Five tests depend on one of those and fail here until they get a browser
// that has them (Chrome for Testing "chrome" with --headless=new would; an
// installed Chrome.app never): TestDOMChatEightTabsDoNotStall,
// TestDOMHiddenTabClosesStreamAndRefreshesOnReturn, TestNeedsDiscuss,
// TestDOMRepairIgnoresUnloadAborts, TestDOMGenieEditSession.

package webconsole

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/binmgr"
)

// programTempDir is the temporary directory as the test program started,
// before any test changes TMPDIR.
var programTempDir = os.TempDir()

func init() {
	// TestMain moves HOME to a temporary directory, which would move
	// binmgr's default cache (<UserCacheDir>/bashy/bin) with it and fetch the
	// browser again on every run. Pin the cache to where it was before.
	if os.Getenv("BASHY_BIN_CACHE") == "" {
		if dir, err := binmgr.CacheDir(); err == nil {
			_ = os.Setenv("BASHY_BIN_CACHE", dir)
		}
	}
	afterTests = append(afterTests, closeSharedBrowser)
}

// headlessShellFix is what a failed provisioning tells the reader to do.
const headlessShellFix = "page tests use only the pinned chrome-headless-shell " + binmgr.ChromeHeadlessShellVersion +
	" from pkg/binmgr, never an installed Chrome; allow its one-time download from storage.googleapis.com, " +
	"or set BASHY_BIN_CACHE to a cache that already holds it"

// checkHeadlessShell refuses any browser that is not chrome-headless-shell.
// It is the guard that keeps Google Chrome.app (or any installed Chrome)
// from being started by a page test.
func checkHeadlessShell(path string) error {
	if path == "" {
		return fmt.Errorf("no browser path; %s", headlessShellFix)
	}
	// Either separator, so a Windows path is judged the same on every host.
	base := strings.ToLower(path[strings.LastIndexAny(path, `/\`)+1:])
	base = strings.TrimSuffix(base, ".exe")
	if strings.Contains(path, ".app/") || base != "chrome-headless-shell" {
		return fmt.Errorf("page test would start %q; %s", path, headlessShellFix)
	}
	return nil
}

// resolveHeadlessShell returns the managed browser through binmgr's cache and,
// when absent, its checksum-verified download. There is no fallback.
func resolveHeadlessShell(ctx context.Context, cached func(binmgr.Tool) (string, bool), ensure func(context.Context, binmgr.Tool) (string, error)) (string, error) {
	tool := binmgr.ChromeHeadlessShellTool()
	path, ok := cached(tool)
	if !ok {
		var err error
		if path, err = ensure(ctx, tool); err != nil {
			return "", fmt.Errorf("provision chrome-headless-shell: %v; %s", err, headlessShellFix)
		}
	}
	if err := checkHeadlessShell(path); err != nil {
		return "", err
	}
	return path, nil
}

var headlessShell struct {
	once sync.Once
	path string
	env  []string
	err  error
}

// headlessShellPath resolves the browser once per test program.
func headlessShellPath() (string, []string, error) {
	headlessShell.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		path, err := resolveHeadlessShell(ctx, binmgr.Cached, binmgr.Ensure)
		if err != nil {
			headlessShell.err = err
			return
		}
		var env []string
		if goruntime.GOOS == "linux" {
			lib, err := binmgr.PrepareChromeRuntime(ctx, path)
			if err != nil {
				headlessShell.err = fmt.Errorf("chrome-headless-shell runtime libraries: %v; %s", err, headlessShellFix)
				return
			}
			if lib != "" {
				value := lib
				if inherited := os.Getenv("LD_LIBRARY_PATH"); inherited != "" {
					value += string(os.PathListSeparator) + inherited
				}
				env = append(env, "LD_LIBRARY_PATH="+value)
			}
		}
		headlessShell.path, headlessShell.env = path, env
	})
	return headlessShell.path, headlessShell.env, headlessShell.err
}

// browserOpts builds the launch flags for a page-test browser.
//
// Chrome's own sandbox is left ON everywhere it works. On Linux it does not:
// Ubuntu 23.10+ (which is what the CI runner is) disables unprivileged user
// namespaces through AppArmor, so the zygote finds no usable sandbox and
// Chrome aborts before the first navigation — every page test failed that way
// on the Linux leg while passing on macOS and Windows.
//
// --no-sandbox is the documented workaround and is safe HERE for a reason that
// does not generalise: this browser is disposable, it is launched by the test,
// and the only thing it ever loads is the loopback console under test. The
// alternative is not a safer Linux run, it is no Linux run at all.
func browserOpts(t testing.TB) []chromedp.ExecAllocatorOption {
	t.Helper()
	path, env, err := headlessShellPath()
	if err != nil {
		t.Fatal(err)
	}
	opts := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
	opts = append(opts, chromedp.ExecPath(path))
	// chromedp's 20-second default is shorter than Chrome can occasionally
	// take to publish its DevTools endpoint on a busy shared CI runner.
	opts = append(opts, chromedp.WSURLReadTimeout(60*time.Second))
	// chrome-headless-shell has no on-device speech service. When a page asks
	// SpeechRecognition.available({processLocally}) — genie.js does on load —
	// the browser finds no binder for media.mojom.OnDeviceSpeechRecognition
	// and kills the renderer ("bad Mojo message"), so every navigation hangs.
	// Without the feature the page takes its own no-available() branch; the
	// voice tests install their own SpeechRecognition fake either way.
	opts = append(opts, chromedp.Flag("disable-blink-features", "OnDeviceWebSpeechAvailable"))
	if len(env) > 0 {
		opts = append(opts, chromedp.Env(env...))
	}
	if goruntime.GOOS == "linux" {
		opts = append(opts, chromedp.NoSandbox)
	}
	return opts
}

var sharedBrowser struct {
	mu       sync.Mutex
	root     context.Context
	stop     func()
	sockDir  string
	launches int
}

// sharedRoot returns the first tab of the program's browser, starting the
// browser on first use and again if it died.
func sharedRoot(t testing.TB) context.Context {
	t.Helper()
	sharedBrowser.mu.Lock()
	defer sharedBrowser.mu.Unlock()
	if sharedBrowser.root != nil && sharedBrowser.root.Err() == nil {
		return sharedBrowser.root
	}
	stopSharedBrowserLocked()
	opts := browserOpts(t)
	// The browser outlives the test that starts it, so its profile and
	// temporary files must not sit in that test's TempDir or a TMPDIR it set.
	// On Linux the directory is under /tmp as well: Chrome's Unix socket
	// needs a short path even when the judge supplies a long home.
	parent := programTempDir
	if goruntime.GOOS == "linux" {
		parent = "/tmp"
	}
	dir, err := os.MkdirTemp(parent, "pagetest-")
	if err != nil {
		t.Fatal(err)
	}
	sharedBrowser.sockDir = dir
	opts = append(opts, chromedp.UserDataDir(filepath.Join(dir, "profile")))
	if goruntime.GOOS == "linux" {
		opts = append(opts, chromedp.Env("TMPDIR="+dir))
	}
	alloc, stopAlloc := chromedp.NewExecAllocator(context.Background(), opts...)
	root, stopRoot := chromedp.NewContext(alloc)
	// The first Run must be on root itself: chromedp ties the browser process
	// to the context of the Run that allocates it, so a deadline-wrapped
	// context here would kill the browser when the deadline is cancelled.
	// WSURLReadTimeout in browserOpts bounds the start.
	if err := chromedp.Run(root); err != nil {
		stopRoot()
		stopAlloc()
		t.Fatalf("start the shared chrome-headless-shell: %v", err)
	}
	sharedBrowser.root = root
	sharedBrowser.stop = func() { stopRoot(); stopAlloc() }
	sharedBrowser.launches++
	return root
}

func stopSharedBrowserLocked() {
	if sharedBrowser.stop != nil {
		sharedBrowser.stop()
	}
	if sharedBrowser.sockDir != "" {
		_ = os.RemoveAll(sharedBrowser.sockDir)
	}
	sharedBrowser.root, sharedBrowser.stop, sharedBrowser.sockDir = nil, nil, ""
}

func closeSharedBrowser() {
	sharedBrowser.mu.Lock()
	defer sharedBrowser.mu.Unlock()
	stopSharedBrowserLocked()
}

// newTestTab opens a tab in a fresh browser context of the shared browser. The
// context has its own cookies and storage; tabs the test opens from it (with
// chromedp.NewContext(tab) or window.open) stay in it. The returned cancel
// closes the tab and disposes the context; it is also registered with
// t.Cleanup, so callers may ignore it.
func newTestTab(t testing.TB) (context.Context, context.CancelFunc) {
	t.Helper()
	tab, cancel := chromedp.NewContext(sharedRoot(t), chromedp.WithNewBrowserContext())
	t.Cleanup(cancel)
	return tab, cancel
}
