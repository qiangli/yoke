package git

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCheckoutAutoCRLFParity(t *testing.T) {
	needHostGit(t)
	src := eolRepo(t)
	storeCR(t, src)
	config := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(config, []byte("[core]\n\tautocrlf = true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	host := filepath.Join(t.TempDir(), "host")
	ours := filepath.Join(t.TempDir(), "ours")
	if out, err := plainGit(t, src, "clone", "-q", src, host); err != nil {
		t.Fatalf("clone: %v %s", err, out)
	}
	if _, err := Clone(CloneOptions{URL: src, Path: ours}); err != nil {
		t.Fatal(err)
	}
	sameTree(t, "autocrlf clone", treeOf(t, ours), treeOf(t, host))
	linkedHost := filepath.Join(t.TempDir(), "host")
	linkedOurs := filepath.Join(t.TempDir(), "ours")
	if out, err := plainGit(t, host, "worktree", "add", "-q", "--detach", linkedHost, "HEAD"); err != nil {
		t.Fatalf("worktree: %v %s", err, out)
	}
	engine(t, ours, "worktree", "add", "--detach", linkedOurs, "HEAD")
	for _, d := range []string{linkedHost, linkedOurs} {
		if err := os.Remove(filepath.Join(d, ".git")); err != nil {
			t.Fatal(err)
		}
	}
	sameTree(t, "autocrlf worktree", treeOf(t, linkedOurs), treeOf(t, linkedHost))
	// Conversion must never overwrite a file edited after checkout.
	name := filepath.Join(ours, "a.txt")
	if err := os.WriteFile(name, []byte("person's edit\n"), 0600); err != nil {
		t.Fatal(err)
	}
	repo, err := openRepo(ours)
	if err != nil {
		t.Fatal(err)
	}
	if err := convertCheckout(repo, ours, []string{"a.txt"}); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(name); err != nil || string(got) != "person's edit\n" {
		t.Fatalf("changed file = %q, %v", got, err)
	}
}
