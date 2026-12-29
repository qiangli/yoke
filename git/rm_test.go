package git

import (
	"context"
	"errors"
	"io/fs"
	"os"
	osexec "os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// rmParityEnv isolates host git from the developer's configuration.
func rmParityEnv(t *testing.T) {
	t.Helper()
	if _, err := osexec.LookPath("git"); err != nil {
		t.Skip("no host git on PATH")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@example.com")
}

// rmCleanRepo: a committed tree with nested directories, plus pathspec
// files beside the repository (../list, ../nul, …).
func rmCleanRepo(t *testing.T, parent string) string {
	t.Helper()
	dir := filepath.Join(parent, "r")
	pgit(t, parent, "init", "-q", "-b", "main", dir)
	for name, body := range map[string]string{
		"a.txt": "a\n", "b.txt": "b\n", "x.log": "x\n", "sp ace.txt": "s\n",
		"d/c.txt": "c\n", "d/s/e.txt": "e\n",
	} {
		pwrite(t, filepath.Join(dir, name), body)
	}
	pgit(t, dir, "add", "-A")
	pgit(t, dir, "commit", "-q", "-m", "init")
	for name, body := range map[string]string{
		"list":   "a.txt\nd/c.txt\n",
		"nul":    "a.txt\x00d/c.txt\x00",
		"quoted": "\"sp\\040ace.txt\" ignored\r\nb.txt\r\n",
		"blank":  "a.txt\n\nb.txt\n",
		"badq":   "\"a.txt\n",
		"empty":  "",
	} {
		pwrite(t, filepath.Join(parent, name), body)
	}
	return dir
}

// rmDirtyRepo: rmCleanRepo plus every up-to-date-check shape — local
// edits, staged edits, both, new files (clean and edited after add), and
// a staged edit whose file is then deleted from disk.
func rmDirtyRepo(t *testing.T, parent string) string {
	t.Helper()
	dir := rmCleanRepo(t, parent)
	app := func(name, body string) {
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(body)
		f.Close()
	}
	app("a.txt", "local\n")
	app("b.txt", "staged\n")
	pgit(t, dir, "add", "b.txt")
	app("x.log", "both\n")
	pgit(t, dir, "add", "x.log")
	app("x.log", "both2\n")
	app("new.txt", "new\n")
	pgit(t, dir, "add", "new.txt")
	app("new2.txt", "new2\n")
	pgit(t, dir, "add", "new2.txt")
	app("new2.txt", "more\n")
	app("d/c.txt", "gone\n")
	pgit(t, dir, "add", "d/c.txt")
	if err := os.Remove(filepath.Join(dir, "d", "c.txt")); err != nil {
		t.Fatal(err)
	}
	app("sp ace.txt", "local\n")
	return dir
}

// rmUnbornRepo: a staged file and no commit yet.
func rmUnbornRepo(t *testing.T, parent string) string {
	t.Helper()
	dir := filepath.Join(parent, "r")
	pgit(t, parent, "init", "-q", "-b", "main", dir)
	pwrite(t, filepath.Join(dir, "a.txt"), "a\n")
	pgit(t, dir, "add", "a.txt")
	return dir
}

// rmWorktreeListing lists every path under dir except .git, marking
// directories with a trailing slash, so pruned parents are compared too.
func rmWorktreeListing(t *testing.T, dir string) string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if rel == "." {
			return nil
		}
		if d.Name() == ".git" {
			return filepath.SkipDir
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			rel += "/"
		}
		out = append(out, rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return strings.Join(out, "\n")
}

// TestNativeRm_MatchesHostGit runs each argv through host git in one
// repository and the native handler in an identical one, then compares
// stdout, stderr, exit code, the resulting index and the worktree.
func TestNativeRm_MatchesHostGit(t *testing.T) {
	rmParityEnv(t)
	ctx := context.Background()
	type build func(*testing.T, string) string
	cases := []struct {
		build build
		cwd   string // relative to the repository root
		argv  []string
	}{
		// -q / --quiet: the reported fallback.
		{rmCleanRepo, "", []string{"rm", "-q", "a.txt"}},
		{rmCleanRepo, "", []string{"rm", "-q", "--cached", "a.txt"}},
		{rmCleanRepo, "", []string{"rm", "--quiet", "--cached", "a.txt"}},
		{rmCleanRepo, "", []string{"rm", "--quiet", "a.txt", "b.txt"}},
		{rmCleanRepo, "", []string{"rm", "a.txt"}},
		{rmCleanRepo, "", []string{"rm", "--cached", "a.txt"}},
		{rmCleanRepo, "", []string{"rm", "sp ace.txt"}},
		// -n / --dry-run
		{rmCleanRepo, "", []string{"rm", "-n", "a.txt"}},
		{rmCleanRepo, "", []string{"rm", "--dry-run", "-q", "a.txt"}},
		{rmCleanRepo, "", []string{"rm", "-nq", "a.txt"}},
		{rmCleanRepo, "", []string{"rm", "-n", "-r", "."}},
		// -r and directory pathspecs
		{rmCleanRepo, "", []string{"rm", "d"}},
		{rmCleanRepo, "", []string{"rm", "d/"}},
		{rmCleanRepo, "", []string{"rm", "."}},
		{rmCleanRepo, "", []string{"rm", "-r", "d"}},
		{rmCleanRepo, "", []string{"rm", "-rq", "d"}},
		{rmCleanRepo, "", []string{"rm", "-r", "-f", "-q", "d"}},
		{rmCleanRepo, "", []string{"rm", "-rfq", "d/s"}},
		{rmCleanRepo, "", []string{"rm", "-r", "d", "d/c.txt"}},
		{rmCleanRepo, "", []string{"rm", "d/s/e.txt"}},
		{rmCleanRepo, "", []string{"rm", "d/c.txt", "d/s/e.txt"}},
		{rmCleanRepo, "", []string{"rm", "d", "nope"}},
		// globs match across '/' and need no -r
		{rmCleanRepo, "", []string{"rm", "d/*.txt"}},
		{rmCleanRepo, "", []string{"rm", "-n", "*.txt"}},
		{rmCleanRepo, "", []string{"rm", "-n", "d*"}},
		{rmCleanRepo, "", []string{"rm", "-n", "[ab].txt"}},
		{rmCleanRepo, "", []string{"rm", "-n", "[!ab].txt"}},
		{rmCleanRepo, "", []string{"rm", "-n", "a.tx?"}},
		{rmCleanRepo, "", []string{"rm", "-n", `d\/c.txt`}},
		// pathspec normalization
		{rmCleanRepo, "", []string{"rm", "-n", "./a.txt"}},
		{rmCleanRepo, "", []string{"rm", "-n", "d//c.txt"}},
		{rmCleanRepo, "", []string{"rm", "-n", "d/s/../c.txt"}},
		{rmCleanRepo, "", []string{"rm", "-n", "a.txt/"}},
		{rmCleanRepo, "", []string{"rm", "-n", "../x"}},
		// unmatched / --ignore-unmatch / missing pathspec
		{rmCleanRepo, "", []string{"rm", "nope"}},
		{rmCleanRepo, "", []string{"rm", "a.txt", "nope"}},
		{rmCleanRepo, "", []string{"rm", "--ignore-unmatch", "nope"}},
		{rmCleanRepo, "", []string{"rm", "--ignore-unmatch", "nope", "a.txt"}},
		{rmCleanRepo, "", []string{"rm", "--ignore-unmatch", "-q", "nope", "d/c.txt"}},
		{rmCleanRepo, "", []string{"rm"}},
		{rmCleanRepo, "", []string{"rm", "-q"}},
		{rmCleanRepo, "", []string{"rm", ""}},
		// "--" and options after paths
		{rmCleanRepo, "", []string{"rm", "--", "-x"}},
		{rmCleanRepo, "", []string{"rm", "a.txt", "--"}},
		{rmCleanRepo, "", []string{"rm", "a.txt", "--cached"}},
		{rmCleanRepo, "", []string{"rm", "--cached", "--no-cached", "a.txt"}},
		// --pathspec-from-file / --pathspec-file-nul
		{rmCleanRepo, "", []string{"rm", "--pathspec-from-file=../list"}},
		{rmCleanRepo, "", []string{"rm", "-q", "--pathspec-from-file", "../list"}},
		{rmCleanRepo, "", []string{"rm", "--pathspec-from-file=../nul", "--pathspec-file-nul"}},
		{rmCleanRepo, "", []string{"rm", "--pathspec-from-file=../quoted"}},
		{rmCleanRepo, "", []string{"rm", "--pathspec-from-file=../blank"}},
		{rmCleanRepo, "", []string{"rm", "--pathspec-from-file=../badq"}},
		{rmCleanRepo, "", []string{"rm", "--pathspec-from-file=../empty"}},
		{rmCleanRepo, "", []string{"rm", "--pathspec-from-file=../missing"}},
		{rmCleanRepo, "", []string{"rm", "--pathspec-from-file=../list", "b.txt"}},
		{rmCleanRepo, "", []string{"rm", "--pathspec-file-nul", "a.txt"}},
		// from a subdirectory
		{rmCleanRepo, "d", []string{"rm", "c.txt"}},
		{rmCleanRepo, "d", []string{"rm", "../a.txt"}},
		{rmCleanRepo, "d", []string{"rm", "-n"}},
		{rmCleanRepo, "d", []string{"rm", "-n", "-r"}},
		{rmCleanRepo, "d", []string{"rm", "nope"}},
		{rmCleanRepo, "d", []string{"rm", "-n", "*.txt"}},
		{rmCleanRepo, "d", []string{"rm", "--pathspec-from-file=../../list"}},
		{rmCleanRepo, "d/s", []string{"rm", "-r", ".."}},
		{rmCleanRepo, "d/s", []string{"rm", "-r", "."}},
		{rmCleanRepo, "d", []string{"rm", "-n", "../../x"}},
		// the up-to-date check
		{rmDirtyRepo, "", []string{"rm", "a.txt"}},
		{rmDirtyRepo, "", []string{"rm", "-q", "b.txt"}},
		{rmDirtyRepo, "", []string{"rm", "-n", "x.log"}},
		{rmDirtyRepo, "", []string{"rm", "new.txt"}},
		{rmDirtyRepo, "", []string{"rm", "new2.txt"}},
		{rmDirtyRepo, "", []string{"rm", "a.txt", "sp ace.txt"}},
		{rmDirtyRepo, "", []string{"rm", "a.txt", "b.txt", "x.log", "new.txt", "new2.txt"}},
		{rmDirtyRepo, "", []string{"rm", "--cached", "a.txt", "b.txt", "x.log", "new.txt", "new2.txt"}},
		{rmDirtyRepo, "", []string{"rm", "--cached", "a.txt", "b.txt", "new.txt"}},
		{rmDirtyRepo, "", []string{"-c", "advice.rmHints=false", "rm", "a.txt", "b.txt"}},
		{rmDirtyRepo, "", []string{"rm", "-f", "a.txt", "x.log"}},
		{rmDirtyRepo, "", []string{"rm", "-q", "--force", "new2.txt"}},
		{rmDirtyRepo, "", []string{"rm", "d/c.txt"}},
		{rmDirtyRepo, "", []string{"rm", "-r", "-q", "d"}},
		{rmDirtyRepo, "", []string{"rm", "-r", "-n", "."}},
		{rmUnbornRepo, "", []string{"rm", "a.txt"}},
		{rmUnbornRepo, "", []string{"rm", "-q", "--cached", "a.txt"}},
	}
	for _, tc := range cases {
		name := tc.cwd + ":" + strings.Join(tc.argv, " ")
		t.Run(name, func(t *testing.T) {
			hostRoot := tc.build(t, t.TempDir())
			nativeRoot := tc.build(t, t.TempDir())
			host, err := runHost(ctx, filepath.Join(hostRoot, tc.cwd), tc.argv)
			if err != nil {
				t.Fatalf("host git: %v", err)
			}
			native, err := Exec(ctx, filepath.Join(nativeRoot, tc.cwd), tc.argv)
			if errors.Is(err, ErrUnsupported) {
				t.Fatalf("declined natively; must be served")
			}
			if err != nil {
				t.Fatalf("native: %v", err)
			}
			real := func(p string) string {
				if r, err := filepath.EvalSymlinks(p); err == nil {
					return r
				}
				return p
			}
			normalizeRoot := func(message, root string) string {
				root = real(root)
				message = strings.ReplaceAll(message, root, "<root>")
				return strings.ReplaceAll(message, filepath.ToSlash(root), "<root>")
			}
			hostErr := normalizeRoot(host.Stderr, hostRoot)
			nativeErr := normalizeRoot(native.Stderr, nativeRoot)
			if native.Stdout != host.Stdout || nativeErr != hostErr || native.ExitCode != host.ExitCode {
				t.Errorf("diverges\n native (exit %d):\n%s%s\n host (exit %d):\n%s%s",
					native.ExitCode, native.Stdout, nativeErr, host.ExitCode, host.Stdout, hostErr)
			}
			for _, probe := range [][]string{{"ls-files", "-s"}, {"status", "--porcelain", "-uall"}} {
				if got, want := pgit(t, nativeRoot, probe...), pgit(t, hostRoot, probe...); got != want {
					t.Errorf("git %s after native rm:\n%s\nafter host rm:\n%s", strings.Join(probe, " "), got, want)
				}
			}
			if got, want := rmWorktreeListing(t, nativeRoot), rmWorktreeListing(t, hostRoot); got != want {
				t.Errorf("worktree after native rm:\n%s\nafter host rm:\n%s", got, want)
			}
		})
	}
}

// TestNativeRm_Declines: shapes the native handler does not reproduce
// fall through to host git instead of guessing.
func TestNativeRm_Declines(t *testing.T) {
	rmParityEnv(t)
	for _, argv := range [][]string{
		{"rm", "--sparse", "a.txt"},
		{"rm", ":(top)a.txt"},
		{"rm", ":!a.txt"},
		{"rm", "[[:alpha:]].txt"},
		{"rm", "--pathspec-from-file=-"},
		{"rm", "-x", "a.txt"},
		{"rm", "--cach", "a.txt"},
		{"rm", "--recursive", "a.txt"},
	} {
		dir := rmCleanRepo(t, t.TempDir())
		res, err := Exec(context.Background(), dir, argv)
		if !errors.Is(err, ErrUnsupported) {
			t.Errorf("git %s: got %+v, %v; want ErrUnsupported", strings.Join(argv, " "), res, err)
		}
		if got := pgit(t, dir, "ls-files"); !strings.Contains(got, "a.txt") {
			t.Errorf("git %s: declined but touched the index:\n%s", strings.Join(argv, " "), got)
		}
	}
}

func TestPathspecItemMatch(t *testing.T) {
	for _, tc := range []struct {
		match, name string
		want        int
	}{
		{"", "a", psMatchRecursively},
		{"a.txt", "a.txt", psMatchExactly},
		{"d", "d/c.txt", psMatchRecursively},
		{"d/", "d/c.txt", psMatchRecursively},
		{"d/", "d", psMatchNone},
		{"a.txt/", "a.txt", psMatchNone},
		{"d", "dd/c.txt", psMatchNone},
		{"*.txt", "d/s/e.txt", psMatchFnmatch},
		{"d/*.txt", "d/s/e.txt", psMatchFnmatch},
		{"d*", "d/c.txt", psMatchFnmatch},
		{"?.txt", "a.txt", psMatchFnmatch},
		{"[ab].txt", "b.txt", psMatchFnmatch},
		{"[!ab].txt", "b.txt", psMatchNone},
		{"[^ab].txt", "c.txt", psMatchFnmatch},
		{"[a-c].txt", "b.txt", psMatchFnmatch},
		{"[]].txt", "].txt", psMatchFnmatch},
		{"[a-].txt", "-.txt", psMatchFnmatch},
		{`\*.txt`, "*.txt", psMatchFnmatch},
		{`\*.txt`, "a.txt", psMatchNone},
		{"[ab.txt", "a.txt", psMatchNone},
	} {
		if got := pathspecItemMatch(tc.match, tc.name); got != tc.want {
			t.Errorf("pathspecItemMatch(%q, %q) = %d, want %d", tc.match, tc.name, got, tc.want)
		}
	}
}
