package binmgr

import "context"

// ChromeForTestingVersion is the full Chrome for Testing browser ("chrome")
// pinned beside chrome-headless-shell. It is always the same build as the
// shell, so both browsers behave alike apart from what the shell leaves out.
const ChromeForTestingVersion = ChromeHeadlessShellVersion

// ChromeForTestingTool returns the checksum-pinned, whole-tree Chrome for
// Testing bundle. It is for the few page tests that need what
// chrome-headless-shell does not have (tab visibility, back/forward cache);
// they start it with --headless=new, so it opens no window. It is never an
// installed Google Chrome. The macOS bundle is an .app with framework
// symlinks, which binmgr's tree extraction keeps.
func ChromeForTestingTool() Tool {
	const base = "https://storage.googleapis.com/chrome-for-testing-public/" + ChromeForTestingVersion + "/"
	asset := func(platform, digest, entrypoint string) Asset {
		return Asset{
			URL:        base + platform + "/chrome-" + platform + ".zip",
			SHA256:     digest,
			Tree:       true,
			Entrypoint: "chrome-" + platform + "/" + entrypoint,
		}
	}
	const macApp = "Google Chrome for Testing.app/Contents/MacOS/Google Chrome for Testing"
	return Tool{
		Name:    "chrome-for-testing",
		Version: ChromeForTestingVersion,
		Assets: map[string]Asset{
			// Digests computed from the downloaded archives on 2 Jan 2027.
			"darwin/amd64":  asset("mac-x64", "06198cb668e451741be787eeefc049e57af6031e5e49f53c989c93d38896a3ac", macApp),
			"darwin/arm64":  asset("mac-arm64", "a46be48ee2e33b3edc1a98a39668b9f0abb8f23f031bc4df195e2388e6de28d1", macApp),
			"linux/amd64":   asset("linux64", "c51c24f0126534aaf6d21d1f85b8e243934b3951989dbb59a1f8aab8e32b20c1", "chrome"),
			"linux/arm64":   asset("linux-arm64", "043ac31ba6ffea06d3c58144f9c602dd8769830de5ad6e13689fd0ce27788c34", "chrome"),
			"windows/amd64": asset("win64", "5db0ad4c070907a791ec895b9de5ed15334b27f79af2556a131c3c11b3913a2b", "chrome.exe"),
			// As for the shell: no native Windows arm64 build; win64 runs under
			// x64 emulation.
			"windows/arm64": asset("win64", "5db0ad4c070907a791ec895b9de5ed15334b27f79af2556a131c3c11b3913a2b", "chrome.exe"),
		},
	}
}

// EnsureChromeForTesting installs the current platform's pinned bundle.
func EnsureChromeForTesting(ctx context.Context) (string, error) {
	return Ensure(ctx, ChromeForTestingTool())
}
