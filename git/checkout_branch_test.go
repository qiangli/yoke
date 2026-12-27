package git

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Tests for the branch-creating forms of git-checkout(1):
//
//	git checkout -b <new-branch> [<start-point>]
//	git checkout -B <new-branch> [<start-point>]
//
// "-b: Create a new branch named <new-branch>, start it at <start-point>
// (defaults to HEAD), and check the resulting branch out." "-B: ... If it
// already exists, then reset it to <start-point>." Expected messages and
// exit codes are those of host git (2.50).

func checkoutRev(t *testing.T, dir, rev string) string {
	t.Helper()
	res, err := Exec(context.Background(), dir, []string{"rev-parse", "--verify", rev})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("rev-parse %s: err=%v res=%+v", rev, err, res)
	}
	return strings.TrimSpace(res.Stdout)
}

func readA(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "a.txt"))
	if err != nil {
		t.Fatalf("read a.txt: %v", err)
	}
	return string(b)
}

func mustExec(t *testing.T, dir string, args ...string) *ExecResult {
	t.Helper()
	res, err := Exec(context.Background(), dir, args)
	if err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("%v: exit %d: %s", args, res.ExitCode, res.Stderr)
	}
	return res
}

const (
	firstContent  = "line1\n"
	secondContent = "line1\nline2\n"
)

// TestCheckoutNewBranchForms runs each documented form from a repo on the
// default branch at the second commit (a.txt = line1+line2).
func TestCheckoutNewBranchForms(t *testing.T) {
	cases := []struct {
		name string
		// setup runs before the checkout, in a fresh two-commit repo.
		setup  func(t *testing.T, dir, main string)
		args   func(first, second string) []string
		branch string // expected current branch afterwards
		at     string // "first" or "second": expected branch tip
		stderr string
	}{
		{
			name:   "-b name defaults to HEAD",
			args:   func(_, _ string) []string { return []string{"-b", "topic"} },
			branch: "topic", at: "second",
			stderr: "Switched to a new branch 'topic'\n",
		},
		{
			name:   "-b name start-point (sha)",
			args:   func(first, _ string) []string { return []string{"-b", "topic", first} },
			branch: "topic", at: "first",
			stderr: "Switched to a new branch 'topic'\n",
		},
		{
			name:   "-b name start-point (revision expression)",
			args:   func(_, _ string) []string { return []string{"-b", "topic", "HEAD~1"} },
			branch: "topic", at: "first",
			stderr: "Switched to a new branch 'topic'\n",
		},
		{
			name:   "-B new name defaults to HEAD",
			args:   func(_, _ string) []string { return []string{"-B", "dist"} },
			branch: "dist", at: "second",
			stderr: "Switched to a new branch 'dist'\n",
		},
		{
			name:   "-B new name start-point",
			args:   func(first, _ string) []string { return []string{"-B", "dist", first} },
			branch: "dist", at: "first",
			stderr: "Switched to a new branch 'dist'\n",
		},
		{
			name: "-B existing other branch resets to start-point",
			setup: func(t *testing.T, dir, _ string) {
				mustExec(t, dir, "branch", "dist")
			},
			args:   func(first, _ string) []string { return []string{"-B", "dist", first} },
			branch: "dist", at: "first",
			stderr: "Switched to and reset branch 'dist'\n",
		},
		{
			name: "-B existing other branch resets forward to HEAD",
			setup: func(t *testing.T, dir, _ string) {
				mustExec(t, dir, "branch", "dist", "HEAD~1")
			},
			args:   func(_, _ string) []string { return []string{"-B", "dist"} },
			branch: "dist", at: "second",
			stderr: "Switched to and reset branch 'dist'\n",
		},
		{
			name: "-B current branch resets to start-point",
			args: func(first, _ string) []string { return []string{"-B", "MAIN", first} },
			// MAIN is substituted with the default branch name below.
			branch: "MAIN", at: "first",
			stderr: "Reset branch 'MAIN'\n",
		},
		{
			name: "-B from detached HEAD",
			setup: func(t *testing.T, dir, _ string) {
				mustExec(t, dir, "checkout", "HEAD~1")
			},
			args:   func(_, second string) []string { return []string{"-B", "dist", second} },
			branch: "dist", at: "second",
			stderr: "Switched to a new branch 'dist'\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := makeTwoCommitRepo(t)
			main := currentBranch(t, dir)
			first := checkoutRev(t, dir, "HEAD~1")
			second := checkoutRev(t, dir, "HEAD")
			if tc.setup != nil {
				tc.setup(t, dir, main)
			}
			sub := func(s string) string { return strings.ReplaceAll(s, "MAIN", main) }
			args := tc.args(first, second)
			for i := range args {
				args[i] = sub(args[i])
			}
			res := mustExec(t, dir, append([]string{"checkout"}, args...)...)
			if got, want := res.Stderr, sub(tc.stderr); got != want {
				t.Errorf("stderr = %q, want %q", got, want)
			}
			if res.Stdout != "" {
				t.Errorf("stdout = %q, want empty", res.Stdout)
			}
			branch := sub(tc.branch)
			if cur := currentBranch(t, dir); cur != branch {
				t.Fatalf("current branch = %q, want %q", cur, branch)
			}
			wantHash, wantA := second, secondContent
			if tc.at == "first" {
				wantHash, wantA = first, firstContent
			}
			if got := checkoutRev(t, dir, "refs/heads/"+branch); got != wantHash {
				t.Errorf("%s at %s, want %s", branch, got, wantHash)
			}
			if got := readA(t, dir); got != wantA {
				t.Errorf("a.txt = %q, want %q", got, wantA)
			}
			st := mustExec(t, dir, "status", "--porcelain")
			if strings.TrimSpace(st.Stdout) != "" {
				t.Errorf("worktree not clean after checkout:\n%s", st.Stdout)
			}
		})
	}
}

