package git

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Branches made from those of a remote are git's: which are guessed, what they
// follow, and what is refused.
func TestRemoteBranchesAreGits(t *testing.T) {
	src := safetyRepo(t)
	id := []string{"-c", "user.name=t", "-c", "user.email=t@example.com"}
	mustRealGit(t, src, "branch", "side")
	mustRealGit(t, src, "branch", "feat/x")
	mustRealGit(t, src, "tag", "tt")
	mustRealGit(t, src, "checkout", "-q", "-b", "more")
	write(t, src, "only", "2\n")
	mustRealGit(t, src, "add", "only")
	mustRealGit(t, src, append(id, "commit", "-q", "-m", "2")...)
	mustRealGit(t, src, "checkout", "-q", "master")
	second := []string{"remote add up " + src, "fetch -q up"}
	for _, tc := range []struct {
		before []string
		file   string
		args   string
	}{
		{args: "checkout side"}, {args: "checkout feat/x"}, {args: "checkout more"}, {args: "switch more"}, {args: "checkout -f more"},
		{args: "checkout side --"}, {args: "checkout nothing --"}, {args: "checkout -- side"}, {args: "checkout nothing"}, {args: "switch nothing"}, {args: "checkout --detach more"},
		{args: "checkout -b n origin/more"}, {args: "checkout -b n origin/master"}, {args: "switch -c n origin/more"}, {args: "checkout -b n refs/remotes/origin/more"},
		{args: "checkout -b n"}, {args: "checkout -b n master"}, {args: "checkout -b n tt"}, {args: "checkout -B side origin/more"},
		{args: "branch n origin/side"}, {args: "branch n master"}, {args: "checkout origin/side"}, {args: "switch origin/side"},
		{args: "checkout side", file: "side"}, {args: "switch side", file: "side"}, {args: "checkout side --", file: "side"}, {args: "checkout more", file: "only"}, {args: "checkout more", file: "hello.txt"},
		{args: "checkout side", before: second}, {args: "switch side", before: second}, {args: "checkout -b n up/more", before: second},
		{args: "checkout side", before: append(second, "config checkout.defaultRemote up")},
		{args: "checkout side", before: []string{"config branch.autoSetupMerge false"}}, {args: "checkout -b n origin/more", before: []string{"config branch.autoSetupMerge simple"}},
		{args: "checkout side", before: []string{"config checkout.guess false"}}, {args: "checkout -b n master", before: []string{"config branch.autoSetupMerge always"}},
		{args: "checkout more", before: []string{"config branch.autoSetupRebase always"}},
		// The short name of the remote's branch is also a tag or a branch.
		{args: "checkout side", before: []string{"tag origin/side origin/more"}}, {args: "switch side", before: []string{"branch origin/side origin/more"}},
		{args: "branch n origin/side", before: []string{"branch origin/side origin/more"}},
		{args: "checkout side", before: []string{"config remote.origin.fetch +refs/heads/*:refs/remotes/o2/*", "fetch -q"}},
		{args: "checkout x", before: []string{"config remote.origin.fetch +refs/heads/feat/*:refs/remotes/team/*", "fetch -q"}},
		{args: "checkout -b n team/x", before: []string{"config remote.origin.fetch +refs/heads/feat/*:refs/remotes/team/*", "fetch -q"}},
		{args: "checkout -b n origin"}, {args: "branch n origin/HEAD"},
	} {
		t.Run(strings.Join(append(tc.before, tc.args, tc.file), " "), func(t *testing.T) {
			var got [2]string
			for i := range got {
				dir := filepath.Join(t.TempDir(), "c")
				mustRealGit(t, "", "clone", "-q", src, dir)
				for _, b := range tc.before {
					mustRealGit(t, dir, strings.Fields(b)...)
				}
				if tc.file != "" {
					write(t, dir, tc.file, "mine\n")
				}
				failed := false
				if i == 0 {
					r, err := Exec(t.Context(), dir, strings.Fields(tc.args))
					if err != nil {
						t.Fatal(err)
					}
					failed = r.ExitCode != 0
				} else {
					_, err := runRealGit(t, dir, strings.Fields(tc.args)...)
					failed = err != nil
				}
				settings, _ := runRealGit(t, dir, "config", "--get-regexp", "^branch[.]")
				lines := strings.Split(settings, "\n")
				sort.Strings(lines)
				got[i] = strings.Join(append(lines, map[bool]string{true: "failed", false: "done"}[failed],
					mustRealGit(t, dir, "status", "--porcelain", "-b"), mustRealGit(t, dir, "for-each-ref")), "\n")
			}
			if got[0] != got[1] {
				t.Errorf("ours:\n%s\ngit:\n%s", got[0], got[1])
			}
		})
	}
}

