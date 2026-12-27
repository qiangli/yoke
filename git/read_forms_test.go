package git

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func TestNativeReadForms(t *testing.T) {
	dir := t.TempDir()
	repo, err := gogit.PlainInitWithOptions(dir, &gogit.PlainInitOptions{
		InitOptions: gogit.InitOptions{DefaultBranch: plumbing.NewBranchReferenceName("main")},
	})
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "d")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	file := "d/é space"
	pwrite(t, filepath.Join(dir, file), "old\n")
	pwrite(t, filepath.Join(dir, "a"), "root\n")
	pwrite(t, filepath.Join(dir, ".gitignore"), "ignored\n")
	for _, name := range []string{file, "a", ".gitignore"} {
		if _, err := wt.Add(name); err != nil {
			t.Fatal(err)
		}
	}
	who := &object.Signature{Name: "Test", Email: "t@example.invalid", When: time.Unix(1700000000, 0).UTC()}
	parent, err := wt.Commit("first\n", &gogit.CommitOptions{Author: who, Committer: who})
	if err != nil {
		t.Fatal(err)
	}
	pwrite(t, filepath.Join(dir, file), "Needle\nnew\n")
	blob, err := wt.Add(file)
	if err != nil {
		t.Fatal(err)
	}
	tip, err := wt.Commit("second\n", &gogit.CommitOptions{Author: who, Committer: who})
	if err != nil {
		t.Fatal(err)
	}
	c, err := repo.CommitObject(tip)
	if err != nil {
		t.Fatal(err)
	}
	tag, err := repo.CreateTag("annotated", tip, &gogit.CreateTagOptions{Tagger: who, Message: "tag"})
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Storer.SetReference(plumbing.NewHashReference(plumbing.NewBranchReferenceName("topic/sub"), parent)); err != nil {
		t.Fatal(err)
	}
	pwrite(t, filepath.Join(dir, "a"), "staged\n")
	if _, err := wt.Add("a"); err != nil {
		t.Fatal(err)
	}
	pwrite(t, filepath.Join(dir, file), "local needle\r\n")
	pwrite(t, filepath.Join(dir, "ignored"), "not searched\n")
	pwrite(t, filepath.Join(sub, "untracked name"), "not searched\n")

	q := `"d/\303\251 space"`
	qs := `"\303\251 space"`
	abbr := tip.String()[:7]
	cases := []struct {
		code int
		out  string
		args []string
	}{
		{128, "HEAD:missing\n", []string{"rev-parse", "HEAD:missing"}},
		{128, "", []string{"rev-parse", "--verify", "HEAD^{blob}"}},
		{0, c.TreeHash.String() + "\n" + c.TreeHash.String() + "\n", []string{"rev-parse", "HEAD^{tree}", "annotated^{tree}"}},
		{0, "main *\ntopic/sub  \n", []string{"branch", "--list", "--format=%(refname:short) %(HEAD)"}},
		{0, "second\x00\n" + file + "\x00", []string{"log", "-1", "--format=%s", "--name-only", "-z"}},
		{0, "2\t1\t" + q + "\n", []string{"show", "--numstat", "--format=", "HEAD"}},
		{0, " 1 file changed, 2 insertions(+), 1 deletion(-)\n", []string{"show", "--shortstat", "--format=", "HEAD"}},
		{0, "", []string{"diff-tree", "--quiet", "HEAD", "HEAD"}},
		{0, qs + ":1\n", []string{"grep", "-c", "-e", "local", "-e", "needle"}},
		{0, qs + ":1:local needle\r\n", []string{"grep", "-nwv", "Needle"}},

		{0, "main\n", []string{"symbolic-ref", "HEAD", "--short", "-q"}},
		{0, c.TreeHash.String() + "\n", []string{"rev-parse", "HEAD^{tree}"}},
		{0, parent.String() + "\n", []string{"rev-parse", "--verify", "HEAD^1^{commit}"}},
		{0, tip.String() + "\n", []string{"rev-parse", "annotated^{}"}},
		{0, tag.Hash().String() + "\n", []string{"rev-parse", "annotated^{object}"}},
		{0, blob.String() + "\n", []string{"rev-parse", "-q", "--verify", "annotated:./é space"}},
		{0, "  topic/sub\n", []string{"branch", "--list", "top*"}},
		{0, "M\t" + q + "\n", []string{"show", "--name-status", "--format=", "HEAD", "--", "é space"}},
		{0, abbr + " second\n" + q + "\n", []string{"show", "--oneline", "--name-only", "--", "."}},
		{0, "second\n\n" + q + "\n", []string{"log", "-1", "--format=%s", "--name-only", "--", "."}},
		{0, "second\n" + q + "\n\nfirst\n" + q + "\n", []string{"log", "--pretty=format:%s", "--name-only", "--", "."}},
		{0, "second\n\n " + q + " | 3 ++-\n 1 file changed, 2 insertions(+), 1 deletion(-)\n", []string{"show", "--format=%s", "--stat", "--", "."}},
		{0, q + "\n", []string{"diff-tree", "--name-only", "--no-commit-id", "-r", "HEAD", "--", "."}},
		{0, "M\td\n", []string{"diff-tree", "HEAD^", "HEAD", "--name-status"}},
		{0, "M\ta\n", []string{"diff-index", "--cached", "--name-status", "HEAD", "../a"}},
		{0, "", []string{"diff-index", "--quiet", "--cached", "HEAD", "--", "."}},
		{1, "", []string{"diff-files", "--quiet", "--", "."}},
		{0, "M  a\x00 M " + file + "\x00?? d/untracked name\x00", []string{"status", "-z"}},
		{1, qs + "\n", []string{"ls-files", "--error-unmatch", "--", "é space", "missing"}},
		{0, qs + "\n", []string{"ls-files", "--error-unmatch", "--", "*space"}},
		{1, "", []string{"rev-parse", "--verify", "-q", "HEAD:missing"}},
		{0, qs + ":1:local needle\r\n", []string{"grep", "-nF", "needle", "--", "*space"}},
		{0, "HEAD:" + qs + ":1:Needle\n", []string{"grep", "-niE", "^needle|old$", "HEAD", "--", "."}},
		{0, "HEAD:" + qs + "\n", []string{"grep", "-l", "Needle", "HEAD"}},
		{1, "", []string{"grep", "-qiF", "local", "HEAD", "--", "."}},
	}
	t.Setenv("LC_ALL", "C")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_OPTIONAL_LOCKS", "0")
	for _, tc := range cases {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			cwd := sub
			indexPath := filepath.Join(dir, ".git", "index")
			before, err := os.ReadFile(indexPath)
			if err != nil {
				t.Fatal(err)
			}
			got, err := Exec(context.Background(), cwd, tc.args)
			if err != nil || got.ExitCode != tc.code || got.Stdout != tc.out {
				t.Fatalf("native = %+v, %v, want (%q, %d)", got, err, tc.out, tc.code)
			}
			after, err := os.ReadFile(indexPath)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("read changed index: %v", err)
			}
			if _, err := os.Stat("/usr/bin/git"); err == nil {
				cmd := exec.Command("/usr/bin/git", tc.args...)
				cmd.Dir = cwd
				var out, diag bytes.Buffer
				cmd.Stdout, cmd.Stderr = &out, &diag
				err := cmd.Run()
				if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != got.ExitCode || out.String() != got.Stdout {
					t.Fatalf("host = (%q, %v, %q), native = (%q, %d)", out.String(), err, diag.String(), got.Stdout, got.ExitCode)
				}
			}
		})
	}
}

