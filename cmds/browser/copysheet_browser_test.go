package browsercmd

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/binmgr"
)

var programTempDir = os.TempDir()

func init() {
	if os.Getenv("BASHY_BIN_CACHE") == "" {
		if dir, err := binmgr.CacheDir(); err == nil {
			_ = os.Setenv("BASHY_BIN_CACHE", dir)
		}
	}
}

const headlessShellFix = "page tests use only the pinned chrome-headless-shell " + binmgr.ChromeHeadlessShellVersion +
	" from pkg/binmgr, never an installed Chrome; allow its one-time download from storage.googleapis.com, " +
	"or set BASHY_BIN_CACHE to a cache that already holds it"

func checkHeadlessShell(path string) error {
	if path == "" {
		return fmt.Errorf("no browser path; %s", headlessShellFix)
	}
	base := strings.ToLower(path[strings.LastIndexAny(path, `/\`)+1:])
	base = strings.TrimSuffix(base, ".exe")
	if strings.Contains(path, ".app/") || base != "chrome-headless-shell" {
		return fmt.Errorf("page test would start %q; %s", path, headlessShellFix)
	}
	return nil
}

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

func headlessShellOpts(t testing.TB) []chromedp.ExecAllocatorOption {
	t.Helper()
	path, env, err := headlessShellPath()
	if err != nil {
		t.Fatal(err)
	}
	opts := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
	opts = append(opts,
		chromedp.ExecPath(path),
		chromedp.WSURLReadTimeout(60*time.Second),
	)
	if len(env) > 0 {
		opts = append(opts, chromedp.Env(env...))
	}
	if goruntime.GOOS == "linux" {
		opts = append(opts, chromedp.NoSandbox)
	}
	return opts
}

// newHeadlessShellTab starts a fresh windowless chrome-headless-shell context
// and verifies it is never Google Chrome.app.
func newHeadlessShellTab(t testing.TB) (context.Context, context.CancelFunc) {
	t.Helper()
	parent := programTempDir
	if goruntime.GOOS == "linux" {
		parent = "/tmp"
	}
	dir, err := os.MkdirTemp(parent, "copysheet-dom-")
	if err != nil {
		t.Fatal(err)
	}
	opts := append(headlessShellOpts(t), chromedp.UserDataDir(filepath.Join(dir, "profile")))
	if goruntime.GOOS == "linux" {
		opts = append(opts, chromedp.Env("TMPDIR="+dir))
	}
	allocCtx, stopAlloc := chromedp.NewExecAllocator(context.Background(), opts...)
	ctx, stopCtx := chromedp.NewContext(allocCtx)
	if err := chromedp.Run(ctx); err != nil {
		stopCtx()
		stopAlloc()
		_ = os.RemoveAll(dir)
		t.Fatalf("start chrome-headless-shell: %v", err)
	}
	if goruntime.GOOS != "windows" {
		if proc := chromedp.FromContext(ctx).Browser.Process(); proc != nil {
			out, err := exec.Command("ps", "-o", "comm=", "-p", strconv.Itoa(proc.Pid)).Output()
			if err == nil {
				comm := strings.TrimSpace(string(out))
				if strings.Contains(comm, "Google Chrome") || filepath.Base(comm) != "chrome-headless-shell" {
					stopCtx()
					stopAlloc()
					_ = os.RemoveAll(dir)
					t.Fatalf("browser process is %q, want chrome-headless-shell", comm)
				}
			}
		}
	}
	tctx, cancelTimeout := context.WithTimeout(ctx, 90*time.Second)
	cancel := func() {
		cancelTimeout()
		stopCtx()
		stopAlloc()
		_ = os.RemoveAll(dir)
	}
	t.Cleanup(cancel)
	return tctx, cancel
}
