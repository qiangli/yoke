package live

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/chromedp/chromedp"
)

// pageBrowser names the browser the page tests launch, when chromedp's own
// lookup would not find one: BASHY_BROWSER_EXT_CHROME if set (the browser
// the real-extension tests use), else on Windows with no Chrome on PATH or
// installed, the Edge every Windows has.
func pageBrowser() []chromedp.ExecAllocatorOption {
	if p := os.Getenv("BASHY_BROWSER_EXT_CHROME"); p != "" {
		return []chromedp.ExecAllocatorOption{chromedp.ExecPath(p)}
	}
	if runtime.GOOS != "windows" {
		return nil
	}
	for _, name := range []string{"chrome", "chrome.exe", "google-chrome"} {
		if _, err := exec.LookPath(name); err == nil {
			return nil
		}
	}
	var found []string
	for _, root := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), os.Getenv("LocalAppData")} {
		if root == "" {
			continue
		}
		if p := filepath.Join(root, "Google", "Chrome", "Application", "chrome.exe"); fileExists(p) {
			return nil // chromedp finds an installed Chrome itself
		}
		if p := filepath.Join(root, "Microsoft", "Edge", "Application", "msedge.exe"); fileExists(p) {
			found = append(found, p)
		}
	}
	if len(found) > 0 {
		return []chromedp.ExecAllocatorOption{chromedp.ExecPath(found[0])}
	}
	return nil
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}