func TestNativeReadConflictAndLinkedWorktree(t *testing.T) {
	dir := t.TempDir()
	repo, err := gogit.PlainInitWithOptions(dir, &gogit.PlainInitOptions{
		InitOptions: gogit.InitOptions{DefaultBranch: plumbing.NewBranchReferenceName("main")},
	})
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	pwrite(t, filepath.Join(dir, "old name"), "needle\n")
	pwrite(t, filepath.Join(dir, "conflict"), "base\n")
	for _, name := range []string{"old name", "conflict"} {
		if _, err := wt.Add(name); err != nil {
			t.Fatal(err)
		}
	}
	who := &object.Signature{Name: "Test", Email: "t@example.invalid", When: time.Unix(1700000000, 0).UTC()}
	tip, err := wt.Commit("initial\n", &gogit.CommitOptions{Author: who, Committer: who})
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Storer.SetReference(plumbing.NewHashReference(plumbing.NewBranchReferenceName("topic"), tip)); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LC_ALL", "C")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_OPTIONAL_LOCKS", "0")
	check := func(cwd, want string, code int, args ...string) {
		t.Helper()
		got, err := Exec(context.Background(), cwd, args)
		if err != nil || got.Stdout != want || got.ExitCode != code {
			t.Fatalf("%v: native = %+v, %v, want (%q, %d)", args, got, err, want, code)
		}
		if _, err := os.Stat("/usr/bin/git"); err == nil {
			cmd := exec.Command("/usr/bin/git", args...)
			cmd.Dir = cwd
			var out, diag bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &diag
			err := cmd.Run()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code || out.String() != want {
				t.Fatalf("%v: host = (%q, %v, %q), want (%q, %d)", args, out.String(), err, diag.String(), want, code)
			}
		}
	}
	linked := filepath.Join(t.TempDir(), "linked")
	if result, err := Exec(context.Background(), dir, []string{"worktree", "add", linked, "topic"}); err != nil || result.ExitCode != 0 {
		t.Fatalf("linked worktree setup: %+v, %v", result, err)
	}
	check(linked, "topic\n", 0, "symbolic-ref", "--short", "HEAD")
	check(linked, "+ main\n* topic\n", 0, "branch", "--list", "*")
	check(linked, "HEAD:old name:1:needle\n", 0, "grep", "-n", "needle", "HEAD")
	check(linked, "", 0, "status", "-z")

	idx, err := repo.Storer.Index()
	if err != nil {
		t.Fatal(err)
	}
	conflict, err := idx.Entry("conflict")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := idx.Remove("conflict"); err != nil {
		t.Fatal(err)
	}
	for i, data := range []string{"base\n", "ours\n", "theirs\n"} {
		entry := *conflict
		entry.Stage = index.Stage(i + 1)
		entry.Hash = storeBlobBytes(t, repo, []byte(data))
		idx.Entries = append(idx.Entries, &entry)
	}
	old, err := idx.Entry("old name")
	if err != nil {
		t.Fatal(err)
	}
	old.Name = "new name"
	if err := os.Rename(filepath.Join(dir, "old name"), filepath.Join(dir, old.Name)); err != nil {
		t.Fatal(err)
	}
	if err := repo.Storer.SetIndex(idx); err != nil {
		t.Fatal(err)
	}
	pwrite(t, filepath.Join(dir, "conflict"), "<<<<<<< HEAD\nours\n=======\ntheirs\n>>>>>>> topic\n")
	check(dir, "UU conflict\x00R  new name\x00old name\x00", 0, "status", "-z")
	check(dir, "U\tconflict\n", 0, "diff-index", "--cached", "--name-status", "HEAD", "conflict")
	check(dir, "", 1, "diff-files", "--quiet", "--", "conflict")
	check(dir, "conflict\n", 0, "ls-files", "--error-unmatch", "conflict")
	check(dir, "conflict:1:<<<<<<< HEAD\n", 0, "grep", "-nF", "<<<<<<<", "--", "conflict")
}
