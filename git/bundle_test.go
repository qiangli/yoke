package git

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCloneGitBundle(t *testing.T) {
	needHostGit(t)
	root := t.TempDir()
	configHome := t.TempDir()
	write(t, configHome, "git/config", "[init]\n\tdefaultBranch = main\n")
	t.Setenv("XDG_CONFIG_HOME", configHome)
	src := filepath.Join(root, "src")
	hostGit(t, root, "init", "-q", "-b", "main", src)
	write(t, src, "readme", "first revision\n")
	hostGit(t, src, "add", "readme")
	hostGit(t, src, "commit", "-qm", "first")
	hostGit(t, src, "branch", "alias") // Shares main's tip and sorts before it.
	hostGit(t, src, "tag", "-am", "release", "v1")
	hostGit(t, src, "checkout", "-qb", "topic")
	write(t, src, "readme", "topic revision\n")
	hostGit(t, src, "commit", "-qam", "topic")
	hostGit(t, src, "checkout", "-q", "main")

	for _, tc := range []struct {
		name, version string
		refs, flags   []string
	}{
		{name: "v2", version: "2", refs: []string{"--all"}},
		{name: "v3", version: "3", refs: []string{"--all"}},
		{name: "branch-only", version: "2", refs: []string{"topic"}, flags: []string{"-b", "topic"}},
		{name: "default-branch-only", version: "2", refs: []string{"main"}},
		{name: "without-HEAD", version: "2", refs: []string{"topic"}},
		{name: "HEAD-only", version: "3", refs: []string{"HEAD"}},
		{name: "detached-HEAD", version: "3", refs: []string{"--all"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "detached-HEAD" {
				hostGit(t, src, "checkout", "-q", "--detach")
				t.Cleanup(func() { hostGit(t, src, "checkout", "-q", "main") })
				write(t, src, "readme", "detached revision\n")
				hostGit(t, src, "commit", "-qam", "detached")
			}
			bundle := tc.name + ".pack-transfer"
			if tc.name == "v2" || tc.name == "v3" {
				bundle = tc.name + ".bundle"
			}
			hostGit(t, src, append([]string{"bundle", "create", "--version=" + tc.version, filepath.Join(root, bundle)}, tc.refs...)...)
			wantDir := filepath.Join(root, "git-"+tc.name)
			hostGit(t, root, append(append([]string{"-c", "init.defaultBranch=main", "clone", "-q"}, tc.flags...), bundle, wantDir)...)
			gotDir := filepath.Join(root, "yoke-"+tc.name)
			args := append(append([]string{"clone", "-q"}, tc.flags...), bundle)
			if tc.name == "v3" {
				gotDir = filepath.Join(root, tc.name)
			} else {
				args = append(args, filepath.Base(gotDir))
			}
			result, err := Exec(context.Background(), root, args)
			if err != nil || result.ExitCode != 0 || result.Stdout != "" || result.Stderr != "" {
				t.Fatalf("native clone: result %#v, error %v", result, err)
			}
			for _, args := range [][]string{
				{"for-each-ref", "--format=%(refname) %(objectname) %(symref)"},
				{"rev-parse", "--abbrev-ref", "HEAD"},
				{"ls-files", "--stage"},
			} {
				if tc.name == "without-HEAD" && args[0] == "rev-parse" {
					continue // Both copies have unborn HEAD. Compare it below.
				}
				want, got := hostGit(t, wantDir, args...), hostGit(t, gotDir, args...)
				if got != want {
					t.Errorf("git %v: got %q, want %q", args, got, want)
				}
			}
			origin := strings.TrimSpace(hostGit(t, gotDir, "config", "--get", "remote.origin.url"))
			sourceInfo, err := os.Stat(filepath.Join(root, bundle))
			if err != nil {
				t.Fatal(err)
			}
			if info, err := os.Stat(origin); err != nil || !os.SameFile(info, sourceInfo) {
				t.Errorf("origin = %q, want the bundle at %q", origin, filepath.Join(root, bundle))
			}
			wantHEAD, err := os.ReadFile(filepath.Join(wantDir, ".git", "HEAD"))
			if err != nil {
				t.Fatal(err)
			}
			gotHEAD, err := os.ReadFile(filepath.Join(gotDir, ".git", "HEAD"))
			if err != nil || string(gotHEAD) != string(wantHEAD) {
				t.Errorf("HEAD = %q, %v; want %q", gotHEAD, err, wantHEAD)
			}
			if tc.name == "without-HEAD" {
				if _, err := os.Stat(filepath.Join(gotDir, "readme")); !os.IsNotExist(err) {
					t.Errorf("unborn checkout contains readme: %v", err)
				}
			} else {
				want, err := os.ReadFile(filepath.Join(wantDir, "readme"))
				if err != nil {
					t.Fatal(err)
				}
				got, err := os.ReadFile(filepath.Join(gotDir, "readme"))
				if err != nil || string(got) != string(want) {
					t.Errorf("worktree readme = %q, %v; want %q", got, err, want)
				}
			}
		})
	}

	t.Run("explicit-v3-HEAD", func(t *testing.T) {
		bundle := filepath.Join(root, "symref.bundle")
		hostGit(t, src, "bundle", "create", "--version=3", bundle, "--all")
		data, err := os.ReadFile(bundle)
		if err != nil {
			t.Fatal(err)
		}
		// Git's documented v3 writer records only object IDs. Extend its header
		// with an explicit target for the branch sharing main's tip.
		signature := []byte("# v3 git bundle\n")
		data = bytes.Replace(data, signature, []byte("# v3 git bundle\n@symref=HEAD:refs/heads/alias\n"), 1)
		if err := os.WriteFile(bundle, data, 0o644); err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(root, "symref-copy")
		if _, err := Clone(CloneOptions{URL: bundle, Path: dst}); err != nil {
			t.Fatal(err)
		}
		if got := hostGit(t, dst, "symbolic-ref", "HEAD"); got != "refs/heads/alias\n" {
			t.Errorf("HEAD = %q, want refs/heads/alias", got)
		}
		if got := hostGit(t, dst, "symbolic-ref", "refs/remotes/origin/HEAD"); got != "refs/remotes/origin/alias\n" {
			t.Errorf("origin/HEAD = %q, want refs/remotes/origin/alias", got)
		}
	})
}