// A repository without a commit at its HEAD can be cloned, and pushed to.
func TestCloneUnbornIsGits(t *testing.T) {
	src := safetyRepo(t)
	mustRealGit(t, src, "symbolic-ref", "HEAD", "refs/heads/none")
	empty, bare := t.TempDir(), t.TempDir()
	mustRealGit(t, empty, "init", "-q", "-b", "trunk")
	mustRealGit(t, bare, "init", "-q", "--bare", "-b", "trunk")
	for _, from := range []string{src, empty, bare} {
		for _, opt := range []string{"-q", "-n"} {
			ours, theirs := filepath.Join(t.TempDir(), "c"), filepath.Join(t.TempDir(), "c")
			if r := safetyExec(t, "", "clone", opt, from, ours); r.ExitCode != 0 || !strings.Contains(r.Stderr, "warning: ") {
				t.Fatalf("%s: %+v", from, r)
			}
			mustRealGit(t, "", "clone", opt, from, theirs)
			for _, q := range []string{"symbolic-ref HEAD", "for-each-ref", "status --porcelain", "config --get-regexp ^(branch|remote)[.]"} {
				if a, b := mustRealGit(t, ours, strings.Fields(q)...), mustRealGit(t, theirs, strings.Fields(q)...); a != b {
					t.Errorf("%s %s: %q, git %q", from, q, a, b)
				}
			}
		}
	}
	work := filepath.Join(t.TempDir(), "w")
	safetyExec(t, "", "clone", "-q", bare, work)
	write(t, work, "f", "1\n")
	mustRealGit(t, work, "add", "f")
	mustRealGit(t, work, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "1")
	if r := safetyExec(t, work, "push"); r.ExitCode != 0 {
		t.Fatalf("first push: %+v", r)
	}
	if mustRealGit(t, bare, "rev-parse", "trunk") != mustRealGit(t, work, "rev-parse", "HEAD") {
		t.Error("the first push did not arrive")
	}
}

// The settings file is the person's: a command changes its own section only,
// and one that cannot write refuses before anything has moved.
func TestBranchSettingsLeaveTheRestAlone(t *testing.T) {
	src := safetyRepo(t)
	mustRealGit(t, src, "branch", "feat")
	const mine = "# my note\n[remote \"pushes\"]\n\turl = /p\n\tpushurl = /q\n[alias] ; trailing\n\tst = status\n[branch \"feat\"]\n\tdescription = kept\n\tpushRemote = mine\n" +
		"[branch \"q\"]\n\trebase = merges\n[url \"https://h.invalid/\"]\n\tinsteadOf = gh:\n\tinsteadOf = hub:\n[include]\n\tpath = more\n"
	for _, args := range []string{
		"checkout feat", "switch feat", "checkout -b z origin/feat", "branch z origin/feat", "remote add up /x", "remote set-url origin /y", "remote set-url pushes /y",
		"push -q -u origin HEAD:refs/heads/pushed", "push -u origin master",
	} {
		t.Run(args, func(t *testing.T) {
			var got [2]string
			for i := range got {
				dir := filepath.Join(t.TempDir(), "c")
				mustRealGit(t, "", "clone", "-q", src, dir)
				path := filepath.Join(dir, ".git", "config")
				before, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				before = append(before, mine...)
				if err := os.WriteFile(path, before, 0o600); err != nil {
					t.Fatal(err)
				}
				if i == 0 {
					r, err := Exec(t.Context(), dir, strings.Fields(args))
					if err != nil && errors.Is(err, ErrUnsupported) {
						t.Skip("not native")
					}
					if err != nil || r.ExitCode != 0 {
						t.Fatalf("%+v %v", r, err)
					}
				} else {
					mustRealGit(t, dir, strings.Fields(args)...)
				}
				after, _ := os.ReadFile(path)
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				got[i] = info.Mode().String() + "\n" + string(after)
			}
			if got[0] != got[1] {
				t.Errorf("ours:\n%s\ngit:\n%s", got[0], got[1])
			}
		})
	}
	for _, args := range []string{"checkout feat", "switch -c z origin/feat", "branch z origin/feat"} {
		dir := filepath.Join(t.TempDir(), "c")
		mustRealGit(t, "", "clone", "-q", src, dir)
		write(t, dir, ".git/config.lock", "")
		before, _ := os.ReadFile(filepath.Join(dir, ".git", "config"))
		r, err := Exec(t.Context(), dir, strings.Fields(args))
		if err != nil || r.ExitCode == 0 || !strings.Contains(r.Stderr, "could not lock config file") {
			t.Errorf("%s with the settings locked: %+v %v", args, r, err)
		}
		after, _ := os.ReadFile(filepath.Join(dir, ".git", "config"))
		if string(before) != string(after) || mustRealGit(t, dir, "branch", "--list", "z", "feat") != "" || !strings.Contains(mustRealGit(t, dir, "symbolic-ref", "HEAD"), "master") {
			t.Errorf("%s changed something before it refused", args)
		}
		if _, err := os.Stat(filepath.Join(dir, ".git", "config.lock")); err != nil {
			t.Errorf("%s removed another's lock", args)
		}
	}
}

// Git refuses an ambiguous start point too, but only after the files moved.
func TestAmbiguousStartChangesNothing(t *testing.T) {
	src := safetyRepo(t)
	mustRealGit(t, src, "branch", "side")
	dir := filepath.Join(t.TempDir(), "c")
	mustRealGit(t, "", "clone", "-q", src, dir)
	mustRealGit(t, dir, "tag", "origin/side")
	r, err := Exec(t.Context(), dir, []string{"checkout", "-b", "n", "origin/side"})
	if err != nil || r.ExitCode != 128 || !strings.Contains(r.Stderr, "ambiguous object name: 'origin/side'") {
		t.Errorf("%+v %v", r, err)
	}
	if out := mustRealGit(t, dir, "branch", "--list", "n"); out != "" {
		t.Errorf("made %q", out)
	}
}
