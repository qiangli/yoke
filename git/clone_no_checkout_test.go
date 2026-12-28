package git

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A clone made with --no-checkout is the one git makes: HEAD and the refs are
// there, no index and no file; the checkout after it writes everything.
func TestCloneNoCheckoutIsGits(t *testing.T) {
	src := safetyRepo(t)
	mustRealGit(t, src, "branch", "side")
	mustRealGit(t, src, "tag", "v1")
	detached := filepath.Join(t.TempDir(), "detached")
	mustRealGit(t, "", "clone", "-q", src, detached)
	mustRealGit(t, detached, "checkout", "-q", "--detach")
	mustRealGit(t, detached, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "loose")
	bundle := filepath.Join(t.TempDir(), "head.bundle")
	mustRealGit(t, src, "bundle", "create", "-q", bundle, "HEAD")

	for name, args := range map[string][]string{
		"long":     {"--quiet", "--no-checkout", src},
		"short":    {"-q", "-n", src},
		"local":    {"-q", "--local", "--no-hardlinks", "--no-checkout", src},
		"shared":   {"-q", "-n", "--shared", src},
		"branch":   {"-q", "-n", "-b", "side", src},
		"tag":      {"-q", "-n", "-b", "v1", src},
		"detached": {"-q", "-n", detached},
		"bundle":   {"-q", "-n", bundle},
	} {
		t.Run(name, func(t *testing.T) {
			ours, theirs := filepath.Join(t.TempDir(), "c"), filepath.Join(t.TempDir(), "c")
			if r := safetyExec(t, "", append(append([]string{"clone"}, args...), ours)...); r.ExitCode != 0 {
				t.Fatal(r)
			}
			mustRealGit(t, "", append(append([]string{"-c", "advice.detachedHead=false", "clone"}, args...), theirs)...)
			for _, dir := range []string{ours, theirs} {
				entries, err := os.ReadDir(dir)
				if err != nil || len(entries) != 1 {
					t.Fatalf("%s: %v %v", dir, entries, err)
				}
				if _, err := os.Stat(filepath.Join(dir, ".git", "index")); !os.IsNotExist(err) {
					t.Fatalf("%s has an index: %v", dir, err)
				}
			}
			if err := os.WriteFile(filepath.Join(ours, ".git", "info", "exclude"), []byte("KB.md\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			for _, q := range [][]string{{"rev-parse", "HEAD"}, {"branch", "-a"}, {"tag"}, {"status", "--porcelain"}} {
				// No clone of this engine records the remote's HEAD.
				b := strings.Replace(mustRealGit(t, theirs, q...), "  remotes/origin/HEAD -> origin/master\n", "", 1)
				if a := mustRealGit(t, ours, q...); a != b {
					t.Errorf("%v: %q, git %q", q, a, b)
				}
			}
			sha := strings.TrimSpace(mustRealGit(t, theirs, "rev-parse", "HEAD"))
			if r := safetyExec(t, ours, "checkout", "--quiet", "--detach", sha); r.ExitCode != 0 {
				t.Fatal(r)
			}
			if out := mustRealGit(t, ours, "status", "--porcelain"); out != "" {
				t.Fatalf("after checkout: %q", out)
			}
		})
	}
}

// The first checkout after such a clone does what git does, also when files
// are already in the folder.
func TestFirstCheckoutWithoutIndexIsGits(t *testing.T) {
	src := safetyRepo(t)
	id := []string{"-c", "user.name=t", "-c", "user.email=t@example.com"}
	for _, text := range []string{"one\n", "two\n"} {
		if err := os.WriteFile(filepath.Join(src, "a"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		mustRealGit(t, src, "add", "a")
		mustRealGit(t, src, append(id, "commit", "-q", "-m", text)...)
	}
	for _, there := range []string{"", "two\n", "mine\n"} {
		for _, args := range []string{
			"checkout --detach HEAD", "checkout --detach HEAD~1", "checkout -b n", "checkout -b n HEAD~1",
			"checkout master", "checkout HEAD", "checkout -f HEAD", "checkout -f master", "checkout a", "checkout -- a", "checkout HEAD a",
			"checkout HEAD -- a", "checkout nothing", "switch master", "switch -c n",
		} {
			t.Run(args+" "+strings.TrimSpace(there), func(t *testing.T) {
				dirs := []string{filepath.Join(t.TempDir(), "c"), filepath.Join(t.TempDir(), "c")}
				var got [2]string
				for i, dir := range dirs {
					mustRealGit(t, "", "clone", "-q", "-n", src, dir)
					if there != "" {
						if err := os.WriteFile(filepath.Join(dir, "a"), []byte(there), 0o644); err != nil {
							t.Fatal(err)
						}
					}
					var code int
					if i == 0 {
						r, err := Exec(t.Context(), dir, strings.Fields(args))
						if err != nil {
							t.Fatal(err)
						}
						code = r.ExitCode
					} else if _, err := runRealGit(t, dir, strings.Fields(args)...); err != nil {
						code = 1
					}
					data, _ := os.ReadFile(filepath.Join(dir, "a"))
					head, _ := os.ReadFile(filepath.Join(dir, ".git", "HEAD"))
					got[i] = fmt.Sprintf("failed %v\na %q\nHEAD %s%s", code != 0, data, head, mustRealGit(t, dir, "status", "--porcelain"))
				}
				if got[0] != got[1] {
					t.Errorf("ours:\n%s\ngit:\n%s", got[0], got[1])
				}
			})
		}
	}
}
