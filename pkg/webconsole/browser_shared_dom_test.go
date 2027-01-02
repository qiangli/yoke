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
// The five tests in fullChromeTests depend on one of those. They, and only
// they, get the second allowed program: the checksum-pinned Chrome for
// Testing "chrome" of the same build (binmgr.ChromeForTestingTool), started
// with --headless=new so it opens no window. It has its own shared process.
// An installed Chrome (Google Chrome.app) is never started.

package webconsole

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/target"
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
	afterTests = append(afterTests, func() { shellBrowser.close(); fullBrowser.close() })
}

// fullChromeTests are the only tests that get Chrome for Testing instead of
// chrome-headless-shell, by top-level test name.
var fullChromeTests = map[string]bool{
	"TestDOMChatEightTabsDoNotStall":                   true, // hidden tabs
	"TestDOMHiddenTabClosesStreamAndRefreshesOnReturn": true, // hidden tabs
	"TestNeedsDiscuss":                                 true, // hidden tab
	"TestDOMRepairIgnoresUnloadAborts":                 true, // back/forward cache
	"TestDOMGenieEditSession":                          true, // back/forward cache
}

// shellOnlySkip is the -test.skip pattern for a run that must not start
// Chrome for Testing (a run with chrome-headless-shell only, such as on a
// machine where the full browser may not be started): the five tests in
// fullChromeTests and the guard test that starts Chrome for Testing.
//
//	go test -tags verifydom ./pkg/webconsole -skip '<shellOnlySkip>'
const shellOnlySkip = `^(TestDOMChatEightTabsDoNotStall|TestDOMHiddenTabClosesStreamAndRefreshesOnReturn|TestNeedsDiscuss|` +
	`TestDOMRepairIgnoresUnloadAborts|TestDOMGenieEditSession|TestDOMBrowserHelperStartsChromeForTesting)$`

// pageBrowser is one of the two programs a page test may start, with its one
// shared process for the test program.
type pageBrowser struct {
	name string // binmgr tool name, also the program checkPageBrowser allows
	tool func() binmgr.Tool

	once sync.Once
	path string
	env  []string
	err  error

	mu       sync.Mutex
	out      *tailBuffer // the running process's own output, last part
	root     context.Context
	stop     func()
	sockDir  string
	launches int
}

var (
	shellBrowser = &pageBrowser{name: "chrome-headless-shell", tool: binmgr.ChromeHeadlessShellTool}
	fullBrowser  = &pageBrowser{name: "chrome-for-testing", tool: binmgr.ChromeForTestingTool}
)

// browserFor picks the program for a test: Chrome for Testing for the names
// in fullChromeTests (and their subtests), chrome-headless-shell otherwise.
func browserFor(t testing.TB) *pageBrowser {
	if fullChromeTests[strings.SplitN(t.Name(), "/", 2)[0]] {
		return fullBrowser
	}
	return shellBrowser
}

// pageBrowserFix is what a failed provisioning tells the reader to do.
func pageBrowserFix(name string) string {
	return "page tests use only the pinned " + name + " " + binmgr.ChromeHeadlessShellVersion +
		" from pkg/binmgr, never an installed Chrome; allow its one-time download from storage.googleapis.com, " +
		"or set BASHY_BIN_CACHE to a cache that already holds it"
}

// chromeForTestingPath matches the managed Chrome for Testing entrypoints
// inside binmgr's cache (<cache>/chrome-for-testing/<version>/...).
var chromeForTestingPath = regexp.MustCompile(`/chrome-for-testing/` + regexp.QuoteMeta(binmgr.ChromeForTestingVersion) +
	`/(chrome-mac-(arm64|x64)/Google Chrome for Testing\.app/Contents/MacOS/Google Chrome for Testing|chrome-(linux64|linux-arm64)/chrome|chrome-win64/chrome\.exe)$`)

