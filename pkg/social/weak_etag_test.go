package social_test

import (
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
)

// A proxy that compresses a response rewrites the strong tag "x" as the weak
// W/"x". The hub matches If-Match against the strong form only, so the client
// must send that form back.
func TestProfileWriteThroughProxyThatWeakensETag(t *testing.T) {
	f := cloudboxfake.New(t)
	alice := f.AddOwner("alice@example.com")
	target, err := url.Parse(f.URL())
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	weakened := 0
	var sent []string
	proxy.ModifyResponse = func(r *http.Response) error {
		if tag := r.Header.Get("ETag"); tag != "" && !strings.HasPrefix(tag, "W/") {
			r.Header.Set("ETag", "W/"+tag)
			weakened++
		}
		return nil
	}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if v := r.Header.Get("If-Match"); v != "" {
			sent = append(sent, v)
		}
		proxy.ServeHTTP(w, r)
	}))
	defer front.Close()

	mustProfile(t, front.URL, alice, "visibility", "members")
	if got := strings.TrimSpace(mustProfile(t, front.URL, alice, "visibility")); got != "members" {
		t.Fatalf("visibility after write through the proxy = %q, want members", got)
	}
	mustProfile(t, front.URL, alice, "card", "set", "--public", "display_name=Alice")
	if weakened == 0 {
		t.Fatal("the proxy weakened no tag; the test proved nothing")
	}
	if len(sent) != 2 {
		t.Fatalf("If-Match sent %d times (%q), want one per write and no 412 retry", len(sent), sent)
	}
	for _, v := range sent {
		if strings.HasPrefix(v, "W/") {
			t.Fatalf("client sent a weak tag in If-Match: %q", v)
		}
	}
}
