package browsercmd

import (
	"bytes"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qiangli/coreutils/tool"
)

// A live call that names no profile is told which one it reaches when the
// hub has several connected, and is told nothing when there is one.
func TestUnnamedCallIsToldItsProfile(t *testing.T) {
	note := func(body string) string {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/hubs" {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, body)
		}))
		defer srv.Close()
		port := srv.Listener.Addr().(*net.TCPAddr).Port
		var errb bytes.Buffer
		noteDefaultProfile(&tool.RunContext{Stdio: tool.Stdio{Err: &errb}}, port)
		return errb.String()
	}
	got := note(`{"profiles":[
		{"browser":"chrome","profile":1,"connected":true,"default":true},
		{"browser":"chrome","profile":2,"connected":true},
		{"browser":"edge","profile":1,"connected":true},
		{"browser":"brave","profile":1,"connected":false}]}`)
	for _, want := range []string{
		"this call goes to chrome profile 1",
		"chrome profile 2 (bashy browser --browser chrome --profile 2)",
		"edge profile 1 (bashy browser --browser edge)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("note lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "brave") {
		t.Errorf("note names a profile that is not connected:\n%s", got)
	}
	if got := note(`{"profiles":[{"browser":"edge","profile":1,"connected":true,"default":true}]}`); got != "" {
		t.Errorf("one connected profile needs no note, got %q", got)
	}
}