// checkPageBrowser refuses every browser but the two allowed programs: the
// managed chrome-headless-shell and the managed Chrome for Testing, and each
// only where it was asked for (want is the tool name). It is the guard that
// keeps Google Chrome.app (or any installed Chrome) from being started by a
// page test.
func checkPageBrowser(path, want string) error {
	if path == "" {
		return fmt.Errorf("no browser path; %s", pageBrowserFix(want))
	}
	// Either separator, so a Windows path is judged the same on every host.
	norm := strings.ReplaceAll(path, `\`, "/")
	base := strings.TrimSuffix(strings.ToLower(norm[strings.LastIndex(norm, "/")+1:]), ".exe")
	var ok bool
	switch want {
	case "chrome-headless-shell":
		ok = base == "chrome-headless-shell" && !strings.Contains(norm, ".app/")
	case "chrome-for-testing":
		ok = chromeForTestingPath.MatchString(norm)
	}
	if !ok {
		return fmt.Errorf("page test would start %q as %s; %s", path, want, pageBrowserFix(want))
	}
	return nil
}

// resolvePageBrowser returns the managed browser through binmgr's cache and,
// when absent, its checksum-verified download. There is no fallback.
func resolvePageBrowser(ctx context.Context, tool binmgr.Tool, cached func(binmgr.Tool) (string, bool), ensure func(context.Context, binmgr.Tool) (string, error)) (string, error) {
	path, ok := cached(tool)
	if !ok {
		var err error
		if path, err = ensure(ctx, tool); err != nil {
			return "", fmt.Errorf("provision %s: %v; %s", tool.Name, err, pageBrowserFix(tool.Name))
		}
	}
	if err := checkPageBrowser(path, tool.Name); err != nil {
		return "", err
	}
	return path, nil
}

// resolve finds the browser once per test program.
func (b *pageBrowser) resolve() (string, []string, error) {
	b.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		path, err := resolvePageBrowser(ctx, b.tool(), binmgr.Cached, binmgr.Ensure)
		if err != nil {
			b.err = err
			return
		}
		var env []string
		if goruntime.GOOS == "linux" {
			lib, err := binmgr.PrepareChromeRuntime(ctx, path)
			if err != nil {
				b.err = fmt.Errorf("%s runtime libraries: %v; %s", b.name, err, pageBrowserFix(b.name))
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
		b.path, b.env = path, env
	})
	return b.path, b.env, b.err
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
	return browserFor(t).opts(t)
}

func (b *pageBrowser) opts(t testing.TB) []chromedp.ExecAllocatorOption {
	t.Helper()
	path, env, err := b.resolve()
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
	if b == fullBrowser {
		// The full browser has a window mode; --headless=new is the
		// windowless one (the bare --headless from chromedp's defaults is
		// not, from Chrome 132 on). No keychain and no password store, so it
		// never asks the owner for a password.
		opts = append(opts,
			chromedp.Flag("headless", "new"),
			chromedp.Flag("use-mock-keychain", true),
			chromedp.Flag("password-store", "basic"))
	}
	return opts
}

// sharedRoot returns the first tab of the test's browser program, starting
// it on first use and again if it died.
func sharedRoot(t testing.TB) context.Context {
	t.Helper()
	return browserFor(t).sharedRoot(t)
}

func (b *pageBrowser) sharedRoot(t testing.TB) context.Context {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.root != nil && b.root.Err() == nil {
		return b.root
	}
	if b.launches > 0 {
		t.Logf("the shared %s stopped (%v); starting it again. Its last output:\n%s", b.name, b.root.Err(), b.lastOutput())
	}
	b.stopLocked()
	opts := b.opts(t)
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
	b.sockDir = dir
	opts = append(opts, chromedp.UserDataDir(filepath.Join(dir, "profile")))
	if goruntime.GOOS == "linux" {
		opts = append(opts, chromedp.Env("TMPDIR="+dir))
	}
	b.out = &tailBuffer{max: 4096}
	opts = append(opts, chromedp.CombinedOutput(b.out))
	alloc, stopAlloc := chromedp.NewExecAllocator(context.Background(), opts...)
	root, stopRoot := chromedp.NewContext(alloc)
	// The first Run must be on root itself: chromedp ties the browser process
	// to the context of the Run that allocates it, so a deadline-wrapped
	// context here would kill the browser when the deadline is cancelled.
	// WSURLReadTimeout in browserOpts bounds the start.
	if err := chromedp.Run(root); err != nil {
		stopRoot()
		stopAlloc()
		t.Fatalf("start the shared %s: %v", b.name, err)
	}
	if b == fullBrowser {
		// Chrome for Testing quits when its last window closes, and each
		// test's browser context closes its own window when it ends. One
		// kept window (no test closes it) keeps the process for the next
		// test. With --headless=new it is never shown.
		ctx, cancel := context.WithTimeout(root, 30*time.Second)
		_, err := target.CreateTarget("about:blank").WithNewWindow(true).Do(cdp.WithExecutor(ctx, chromedp.FromContext(root).Browser))
		cancel()
		if err != nil {
			stopRoot()
			stopAlloc()
			t.Fatalf("kept window of the shared %s: %v", b.name, err)
		}
	}
	b.root = root
	b.stop = func() { stopRoot(); stopAlloc() }
	b.launches++
	return root
}

func (b *pageBrowser) stopLocked() {
	if b.stop != nil {
		b.stop()
	}
	if b.sockDir != "" {
		_ = os.RemoveAll(b.sockDir)
	}
	b.root, b.stop, b.sockDir = nil, nil, ""
}

// lastOutput is the end of the running (or last) process's own output.
func (b *pageBrowser) lastOutput() string {
	if b.out == nil {
		return ""
	}
	return b.out.String()
}

func (b *pageBrowser) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stopLocked()
}

// newTestTab opens a tab in a fresh browser context of the test's shared
// browser. The context has its own cookies and storage; tabs the test opens
// from it (with chromedp.NewContext(tab) or window.open) stay in it. The
// returned cancel closes the tab and disposes the context; it is also
// registered with t.Cleanup, so callers may ignore it.
func newTestTab(t testing.TB) (context.Context, context.CancelFunc) {
	t.Helper()
	tab, cancel := browserFor(t).newTab(t)
	t.Cleanup(cancel)
	return tab, cancel
}

// newTab opens a tab in a fresh browser context of this program's shared
// process. The returned cancel closes the tab and disposes the context; it
// may be called more than once.
//
// Chrome for Testing with --headless=new keeps windows: a browser context
// has none until a tab is opened in a new window, and Target.createTarget
// without newWindow then fails with "Failed to open new tab - no browser is
// open" (chromedp's own WithNewBrowserContext never sets it). So for the
// full browser the helper creates the context and its first tab itself, in
// a new (invisible) window. Tabs the test opens later from this tab land in
// the same context and window, where they can be behind one another, which
// is what the five need. chrome-headless-shell has no windows and keeps
// chromedp's way.
func (b *pageBrowser) newTab(t testing.TB) (context.Context, context.CancelFunc) {
	t.Helper()
	root := b.sharedRoot(t)
	if b != fullBrowser {
		return chromedp.NewContext(root, chromedp.WithNewBrowserContext())
	}
	browser := chromedp.FromContext(root).Browser
	ctx, cancel := context.WithTimeout(root, 30*time.Second)
	defer cancel()
	exec := cdp.WithExecutor(ctx, browser)
	id, err := target.CreateBrowserContext().WithDisposeOnDetach(true).Do(exec)
	if err != nil {
		t.Fatalf("new browser context in the shared %s: %v", b.name, err)
	}
	dispose := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = target.DisposeBrowserContext(id).Do(cdp.WithExecutor(ctx, browser))
	}
	pageID, err := target.CreateTarget("about:blank").WithBrowserContextID(id).WithNewWindow(true).Do(exec)
	if err != nil {
		dispose()
		t.Fatalf("first tab of a new browser context in the shared %s: %v", b.name, err)
	}
	tab, closeTab := chromedp.NewContext(root, chromedp.WithTargetID(pageID))
	// WithTargetID leaves the context's BrowserContextID empty; set it so
	// chromedp.NewContext(tab) opens further tabs in this context.
	chromedp.FromContext(tab).BrowserContextID = id
	var once sync.Once
	return tab, func() {
		once.Do(func() {
			// chromedp.Cancel waits until the tab is closed; the plain
			// cancel func closes it later, racing the dispose below.
			if err := chromedp.Cancel(tab); err != nil {
				closeTab()
			}
			dispose()
		})
	}
}
