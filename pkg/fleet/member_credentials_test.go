package fleet

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestMemberAndJourneyPairedCredentials(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("BASHY_FLEET_TOKEN", "")
	t.Setenv("BASHY_API_KEY", "")
	t.Setenv("BASHY_CLOUDBOX_URL", "")

	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer paired-host":
			if r.Method != http.MethodGet {
				t.Errorf("write used host token: %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusForbidden)
				return
			}
			switch r.URL.Path {
			case "/api/v1/members":
				fmt.Fprint(w, `{"members":[{"id":"mem_one","email":"friend@example.com"}]}`)
			case "/api/v1/members/of":
				fmt.Fprint(w, `{"of":[]}`)
			case "/api/v1/desktop/journey":
				fmt.Fprint(w, `{"next":{"id":"invite-one"}}`)
			default:
				t.Errorf("unexpected read path: %s", r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}
		case "Bearer tasks-only":
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"code":"insufficient_scope","granted_scopes":["tasks:read","tasks:write"]}`)
		case "Bearer limited-host":
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"code":"insufficient_scope","granted_scopes":["host"]}`)
		default:
			t.Errorf("unexpected credential for %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer hub.Close()

	pairing := OutpostAgentFiles()[0]
	if err := os.MkdirAll(filepath.Dir(pairing), 0o700); err != nil {
		t.Fatal(err)
	}
	pair := func(token string) {
		t.Helper()
		data := fmt.Sprintf(`{"cloudbox":{"portal_url":%q,"token":%q}}`, hub.URL, token)
		if err := os.WriteFile(pairing, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pair("paired-host")
	if _, err := writeMasterTokenFile("tasks-only", hub.URL); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		cmd  *cobra.Command
		args []string
		want string
	}{
		{"member ls", NewMemberCmd(), []string{"ls"}, "friend@example.com"},
		{"member of", NewMemberCmd(), []string{"of", "--json"}, `{"of":[]}`},
		{"journey next", NewJourneyCmd(), []string{"next"}, "invite-one"},
		{"desktop journey next", NewDesktopCmd(), []string{"journey", "next"}, "invite-one"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			tc.cmd.SetOut(&out)
			tc.cmd.SetArgs(tc.args)
			if err := tc.cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Fatalf("output = %q, want %q", out.String(), tc.want)
			}
		})
	}

	for _, tc := range []struct {
		cmd  *cobra.Command
		args []string
	}{
		{NewMemberCmd(), []string{"rm", "friend@example.com"}},
		{NewJourneyCmd(), []string{"shown", "invite-one"}},
		{NewDesktopCmd(), []string{"set", "shapeOnly", "true", "--revision", "0"}},
	} {
		tc.cmd.SetArgs(tc.args)
		err := tc.cmd.Execute()
		if err == nil {
			t.Fatalf("%v: expected a scope refusal", tc.args)
		}
		for _, want := range []string{"insufficient_scope", "master-token", "tasks:read", "--token", MasterTokenPath()} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%v: error %q missing %q", tc.args, err, want)
			}
		}
	}

	pair("limited-host")
	journey := NewJourneyCmd()
	journey.SetArgs([]string{"next"})
	err := journey.Execute()
	if DesktopExitCode(err) != 3 {
		t.Fatalf("expected a desktop refusal, got %v", err)
	}
	for _, want := range []string{"insufficient_scope", "host token", "granted scopes", "--token"} {
		if got := DesktopErrorJSON(err); !strings.Contains(got, want) {
			t.Errorf("error JSON %q missing %q", got, want)
		}
	}
}
