package decision

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckTestWritePath(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "account")
	path := filepath.Join(home, "decisions", "decisions.jsonl")
	for _, tc := range []struct {
		name, forbidden, path string
		blocked               bool
	}{
		{"unset", "", path, false},
		{"home itself", home, home, true},
		{"new journal", home, path, true},
		{"sibling with matching prefix", home, home + "-test", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BASHY_TEST_FORBIDDEN_HOME", tc.forbidden)
			err := CheckTestWritePath(tc.path)
			if tc.blocked {
				assertBlockedWrite(t, err, tc.path)
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("symlink to account", func(t *testing.T) {
		if err := os.Mkdir(home, 0700); err != nil {
			t.Fatal(err)
		}
		alias := filepath.Join(root, "alias")
		if err := os.Symlink(home, alias); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		t.Setenv("BASHY_TEST_FORBIDDEN_HOME", home)
		path := filepath.Join(alias, "decisions", "decisions.jsonl")
		assertBlockedWrite(t, CheckTestWritePath(path), path)

		journalLink := filepath.Join(root, "journal")
		if err := os.Symlink(filepath.Join("account", "missing.jsonl"), journalLink); err != nil {
			t.Fatal(err)
		}
		assertBlockedWrite(t, CheckTestWritePath(journalLink), journalLink)
	})
}

func TestAppendRefusesForbiddenHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_TEST_FORBIDDEN_HOME", home)
	path := filepath.Join(home, "decisions", "decisions.jsonl")
	assertBlockedWrite(t, Append(Record{Kind: Approval}), path)
	if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("journal directory stat = %v, want absent", err)
	}
}

func assertBlockedWrite(t *testing.T, err error, path string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), path) ||
		!strings.Contains(err.Error(), "test process would write into the real account") ||
		!strings.Contains(err.Error(), "Isolate HOME and BASHY_HOME") {
		t.Fatalf("write to %q returned %v, want refusal with cause and fix", path, err)
	}
}