// TestCheckoutNewBranchQuiet: the rc.52 dist recipe, -q -B NAME COMMIT,
// silent on success.
func TestCheckoutNewBranchQuiet(t *testing.T) {
	dir := makeTwoCommitRepo(t)
	first := checkoutRev(t, dir, "HEAD~1")
	mustExec(t, dir, "branch", "dist")
	res := mustExec(t, "", "-C", dir, "checkout", "-q", "-B", "dist", first)
	if res.Stdout != "" || res.Stderr != "" {
		t.Errorf("-q output: stdout=%q stderr=%q", res.Stdout, res.Stderr)
	}
	if got := checkoutRev(t, dir, "refs/heads/dist"); got != first {
		t.Errorf("dist at %s, want %s", got, first)
	}
	if cur := currentBranch(t, dir); cur != "dist" {
		t.Errorf("current branch = %q, want dist", cur)
	}
}

// TestCheckoutNewBranchErrors covers the refusals and leaves refs intact.
func TestCheckoutNewBranchErrors(t *testing.T) {
	cases := []struct {
		name     string
		args     []string
		exit     int
		stderr   string
		preExist bool // create "topic" at HEAD~1 first
	}{
		{"-b existing branch", []string{"-b", "topic"}, 128, "fatal: a branch named 'topic' already exists\n", true},
		{"-b existing branch with start-point", []string{"-b", "topic", "HEAD"}, 128, "fatal: a branch named 'topic' already exists\n", true},
		{"-b bad start-point", []string{"-b", "z", "nope"}, 128, "fatal: 'nope' is not a commit and a branch 'z' cannot be created from it\n", false},
		{"-B bad start-point", []string{"-B", "topic", "nope"}, 128, "fatal: 'nope' is not a commit and a branch 'topic' cannot be created from it\n", true},
		{"-b invalid name", []string{"-b", "bad..name"}, 128, "fatal: 'bad..name' is not a valid branch name\n", false},
		{"-B invalid name", []string{"-B", "bad..name", "HEAD"}, 128, "fatal: 'bad..name' is not a valid branch name\n", false},
		{"-b without name", []string{"-b"}, 129, "error: switch `b' requires a value\n", false},
		{"-B without name", []string{"-B"}, 129, "error: switch `B' requires a value\n", false},
		{"-b with pathspec", []string{"-b", "q", "HEAD", "a.txt"}, 128, "fatal: Cannot update paths and switch to branch 'q' at the same time.\n", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := makeTwoCommitRepo(t)
			main := currentBranch(t, dir)
			head := checkoutRev(t, dir, "HEAD")
			var topic string
			if tc.preExist {
				mustExec(t, dir, "branch", "topic", "HEAD~1")
				topic = checkoutRev(t, dir, "refs/heads/topic")
			}
			res, err := Exec(context.Background(), dir, append([]string{"checkout"}, tc.args...))
			if err != nil {
				t.Fatalf("checkout %v: %v", tc.args, err)
			}
			if res.ExitCode != tc.exit || res.Stderr != tc.stderr {
				t.Errorf("exit=%d stderr=%q, want exit=%d stderr=%q", res.ExitCode, res.Stderr, tc.exit, tc.stderr)
			}
			if cur := currentBranch(t, dir); cur != main {
				t.Errorf("current branch = %q, want %q unchanged", cur, main)
			}
			if got := checkoutRev(t, dir, "HEAD"); got != head {
				t.Errorf("HEAD moved to %s", got)
			}
			if tc.preExist {
				if got := checkoutRev(t, dir, "refs/heads/topic"); got != topic {
					t.Errorf("existing branch topic moved/deleted: %s, want %s", got, topic)
				}
			}
		})
	}
}

