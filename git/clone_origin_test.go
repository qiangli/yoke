package git

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func lastWrite(t *testing.T, dir, name, data string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0755); err != nil {
		t.Fatal(err)
	}
}

func TestLastPushClone(t *testing.T) {
	d := setupTestRepo(t)
	t.Chdir(d)
	child := filepath.Join(d, "copy")
	if _, err := Clone(CloneOptions{URL: ".", Path: child}); err != nil {
		t.Fatal(err)
	}
	runHostApply(t, child, "-c", "user.name=Tester", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "next")
	before := runHostApply(t, d, "rev-parse", "HEAD")
	for _, hook := range []bool{false, true} {
		if hook {
			lastWrite(t, d, ".git/hooks/update", "#!/bin/sh\nexit 1\n")
		}
		t.Chdir(child)
		if _, err := Push(PushOptions{RepoPath: child, RunHooks: true}); err == nil {
			t.Errorf("push succeeded, hook=%v origin=%s", hook, runHostApply(t, child, "remote", "get-url", "origin"))
		} else if hook && !strings.Contains(err.Error(), "update hook") || !hook && !strings.Contains(err.Error(), "rejected") {
			t.Errorf("hook=%v: %v", hook, err)
		}
		if runHostApply(t, d, "rev-parse", "HEAD") != before {
			t.Fatal("destination changed")
		}
	}
}

func TestLastOriginStart(t *testing.T) {
	src := setupTestRepo(t)
	clone := filepath.Join(t.TempDir(), "child")
	if _, e := Clone(CloneOptions{URL: src, Path: clone}); e != nil {
		t.Fatal(e)
	}
	r, e := Exec(t.Context(), clone, []string{"checkout", "-b", "topic", "origin"})
	if e != nil || r.ExitCode != 0 {
		t.Fatal(r, e)
	}
	if name := strings.TrimSpace(runHostApply(t, clone, "rev-parse", "--symbolic-full-name", "@{u}")); name != "refs/remotes/origin/master" {
		t.Error(name)
	}
}

func TestLastCloneHelperRefused(t *testing.T) {
	// An occupied directory keeps the test offline even without the protocol guard.
	d := t.TempDir()
	lastWrite(t, d, "stay", "original")
	if _, e := Clone(CloneOptions{URL: "ext::unsupported", Path: d}); e == nil || !strings.Contains(e.Error(), "nothing was changed") {
		t.Errorf("expected helper refusal, got %v", e)
	}
}

// A plain push from a fresh clone arrives in the source, however the source
// was named, and never moves the clone's own branch or origin.
func TestLastPlainPushArrivesInSource(t *testing.T) {
	for name, spell := range map[string]func(bare string) string{
		"dot":      func(string) string { return "." },
		"relative": func(bare string) string { return ".." + string(filepath.Separator) + filepath.Base(bare) },
		"absolute": func(bare string) string { return bare },
	} {
		// Both ways into a clone: the typed one of the command line, and Exec.
		for _, folder := range []string{"source.git", "with space.git", "exec.git"} {
			t.Run(name+"/"+folder, func(t *testing.T) {
				root := t.TempDir()
				bare, child := filepath.Join(root, folder), filepath.Join(root, "copy of it")
				runHostApply(t, setupTestRepo(t), "clone", "-q", "--bare", ".", bare)
				t.Chdir(bare)
				if folder == "exec.git" {
					if r, err := Exec(t.Context(), bare, []string{"clone", spell(bare), child}); err != nil || r.ExitCode != 0 {
						t.Fatal(r, err)
					}
				} else if _, err := Clone(CloneOptions{URL: spell(bare), Path: child}); err != nil {
					t.Fatal(err)
				}
				runHostApply(t, child, "-c", "user.name=Tester", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "next")
				tip := runHostApply(t, child, "rev-parse", "HEAD")
				refs := runHostApply(t, child, "for-each-ref", "refs/heads")
				t.Chdir(root) // a relative origin must not follow the current folder
				if _, err := Push(PushOptions{RepoPath: child, RunHooks: true}); err != nil {
					t.Fatal(err)
				}
				if got := runHostApply(t, bare, "rev-parse", "HEAD"); got != tip {
					t.Errorf("source is at %s, want %s", got, tip)
				}
				if got := runHostApply(t, child, "for-each-ref", "refs/heads"); got != refs {
					t.Errorf("clone's branches changed: %s, before %s", got, refs)
				}
				if got := runHostApply(t, child, "ls-remote", "origin", "HEAD"); !strings.HasPrefix(got, strings.TrimSpace(tip)) {
					t.Errorf("host git sees another origin: %s", got)
				}
			})
		}
	}
}

func TestOriginHeadListings(t *testing.T) {
	src := setupTestRepo(t)
	d := filepath.Join(t.TempDir(), "child")
	if _, err := Clone(CloneOptions{URL: src, Path: d}); err != nil {
		t.Fatal(err)
	}
	// With equal commit times the names determine the order of log --all.
	runHostApply(t, d, "branch", "earlier")
	t.Setenv("GIT_COMMITTER_DATE", strings.TrimSpace(runHostApply(t, d, "show", "-s", "--format=%cI")))
	runHostApply(t, d, "-c", "user.name=Tester", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "next")
	runHostApply(t, d, "pack-refs", "--all")
	for _, args := range [][]string{
		{"show-ref"},
		{"show-ref", "--verify", "refs/remotes/origin/HEAD"},
		{"for-each-ref"},
		{"for-each-ref", "--format=%(refname:short) %(symref) %(objectname)"},
		{"branch", "-r"}, {"branch", "-a"}, {"ls-remote", "."},
		{"log", "--oneline", "--decorate"}, {"log", "--all", "--oneline"},
	} {
		want := runHostApply(t, d, args...)
		r, e := Exec(t.Context(), d, args)
		if e != nil || r.ExitCode != 0 || r.Stdout != want {
			t.Errorf("%v: %+v %v want %q", args, r, e, want)
		}
	}
	runHostApply(t, d, "update-ref", "refs/remotes/origin/stale", "HEAD")
	// A second remote writing to the same namespace makes removal unsafe.
	runHostApply(t, d, "remote", "add", "backup", src)
	runHostApply(t, d, "config", "remote.backup.fetch", "+refs/heads/*:refs/remotes/origin/*")
	before := runHostApply(t, d, "for-each-ref", "--format=%(refname) %(symref) %(objectname)")
	config := runHostApply(t, d, "config", "--local", "--list")
	for _, args := range [][]string{{"fetch", "--prune", "--prune-tags"}, {"remote", "remove", "origin"}, {"remote", "rm", "origin"}} {
		_, err := Exec(t.Context(), d, args)
		if !errors.Is(err, ErrUnsupported) {
			t.Errorf("%v: expected refusal, got %v", args, err)
		}
		if runHostApply(t, d, "for-each-ref", "--format=%(refname) %(symref) %(objectname)") != before || runHostApply(t, d, "config", "--local", "--list") != config {
			t.Fatalf("%v changed refs or config", args)
		}
	}
}