func TestFetchIncrementalGitBundle(t *testing.T) {
	needHostGit(t)
	root := t.TempDir()
	src := filepath.Join(root, "src")
	hostGit(t, root, "init", "-q", "-b", "main", src)
	var content strings.Builder
	for i := range 3000 {
		content.WriteString("line " + strings.Repeat(string(rune('a'+i%26)), i%47+1) + "\n")
	}
	write(t, src, "file", content.String())
	hostGit(t, src, "add", "file")
	hostGit(t, src, "commit", "-qm", "base")
	base := filepath.Join(root, "base.bundle")
	hostGit(t, src, "bundle", "create", base, "--all")

	update := filepath.Join(root, "update.bundle")
	write(t, src, "file", content.String()+"a changed last line\n")
	hostGit(t, src, "commit", "-qam", "update")
	hostGit(t, src, "bundle", "create", "--version=3", update, "HEAD~1..main")

	wantDir, gotDir := filepath.Join(root, "git-copy"), filepath.Join(root, "yoke-copy")
	hostGit(t, root, "clone", "-q", base, wantDir)
	hostGit(t, wantDir, "fetch", "-q", update, "main:topic")
	if _, err := Clone(CloneOptions{URL: base, Path: gotDir}); err != nil {
		t.Fatal(err)
	}

	damaged := filepath.Join(root, "damaged.bundle")
	data, err := os.ReadFile(update)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 1 // Corrupt the pack checksum.
	if err := os.WriteFile(damaged, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Fetch(FetchOptions{RepoPath: gotDir, Remote: damaged, RefSpecs: []string{"main:topic"}}); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("corrupt bundle fetch error = %v, want checksum mismatch", err)
	}
	if refs := hostGit(t, gotDir, "for-each-ref", "refs/heads/topic"); refs != "" {
		t.Fatalf("corrupt bundle fetch wrote a ref: %s", refs)
	}

	if _, err := Fetch(FetchOptions{RepoPath: gotDir, Remote: update, RefSpecs: []string{"main:topic"}}); err != nil {
		t.Fatal(err)
	}
	if got, want := readFile(t, gotDir, ".git/FETCH_HEAD"), readFile(t, wantDir, ".git/FETCH_HEAD"); got != want {
		t.Errorf("FETCH_HEAD = %q, want %q", got, want)
	}
	for _, args := range [][]string{{"rev-parse", "topic"}, {"show", "topic:file"}} {
		want, got := hostGit(t, wantDir, args...), hostGit(t, gotDir, args...)
		if got != want {
			t.Fatalf("git %v differs after fetching the incremental bundle", args)
		}
	}
	if _, err := Clone(CloneOptions{URL: update, Path: filepath.Join(root, "incomplete"), Branch: "main"}); err == nil || !strings.Contains(err.Error(), "bundle prerequisite") {
		t.Fatalf("incremental clone error = %v, want a missing prerequisite", err)
	}
}