// TestCheckoutForceBRefusesBranchInOtherWorktree: -B must not reset a
// branch checked out by another worktree.
func TestCheckoutForceBRefusesBranchInOtherWorktree(t *testing.T) {
	dir := makeTwoCommitRepo(t)
	mustExec(t, dir, "branch", "side", "HEAD~1")
	wtPath := filepath.Join(t.TempDir(), "side-wt")
	mustExec(t, dir, "worktree", "add", wtPath, "side")
	side := checkoutRev(t, dir, "refs/heads/side")
	before := checkoutState(t, dir)

	// Asserted directly: git 2.43 still allows this.
	res, err := Exec(context.Background(), dir, []string{"checkout", "-B", "side", "HEAD"})
	if err != nil {
		t.Fatalf("checkout -B side: %v", err)
	}
	if res.ExitCode != 128 || !strings.HasPrefix(res.Stderr, "fatal: 'side' is already used by worktree at ") {
		t.Fatalf("exit=%d stderr=%q, want 128 already used by worktree", res.ExitCode, res.Stderr)
	}
	if got := checkoutRev(t, dir, "refs/heads/side"); got != side {
		t.Errorf("side moved to %s, want %s", got, side)
	}
	if after := checkoutState(t, dir); after != before {
		t.Errorf("refused but changed the repository:\n--- before\n%s\n--- after\n%s", before, after)
	}
}

// TestCheckoutNewBranchRefusesDirty: a start point that would overwrite a
// local change is refused, as in host git, before any ref is written.
func TestCheckoutNewBranchRefusesDirty(t *testing.T) {
	for _, flag := range []string{"-b", "-B"} {
		t.Run(flag, func(t *testing.T) {
			dir := makeTwoCommitRepo(t)
			if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("dirty\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			res, err := Exec(context.Background(), dir, []string{"checkout", flag, "topic", "HEAD~1"})
			if err != nil || res.ExitCode != 1 || !strings.Contains(res.Stderr, "would be overwritten by checkout:\n\ta.txt\n") {
				t.Fatalf("got %+v, %v, want exit 1 naming a.txt", res, err)
			}
			if res, _ := Exec(context.Background(), dir, []string{"rev-parse", "--verify", "-q", "refs/heads/topic"}); res != nil && res.ExitCode == 0 {
				t.Errorf("topic was created by a refused checkout")
			}
			if got := readA(t, dir); got != "dirty\n" {
				t.Errorf("local change lost: a.txt = %q", got)
			}
		})
	}
}

func TestNativeCheckoutFileMatchesHostGit(t *testing.T) {
	needHostGit(t)
	for _, tc := range []struct{ sub, file string }{
		{"", "other.txt"}, // staged content differs from HEAD
		{"", "gone.txt"},
		{"dir", "c.txt"},
		{"dir", "../a.txt"},
		{"", "untracked.txt"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			host, native := pathspecRepo(t), pathspecRepo(t)
			for _, repo := range []string{host, native} {
				write(t, repo, "other.txt", "unstaged\n")
			}
			args := []string{"checkout", "--", tc.file}
			out, stderr, code := hostGitCode(t, filepath.Join(host, tc.sub), args...)
			got, err := Exec(t.Context(), filepath.Join(native, tc.sub), args)
			if err != nil || got.ExitCode != code || got.Stdout != out || got.Stderr != stderr {
				t.Fatalf("checkout = %+v, %v; git = %d %q %q", got, err, code, out, stderr)
			}
			for _, probe := range [][]string{{"ls-files", "--stage"}, {"status", "--porcelain"}, {"diff"}, {"symbolic-ref", "HEAD"}} {
				if want, got := hostGit(t, host, probe...), hostGit(t, native, probe...); got != want {
					t.Errorf("git %v = %q, want %q", probe, got, want)
				}
			}
		})
	}
}

