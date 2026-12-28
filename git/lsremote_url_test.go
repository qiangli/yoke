package git

import (
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestLocalURLPath(t *testing.T) {
	for _, tc := range []struct {
		path, want string
		ok         bool
	}{
		{"/C:/repo", "C:/repo", true},
		{`/c:\repo`, `c:\repo`, true},
		{"", "", false},
		{"/", "", false},
		{"/repo", "", false},
		{"/C:", "", false},
		{"/C:repo", "", false},
		{"/1:/repo", "", false},
		{"C:/repo", "", false},
		{"//host/share", "", false},
		{"///host/share", "", false},
		{`/\\host\share`, "", false},
		{`/\/host/share`, "", false},
		{`\\host\share`, "", false},
		{"//C:/repo", "", false},
		{"//?/C:/repo", "", false},
		{`/\\?\UNC\host\share`, "", false},
		{"//./pipe/x", "", false},
		{"/??/C:/repo", "", false},
	} {
		if got, ok := localURLPath(tc.path, true); ok != tc.ok || ok && got != tc.want {
			t.Errorf("windows %q = %q, %v, want %q, %v", tc.path, got, ok, tc.want, tc.ok)
		}
	}
	if got, ok := localURLPath("/srv/repo", false); !ok || got != "/srv/repo" {
		t.Errorf("unix = %q, %v", got, ok)
	}
	if _, ok := localURLPath("repo", false); ok {
		t.Error("unix accepted a relative path")
	}
}

// The whole command declines an address that is not a path on this computer.
func TestLsRemoteFileAddressStaysLocal(t *testing.T) {
	dir := safetyRepo(t)
	remotes := []string{"file://host/share", "file://host/C:/repo", "file://"}
	if runtime.GOOS == "windows" {
		remotes = append(remotes, "file:////host/share", "file://///host/share", `file:///\\host\share`, `file://\\host\share`, "file:///%5C%5Chost%5Cshare", "file:////?/C:/repo", "file:///C:repo", "file:///repo")
	}
	for _, remote := range remotes {
		if r, err := Exec(t.Context(), dir, []string{"ls-remote", remote}); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%s: %+v, %v", remote, r, err)
		}
	}
	local := filepath.ToSlash(dir)
	if filepath.VolumeName(dir) != "" {
		local = "/" + local
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal(err)
	}
	remote := (&url.URL{Scheme: "file", Path: local}).String()
	if r, err := Exec(t.Context(), dir, []string{"ls-remote", remote}); err != nil || r.ExitCode != 0 || r.Stdout == "" {
		t.Errorf("%s: %+v, %v", remote, r, err)
	}
}
