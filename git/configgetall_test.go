package git

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// git-config(1) --get-all: every value of a multi-valued key, global
// before repo-local, one per line; --global reads the global file only.
// The global shape is what `gh auth setup-git` writes: an empty helper
// that resets the list, then its own.
func TestConfigGetAllMultiValued(t *testing.T) {
	isolateGlobalConfig(t)
	dir := makeTwoCommitRepo(t)
	global := "[credential \"https://github.com\"]\n\thelper =\n\thelper = !gh auth git-credential\n"
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".gitconfig"), []byte(global), 0o644); err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(dir, ".git", "config")
	f, err := os.OpenFile(local, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("[credential \"https://github.com\"]\n\thelper = store\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()

	key := "credential.https://github.com.helper"
	got, err := ConfigGetAll(dir, key, false)
	if want := []string{"", "!gh auth git-credential", "store"}; err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("get-all: %q err=%v, want %q", got, err, want)
	}
	got, err = ConfigGetAll(dir, key, true)
	if want := []string{"", "!gh auth git-credential"}; err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("get-all --global: %q err=%v, want %q", got, err, want)
	}
	if got, err := ConfigGetAll(dir, "credential.https://example.com.helper", false); err != nil || len(got) != 0 {
		t.Fatalf("unset key: %q err=%v, want none", got, err)
	}
	if _, err := ConfigGetAll(dir, "nodots", false); err == nil {
		t.Fatal("invalid key accepted")
	}
}