func TestNativeCheckoutFileReplacesSymlink(t *testing.T) {
	needHostGit(t)
	repo := pathspecRepo(t)
	name := filepath.Join(repo, "a.txt")
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("b.txt", name); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	mustExec(t, repo, "checkout", "--", "a.txt")
	if got := readA(t, repo); got != "one\n" {
		t.Errorf("restored file = %q", got)
	}
	if got, err := os.ReadFile(filepath.Join(repo, "b.txt")); err != nil || string(got) != "two\n" {
		t.Errorf("symlink target = %q, %v", got, err)
	}
}

func TestSwitchCreateMatchesHostGit(t *testing.T) {
	needHostGit(t)
	t.Setenv("LC_ALL", "C")
	seed := makeTwoCommitRepo(t)
	for _, args := range [][]string{
		{"-c", "review/X"},
		{"--create", "topic", "HEAD~1"},
		{"-C", "existing", "HEAD~1"},
		{"--force-create", "existing"},
		{"-C", "new"},
		{"-q", "-c", "quiet"},
		{"-c", "existing"},
		{"-c", "topic", "missing"},
		{"-c"},
		{"--force-create"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			host, native := t.TempDir(), t.TempDir()
			for _, dir := range []string{host, native} {
				hostGit(t, dir, "clone", "-q", seed, ".")
				hostGit(t, dir, "branch", "existing")
				if args[0] == "-c" && len(args) == 2 {
					write(t, dir, "a.txt", "staged\n")
					hostGit(t, dir, "add", "a.txt")
					write(t, dir, "a.txt", "unstaged\n")
				}
			}
			argv := append([]string{"switch"}, args...)
			out, diag, code := hostGitCode(t, host, argv...)
			got, err := Exec(t.Context(), native, argv)
			if err != nil || got == nil || got.ExitCode != code || got.Stdout != out || got.Stderr != diag {
				t.Fatalf("native %+v, %v; host (%q, %q, %d)", got, err, out, diag, code)
			}
			for _, probe := range [][]string{{"symbolic-ref", "HEAD"}, {"show-ref", "--heads"}, {"ls-files", "--stage"}, {"diff"}} {
				if want, got := hostGit(t, host, probe...), hostGit(t, native, probe...); got != want {
					t.Errorf("%q: got %q, want %q", probe, got, want)
				}
			}
		})
	}
}

func TestCheckoutHeadAndPreviousBranch(t *testing.T) {
	seed := makeTwoCommitRepo(t)
	main := currentBranch(t, seed)
	t.Setenv("LC_ALL", "C")
	steps := [][]string{
		{"checkout", "-q", "-b", "side"},
		{"checkout", "-q", main},
		{"checkout", "HEAD"},
		{"checkout", "-q", "HEAD"},
		{"checkout", "@"},
		{"switch", "-q", "-"},
		{"checkout", "-q", "side"},
		{"switch", "-q", "-"},
		{"checkout", "-B", "topic"},
		{"checkout", "--detach", "HEAD"},
		{"switch", "-C", "topic", "HEAD"},
	}
	branches := []string{"side", main, main, main, main, "side", "side", "side", "topic", "", "topic"}
	outputs := []string{"", "", "M\ta.txt\n", "", "M\ta.txt\n", "", "", "", "M\ta.txt\n", "M\ta.txt\n", "M\ta.txt\n"}
	host := ""
	if _, err := os.Stat("/usr/bin/git"); err == nil {
		host = t.TempDir()
		hostGit(t, host, "clone", "-q", seed, ".")
		hostGit(t, host, "branch", "--unset-upstream")
		write(t, host, "a.txt", "local work\n")
	}
	write(t, seed, "a.txt", "local work\n")
	for i, args := range steps {
		got := mustExec(t, seed, args...)
		if got.Stdout != outputs[i] {
			t.Fatalf("%v stdout = %q, want %q", args, got.Stdout, outputs[i])
		}
		branch := mustExec(t, seed, "branch", "--show-current").Stdout
		if strings.TrimSpace(branch) != branches[i] || readA(t, seed) != "local work\n" {
			t.Fatalf("%v branch = %q, worktree = %q", args, branch, readA(t, seed))
		}
		if host != "" {
			out, _, code := hostGitCode(t, host, args...)
			if code != 0 || out != got.Stdout || hostGit(t, host, "branch", "--show-current") != branch {
				t.Fatalf("%v: host (%d, %q), native (%d, %q)", args, code, out, got.ExitCode, got.Stdout)
			}
		}
	}
}
