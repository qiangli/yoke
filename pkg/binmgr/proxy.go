package binmgr

import "os"

// ApplyAllProxyFallback copies ALL_PROXY / all_proxy into HTTP_PROXY /
// HTTPS_PROXY when neither is already set. Shared by bashy's linked go command
// and toolchain/go so both behave identically without duplicating the logic.
func ApplyAllProxyFallback() {
	all := firstEnv("ALL_PROXY", "all_proxy")
	if all == "" {
		return
	}
	if firstEnv("HTTP_PROXY", "http_proxy") == "" {
		_ = os.Setenv("HTTP_PROXY", all)
	}
	if firstEnv("HTTPS_PROXY", "https_proxy") == "" {
		_ = os.Setenv("HTTPS_PROXY", all)
	}
}

func firstEnv(names ...string) string {
	for _, n := range names {
		if v := os.Getenv(n); v != "" {
			return v
		}
	}
	return ""
}
