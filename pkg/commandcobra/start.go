package commandcobra

import (
	"net/http"
	"net/url"
	"os"

	"golang.org/x/net/http/httpproxy"
)

// Start applies standalone process settings only in the adapter child.
func Start() {
	StripAdapterEnv()
	if transport, ok := http.DefaultTransport.(*http.Transport); ok {
		transport.Proxy = proxyFromEnvironment
	}
}

func proxyFromEnvironment(req *http.Request) (*url.URL, error) {
	all := firstEnv("ALL_PROXY", "all_proxy")
	httpP := firstEnv("HTTP_PROXY", "http_proxy")
	if httpP == "" {
		httpP = all
	}
	httpsP := firstEnv("HTTPS_PROXY", "https_proxy")
	if httpsP == "" {
		httpsP = all
	}
	cfg := &httpproxy.Config{
		HTTPProxy:  httpP,
		HTTPSProxy: httpsP,
		NoProxy:    firstEnv("NO_PROXY", "no_proxy"),
		CGI:        os.Getenv("REQUEST_METHOD") != "",
	}
	return cfg.ProxyFunc()(req.URL)
}

func firstEnv(names ...string) string {
	for _, n := range names {
		if v := os.Getenv(n); v != "" {
			return v
		}
	}
	return ""
}
