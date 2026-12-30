//go:build linux

package hostauth

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// TestMain also serves as a stand-in for unix_chkpwd, which reads the password
// up to a zero byte and refuses (exit 7) when that byte is missing.
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "unix_chkpwd" {
		in, _ := io.ReadAll(os.Stdin)
		pass, _, ended := bytes.Cut(in, []byte{0})
		if len(os.Args) == 3 && os.Args[1] == "tester" && ended && string(pass) == "right" {
			os.Exit(0)
		}
		os.Exit(7)
	}
	os.Exit(m.Run())
}

func TestPasswordReachesChkpwd(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(t.TempDir(), "unix_chkpwd")
	if err := os.Symlink(self, helper); err != nil {
		t.Fatal(err)
	}
	old := chkpwdPaths
	chkpwdPaths = []string{helper}
	t.Cleanup(func() { chkpwdPaths = old })
	for _, tc := range []struct {
		name, user, pass string
		ok               bool
	}{
		{"right", "tester", "right", true},
		{"wrong", "tester", "wrong", false},
		{"longer", "tester", "right-and-more", false},
		{"zero byte inside", "tester", "right\x00wrong", false},
		{"zero byte at the end", "tester", "right\x00", false},
		{"empty", "tester", "", false},
		{"other user", "nobody-here", "right", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := DefaultAuthenticator().Authenticate(tc.user, tc.pass)
			if tc.ok && err != nil {
				t.Fatalf("refused: %v", err)
			}
			if !tc.ok && !errors.Is(err, ErrInvalidCredentials) {
				t.Fatalf("got %v, want a refusal", err)
			}
		})
	}
}
