package git

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func explicitHost(t *testing.T, dir string, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command("/usr/bin/git", args...)
	cmd.Dir = dir
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	err := cmd.Run()
	if err != nil && cmd.ProcessState == nil {
		t.Fatal(err)
	}
	return out.String(), stderr.String(), cmd.ProcessState.ExitCode()
}

func explicitNative(t *testing.T, dir string, args ...string) (string, string, int) {
	t.Helper()
	r, err := Exec(context.Background(), dir, args)
	if err != nil {
		t.Fatalf("native %q: %v", args, err)
	}
	return r.Stdout, r.Stderr, r.ExitCode
}

func explicitFixture(t *testing.T) (string, string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.invalid")
	t.Setenv("GIT_AUTHOR_DATE", "2026-01-01T00:00:00Z")
	t.Setenv("GIT_COMMITTER_DATE", "2026-01-01T00:00:00Z")
	parent := t.TempDir()
	host, native := filepath.Join(parent, "host"), filepath.Join(parent, "native")
	if err := os.Mkdir(host, 0755); err != nil {
		t.Fatal(err)
	}
	if _, stderr, code := explicitHost(t, host, "init", "-q", "-b", "main"); code != 0 {
		t.Fatal(stderr)
	}
	for name, value := range map[string]string{"items": "old\n", "build.sh": "build\n", "total.txt": "one\n"} {
		if err := os.WriteFile(filepath.Join(host, name), []byte(value), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if _, stderr, code := explicitHost(t, host, "add", "."); code != 0 {
		t.Fatal(stderr)
	}
	if _, stderr, code := explicitHost(t, host, "commit", "-qm", "base"); code != 0 {
		t.Fatal(stderr)
	}
	if _, stderr, code := explicitHost(t, parent, "clone", "-q", "-b", "main", host, native); code != 0 {
		t.Fatal(stderr)
	}
	return host, native
}

func TestExplicitRepositoryForms(t *testing.T) {
	if _, err := os.Stat("/usr/bin/git"); err != nil {
		t.Skip(err)
	}
	host, native := explicitFixture(t)
	for _, tc := range []struct {
		name string
		args func(string) []string
	}{
		{"equals", func(d string) []string {
			return []string{"--git-dir=" + filepath.Join(d, ".git"), "rev-parse", "--verify", "main"}
		}},
		{"separate", func(d string) []string {
			return []string{"--git-dir", filepath.Join(d, ".git"), "rev-parse", "--verify", "main"}
		}},
		{"tree equals", func(d string) []string { return []string{"--work-tree=" + d, "rev-parse", "--verify", "main"} }},
		{"tree separate", func(d string) []string { return []string{"--work-tree", d, "rev-parse", "--verify", "main"} }},
		{"both", func(d string) []string {
			return []string{"--work-tree=" + d, "--git-dir", filepath.Join(d, ".git"), "rev-parse", "--verify", "main"}
		}},
		{"config", func(d string) []string {
			return []string{"-c", "core.filemode=true", "--git-dir=" + filepath.Join(d, ".git"), "rev-parse", "--verify", "main"}
		}},
		{"relative after C", func(d string) []string {
			return []string{"--git-dir=.git", "-C", d, "--work-tree=.", "rev-parse", "--verify", "main"}
		}},
		{"C before selectors", func(d string) []string {
			return []string{"-C", d, "--git-dir", ".git", "--work-tree", ".", "rev-parse", "--verify", "main"}
		}},
		{"config after selectors", func(d string) []string {
			return []string{"--git-dir", filepath.Join(d, ".git"), "-c", "core.filemode=true", "--work-tree", d, "rev-parse", "--verify", "main"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ho, he, hc := explicitHost(t, host, tc.args(host)...)
			no, ne, nc := explicitNative(t, native, tc.args(native)...)
			if ho != no || he != ne || hc != nc {
				t.Fatalf("host=(%q,%q,%d) native=(%q,%q,%d)", ho, he, hc, no, ne, nc)
			}
		})
	}
}

func TestExplicitRepositoryOutsideWorktree(t *testing.T) {
	if _, err := os.Stat("/usr/bin/git"); err != nil {
		t.Skip(err)
	}
	host, native := explicitFixture(t)
	hostOutside, nativeOutside := t.TempDir(), t.TempDir()
	for _, tc := range []struct {
		name string
		args func(string) []string
	}{
		{"verify", func(d string) []string {
			return []string{"--git-dir=" + filepath.Join(d, ".git"), "rev-parse", "--verify", "main"}
		}},
		{"type", func(d string) []string {
			return []string{"--git-dir", filepath.Join(d, ".git"), "cat-file", "-t", "main"}
		}},
		{"tree", func(d string) []string { return []string{"--git-dir=" + filepath.Join(d, ".git"), "write-tree"} }},
		{"read tree", func(d string) []string { return []string{"--git-dir=" + filepath.Join(d, ".git"), "read-tree", "main"} }},
		{"ref write", func(d string) []string {
			return []string{"--git-dir=" + filepath.Join(d, ".git"), "update-ref", "refs/heads/check", "main"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ho, he, hc := explicitHost(t, hostOutside, tc.args(host)...)
			no, ne, nc := explicitNative(t, nativeOutside, tc.args(native)...)
			if ho != no || he != ne || hc != nc {
				t.Fatalf("host=(%q,%q,%d) native=(%q,%q,%d)", ho, he, hc, no, ne, nc)
			}
		})
	}
	ho, _, _ := explicitHost(t, host, "rev-parse", "refs/heads/check")
	no, _, _ := explicitNative(t, native, "rev-parse", "refs/heads/check")
	if ho != no {
		t.Fatalf("ref differs: host %q native %q", ho, no)
	}
}

func TestExplicitRepositoryGitfileAndBare(t *testing.T) {
	if _, err := os.Stat("/usr/bin/git"); err != nil {
		t.Skip(err)
	}
	host, _ := explicitFixture(t)
	linked := filepath.Join(t.TempDir(), "linked")
	if _, stderr, code := explicitHost(t, host, "worktree", "add", "-q", "--detach", linked); code != 0 {
		t.Fatal(stderr)
	}
	bare := filepath.Join(t.TempDir(), "bare.git")
	if _, stderr, code := explicitHost(t, t.TempDir(), "clone", "-q", "--bare", host, bare); code != 0 {
		t.Fatal(stderr)
	}
	outside := t.TempDir()
	for _, gitdir := range []string{filepath.Join(linked, ".git"), bare} {
		for _, sub := range [][]string{{"rev-parse", "--verify", "main"}, {"cat-file", "-t", "main"}} {
			args := append([]string{"--git-dir=" + gitdir}, sub...)
			ho, he, hc := explicitHost(t, outside, args...)
			no, ne, nc := explicitNative(t, outside, args...)
			if ho != no || he != ne || hc != nc {
				t.Fatalf("%q: host=(%q,%q,%d) native=(%q,%q,%d)", args, ho, he, hc, no, ne, nc)
			}
		}
	}
}

func TestExplicitRepositoryPrecedenceAndRefusal(t *testing.T) {
	host, native := explicitFixture(t)
	t.Run("environment selects repository", func(t *testing.T) {
		outside := t.TempDir()
		for _, tc := range []struct {
			repo string
			run  func(*testing.T, string, ...string) (string, string, int)
		}{{host, explicitHost}, {native, explicitNative}} {
			t.Setenv("GIT_DIR", filepath.Join(tc.repo, ".git"))
			t.Setenv("GIT_WORK_TREE", tc.repo)
			out, stderr, code := tc.run(t, outside, "rev-parse", "--verify", "main")
			if code != 0 || len(strings.TrimSpace(out)) != 40 {
				t.Fatalf("%s: (%q,%q,%d)", tc.repo, out, stderr, code)
			}
		}
	})
	t.Run("CLI overrides environment", func(t *testing.T) {
		t.Setenv("GIT_DIR", filepath.Join(t.TempDir(), "missing"))
		t.Setenv("GIT_WORK_TREE", t.TempDir())
		for _, tc := range []struct {
			repo string
			run  func(*testing.T, string, ...string) (string, string, int)
		}{{host, explicitHost}, {native, explicitNative}} {
			out, stderr, code := tc.run(t, tc.repo, "--git-dir="+filepath.Join(tc.repo, ".git"), "--work-tree="+tc.repo, "rev-parse", "--verify", "main")
			if code != 0 || len(strings.TrimSpace(out)) != 40 {
				t.Fatalf("%s: (%q,%q,%d)", tc.repo, out, stderr, code)
			}
		}
	})
	outside := t.TempDir()
	before, _, _ := explicitNative(t, native, "rev-parse", "main")
	for _, args := range [][]string{
		{"--git-dir=" + filepath.Join(native, ".git"), "--work-tree=" + outside, "commit", "-m", "should refuse"},
		{"--git-dir=" + filepath.Join(native, ".git"), "--work-tree=" + outside, "status"},
		{"-c", "core.hooksPath=relative-hooks", "--git-dir=" + filepath.Join(native, ".git"), "--work-tree=" + outside, "add", "--", "items"},
		{"-c", "core.filemode=false", "--git-dir=" + filepath.Join(native, ".git"), "--work-tree=" + outside, "add", "--", "items"},
	} {
		_, stderr, code := explicitNative(t, outside, args...)
		if code == 0 || !strings.Contains(stderr, "cannot apply") {
			t.Fatalf("%q: (%q,%d)", args, stderr, code)
		}
	}
	after, _, _ := explicitNative(t, native, "rev-parse", "main")
	if before != after {
		t.Fatalf("ref changed after refusals: %q -> %q", before, after)
	}
}

func TestExplicitRepositoryRelativeIndexForAdd(t *testing.T) {
	host, native := explicitFixture(t)
	var trees []string
	for _, tc := range []struct {
		repo string
		run  func(*testing.T, string, ...string) (string, string, int)
	}{{host, explicitHost}, {native, explicitNative}} {
		tmp := t.TempDir()
		if err := os.Mkdir(filepath.Join(tmp, "alt"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tmp, "items"), []byte("changed\n"), 0644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("GIT_INDEX_FILE", "alt/index")
		selectors := []string{"--git-dir=" + filepath.Join(tc.repo, ".git"), "--work-tree=" + tmp}
		if _, stderr, code := explicitHost(t, tmp, append(selectors, "read-tree", "main")...); code != 0 {
			t.Fatal(stderr)
		}
		if _, stderr, code := tc.run(t, tmp, append(selectors, "add", "--", "items")...); code != 0 {
			t.Fatal(stderr)
		}
		tree, stderr, code := explicitHost(t, tmp, append(selectors, "write-tree")...)
		if code != 0 {
			t.Fatal(stderr)
		}
		trees = append(trees, tree)
	}
	if trees[0] != trees[1] {
		t.Fatalf("relative index trees differ: %q %q", trees[0], trees[1])
	}
}

func extractExplicitArchive(t *testing.T, dst, data string) {
	t.Helper()
	r := tar.NewReader(strings.NewReader(data))
	for {
		h, err := r.Next()
		if err == io.EOF {
			return
		}
		if err != nil || !filepath.IsLocal(h.Name) {
			t.Fatalf("archive entry: %v %q", err, h.Name)
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dst, h.Name)), 0755); err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, h.Name), data, 0644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestExplicitRepositoryScript(t *testing.T) {
	if _, err := os.Stat("/usr/bin/git"); err != nil {
		t.Skip(err)
	}
	host, native := explicitFixture(t)
	for round := range 20 {
		for _, side := range []struct {
			dir string
			run func(*testing.T, string, ...string) (string, string, int)
		}{{host, explicitHost}, {native, explicitNative}} {
			old, stderr, code := side.run(t, side.dir, "rev-parse", "--verify", "main")
			if code != 0 {
				t.Fatal(stderr)
			}
			old = strings.TrimSpace(old)
			tmp := t.TempDir()
			archive, stderr, code := side.run(t, side.dir, "archive", old, "items", "build.sh", "total.txt")
			if code != 0 {
				t.Fatal(stderr)
			}
			extractExplicitArchive(t, tmp, archive)
			for name, value := range map[string]string{"items": "round " + string(rune('A'+round)) + "\n", "total.txt": "changed\n"} {
				if err := os.WriteFile(filepath.Join(tmp, name), []byte(value), 0644); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("GIT_INDEX_FILE", filepath.Join(tmp, "index"))
			if _, stderr, code := side.run(t, side.dir, "read-tree", old); code != 0 {
				t.Fatal(stderr)
			}
			if _, stderr, code := side.run(t, tmp, "--git-dir="+filepath.Join(side.dir, ".git"), "--work-tree="+tmp, "add", "--", "items", "total.txt"); code != 0 {
				t.Fatal(stderr)
			}
			tree, stderr, code := side.run(t, side.dir, "write-tree")
			if code != 0 {
				t.Fatal(stderr)
			}
			if err := os.Unsetenv("GIT_INDEX_FILE"); err != nil {
				t.Fatal(err)
			}
			newCommit, stderr, code := side.run(t, side.dir, "commit-tree", strings.TrimSpace(tree), "-p", old, "-m", "msg")
			if code != 0 {
				t.Fatal(stderr)
			}
			if _, stderr, code := side.run(t, side.dir, "merge", "--ff-only", strings.TrimSpace(newCommit)); code != 0 {
				t.Fatalf("round %d %s: %s", round, filepath.Base(side.dir), stderr)
			}
		}
		for _, args := range [][]string{{"rev-parse", "main"}, {"ls-files", "--stage"}, {"show", "main:items"}, {"show", "main:total.txt"}} {
			ho, he, hc := explicitHost(t, host, args...)
			no, ne, nc := explicitNative(t, native, args...)
			if ho != no || he != ne || hc != nc {
				t.Fatalf("round %d %q: host=(%q,%q,%d) native=(%q,%q,%d)", round, args, ho, he, hc, no, ne, nc)
			}
		}
		for _, name := range []string{"items", "build.sh", "total.txt"} {
			ho, err := os.ReadFile(filepath.Join(host, name))
			if err != nil {
				t.Fatal(err)
			}
			no, err := os.ReadFile(filepath.Join(native, name))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(ho, no) {
				t.Fatalf("round %d worktree file %s differs", round, name)
			}
		}
	}
}

func TestExplicitRepositoryConcurrentChild(t *testing.T) {
	repo := os.Getenv("EXPLICIT_CONCURRENT_REPO")
	if repo == "" {
		return
	}
	run := explicitNative
	if os.Getenv("EXPLICIT_CONCURRENT_MODE") == "host" {
		run = explicitHost
	}
	id := os.Getenv("EXPLICIT_CONCURRENT_ID")
	for round := range 20 {
		committed := false
		for attempt := range 40 {
			old, stderr, code := run(t, repo, "rev-parse", "--verify", "main")
			if code != 0 {
				t.Fatalf("round %d attempt %d: %s", round, attempt, stderr)
			}
			old = strings.TrimSpace(old)
			tmp := t.TempDir()
			archive, stderr, code := run(t, repo, "archive", old, "items", "build.sh", "total.txt")
			if code != 0 {
				t.Fatal(stderr)
			}
			extractExplicitArchive(t, tmp, archive)
			content := id + ":" + string(rune('A'+round)) + "\n"
			for _, name := range []string{"items", "total.txt"} {
				if err := os.WriteFile(filepath.Join(tmp, name), []byte(content), 0644); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Setenv("GIT_INDEX_FILE", filepath.Join(tmp, "index")); err != nil {
				t.Fatal(err)
			}
			if _, stderr, code := run(t, repo, "read-tree", old); code != 0 {
				t.Fatal(stderr)
			}
			if _, stderr, code := run(t, tmp, "--git-dir="+filepath.Join(repo, ".git"), "--work-tree="+tmp, "add", "--", "items", "total.txt"); code != 0 {
				t.Fatal(stderr)
			}
			tree, stderr, code := run(t, repo, "write-tree")
			if code != 0 {
				t.Fatal(stderr)
			}
			if err := os.Unsetenv("GIT_INDEX_FILE"); err != nil {
				t.Fatal(err)
			}
			newCommit, stderr, code := run(t, repo, "commit-tree", strings.TrimSpace(tree), "-p", old, "-m", "msg")
			if code != 0 {
				t.Fatal(stderr)
			}
			merged := false
			if os.Getenv("EXPLICIT_CONCURRENT_MODE") == "host" {
				_, _, code := explicitHost(t, repo, "merge", "--ff-only", strings.TrimSpace(newCommit))
				merged = code == 0
			} else {
				result, err := Exec(context.Background(), repo, []string{"merge", "--ff-only", strings.TrimSpace(newCommit)})
				merged = err == nil && result != nil && result.ExitCode == 0
			}
			if merged {
				committed = true
				break
			}
		}
		if !committed {
			t.Fatalf("round %d could not fast-forward after retries", round)
		}
	}
}

func TestExplicitRepositoryConcurrentScripts(t *testing.T) {
	if _, err := os.Stat("/usr/bin/git"); err != nil {
		t.Skip(err)
	}
	host, native := explicitFixture(t)
	for _, side := range []struct{ name, repo string }{{"host", host}, {"native", native}} {
		cmds := make([]*exec.Cmd, 2)
		outputs := make([]*bytes.Buffer, 2)
		for i := range cmds {
			cmd := exec.Command(os.Args[0], "-test.run=^TestExplicitRepositoryConcurrentChild$")
			cmd.Env = append(os.Environ(), "EXPLICIT_CONCURRENT_REPO="+side.repo, "EXPLICIT_CONCURRENT_MODE="+side.name, "EXPLICIT_CONCURRENT_ID="+string(rune('A'+i)))
			outputs[i] = new(bytes.Buffer)
			cmd.Stdout, cmd.Stderr = outputs[i], outputs[i]
			cmds[i] = cmd
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
		}
		for i, cmd := range cmds {
			if err := cmd.Wait(); err != nil {
				t.Fatalf("%s concurrent script: %v: %s", side.name, err, outputs[i].String())
			}
		}
		count, stderr, code := explicitHost(t, side.repo, "rev-list", "--count", "main")
		if code != 0 || strings.TrimSpace(count) != "41" {
			t.Fatalf("%s count %q: %s", side.name, count, stderr)
		}
		ref, stderr, code := explicitHost(t, side.repo, "rev-parse", "main^{tree}")
		if code != 0 {
			t.Fatal(stderr)
		}
		index, stderr, code := explicitHost(t, side.repo, "write-tree")
		if code != 0 || ref != index {
			t.Fatalf("%s index %q ref %q: %s", side.name, index, ref, stderr)
		}
		for _, name := range []string{"items", "build.sh", "total.txt"} {
			want, stderr, code := explicitHost(t, side.repo, "show", "main:"+name)
			if code != 0 {
				t.Fatal(stderr)
			}
			got, err := os.ReadFile(filepath.Join(side.repo, name))
			if err != nil || string(got) != want {
				t.Fatalf("%s worktree %s differs from main: %v", side.name, name, err)
			}
		}
	}
}

// Operands of add count from the folder the command runs in, and a work tree
// reached through a symbolic link is walked like the folder itself.
func TestExplicitAddCurrentFolderAndLinkedTree(t *testing.T) {
	if _, err := os.Stat("/usr/bin/git"); err != nil {
		t.Skip(err)
	}
	for _, untracked := range []bool{false, true} {
		parent := t.TempDir()
		t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
		t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
		put := func(name, text string) {
			t.Helper()
			name = filepath.Join(parent, name)
			if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		put("r/a", "top\n")
		put("r/sub/a", "low\n")
		put("wt/a", "TOP2\n")
		put("wt/sub/a", "LOW2\n")
		if untracked {
			put("wt/new", "new\n")
		}
		repo, tree, link := filepath.Join(parent, "r"), filepath.Join(parent, "wt"), filepath.Join(parent, "link")
		if err := os.Symlink("wt", link); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-qm", "one"}} {
			if _, stderr, code := explicitHost(t, repo, args...); code != 0 {
				t.Fatal(stderr)
			}
		}
		admin := "--git-dir=" + filepath.Join(repo, ".git")
		for _, tc := range []struct {
			dir  string
			args []string
		}{
			{"wt/sub", []string{admin, "--work-tree=" + tree, "add", "a"}},
			{"wt/sub", []string{admin, "--work-tree=" + tree, "add", "--", "a"}},
			{"wt/sub", []string{admin, "--work-tree=" + tree, "add", "."}},
			{"wt/sub", []string{"--git-dir=../../r/.git", "--work-tree=..", "add", "a"}},
			{"wt/sub", []string{admin, "--work-tree=" + link, "add", "a"}},
			{"link/sub", []string{admin, "--work-tree=" + tree, "add", "a"}},
			{"wt", []string{admin, "--work-tree=" + link, "add", "."}},
			{"wt", []string{admin, "add", "a"}},
			{"r/sub", []string{admin, "--work-tree=" + tree, "add", "a"}},
		} {
			staged := func() string {
				out, stderr, code := explicitHost(t, repo, "diff", "--cached", "--name-only")
				if code != 0 {
					t.Fatal(stderr)
				}
				if _, stderr, code := explicitHost(t, repo, "reset", "-q"); code != 0 {
					t.Fatal(stderr)
				}
				return out
			}
			dir := filepath.Join(parent, tc.dir)
			_, _, hostCode := explicitHost(t, dir, tc.args...)
			want := staged()
			r, err := Exec(context.Background(), dir, tc.args)
			got := staged()
			if err != nil || r.ExitCode != 0 {
				if got != "" {
					t.Errorf("%s %q refused but staged %q", tc.dir, tc.args, got)
				}
				if !untracked && tc.dir != "r/sub" {
					t.Errorf("%s %q refused: %v %+v", tc.dir, tc.args, err, r)
				}
				continue
			}
			if hostCode != 0 || got != want {
				t.Errorf("%s %q staged %q, git %q (exit %d)", tc.dir, tc.args, got, want, hostCode)
			}
		}
	}
}

// A verb that would read a name from the current folder answers as git does
// or refuses; it never answers with the file of another folder.
func TestExplicitObjectNamesFromCurrentFolder(t *testing.T) {
	if _, err := os.Stat("/usr/bin/git"); err != nil {
		t.Skip(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	parent := t.TempDir()
	for name, text := range map[string]string{"r/a": "top\n", "r/sub/a": "low\n", "r/sub/deep/b": "b\n", "wt/a": "x\n", "wt/sub/a": "y\n", "out/a": "z\n"} {
		name = filepath.Join(parent, name)
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	repo, tree := filepath.Join(parent, "r"), filepath.Join(parent, "wt")
	if err := os.Symlink("wt/sub", filepath.Join(parent, "in")); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-qm", "one"}} {
		if _, stderr, code := explicitHost(t, repo, args...); code != 0 {
			t.Fatal(stderr)
		}
	}
	admin := "--git-dir=" + filepath.Join(repo, ".git")
	answered := 0
	for _, dir := range []string{"wt", "wt/sub", "in", "out", "r", "r/sub"} {
		for _, place := range [][]string{{admin}, {admin, "--work-tree=" + tree}, {"--work-tree=" + tree, admin}} {
			for _, args := range [][]string{
				{"ls-tree", "HEAD"}, {"ls-tree", "HEAD", "a"}, {"ls-tree", "HEAD", "./"}, {"ls-tree", "-r", "--name-only", "HEAD"},
				{"ls-tree", "--full-name", "HEAD"}, {"ls-tree", "--full-tree", "HEAD"}, {"ls-tree", "HEAD:sub"}, {"ls-tree", "HEAD:./"},
				{"rev-parse", "--verify", "HEAD:a"}, {"rev-parse", "--verify", "HEAD:./a"}, {"rev-parse", "--verify", "HEAD:../a"}, {"rev-parse", "--verify", ":./a"},
				{"cat-file", "-p", "HEAD:a"}, {"cat-file", "-p", "HEAD:./a"}, {"cat-file", "-t", "HEAD:./a"}, {"merge-base", "HEAD", "HEAD"}, {"show-ref"},
			} {
				argv := append(append([]string{}, place...), args...)
				want, _, hostCode := explicitHost(t, filepath.Join(parent, dir), argv...)
				r, err := Exec(context.Background(), filepath.Join(parent, dir), argv)
				if err != nil || r.ExitCode != 0 {
					continue // a refusal
				}
				answered++
				if hostCode != 0 || r.Stdout != want {
					t.Errorf("%s %q answered %q, git %q (exit %d)", dir, argv, r.Stdout, want, hostCode)
				}
			}
		}
	}
	if answered < 100 {
		t.Errorf("only %d forms were answered", answered)
	}
}
