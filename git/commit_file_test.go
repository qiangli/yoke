package git

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	gogit "github.com/go-git/go-git/v5"
)

func TestNativeCommitFile(t *testing.T) {
	const message = "\nSubject \t\n\n \n# Body\t\n \r\n\n"
	const wantMessage = "Subject\n\n# Body\n"
	tests := []struct {
		name string
		args []string
		all  bool
	}{
		{"-F file", []string{"-q", "-F", "message.txt", "--allow-empty"}, false},
		{"--file=file", []string{"-q", "--file=message.txt", "--allow-empty"}, false},
		{"--file file", []string{"-q", "--file", "message.txt", "--allow-empty"}, false},
		{"-F -", []string{"-q", "-a", "-F", "-"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := setupTestRepo(t)
			// The message path is relative to the command directory, even in a subdirectory.
			cwd := filepath.Join(dir, "sub")
			if err := os.Mkdir(cwd, 0o755); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(cwd, "message.txt")
			if err := os.WriteFile(file, []byte(message), 0o644); err != nil {
				t.Fatal(err)
			}
			if tt.all {
				if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("updated\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				in, err := os.Open(file)
				if err != nil {
					t.Fatal(err)
				}
				oldStdin := os.Stdin
				os.Stdin = in
				t.Cleanup(func() {
					os.Stdin = oldStdin
					in.Close()
				})
			}
			ctx := context.Background()
			args := append([]string{"-c", "user.name=Test User", "-c", "user.email=test@example.com", "commit"}, tt.args...)
			res, err := Exec(ctx, cwd, args)
			if err != nil || res == nil || *res != (ExecResult{}) {
				t.Fatalf("quiet commit = %+v, %v", res, err)
			}
			repo, err := gogit.PlainOpen(dir)
			if err != nil {
				t.Fatal(err)
			}
			head, err := repo.Head()
			if err != nil {
				t.Fatal(err)
			}
			commit, err := repo.CommitObject(head.Hash())
			if err != nil {
				t.Fatal(err)
			}
			if commit.Message != wantMessage {
				t.Errorf("commit message = %q, want %q", commit.Message, wantMessage)
			}
			parent, err := commit.Parent(0)
			if err != nil {
				t.Fatal(err)
			}
			if (commit.TreeHash != parent.TreeHash) != tt.all {
				t.Errorf("tree changed = %v, want %v", commit.TreeHash != parent.TreeHash, tt.all)
			}
			if tt.all {
				tracked, err := commit.File("hello.txt")
				if err != nil {
					t.Fatal(err)
				}
				if contents, err := tracked.Contents(); err != nil || contents != "updated\n" {
					t.Errorf("committed hello.txt = %q, %v", contents, err)
				}
				if _, err := commit.File("sub/message.txt"); err == nil {
					t.Error("-a committed the untracked message file")
				}
			}
		})
	}
}

func TestNativeCommitFileConflictsWithMessage(t *testing.T) {
	dir := setupTestRepo(t)
	for _, args := range [][]string{
		{"commit", "-m", "inline", "-F", "missing.txt"},
		{"commit", "--file=missing.txt", "-m", ""},
	} {
		res, err := Exec(context.Background(), dir, args)
		want := ExecResult{Stderr: "fatal: Option -m cannot be combined with -F\n", ExitCode: 128}
		if err != nil || res == nil || *res != want {
			t.Errorf("%v = %+v, %v, want %+v", args, res, err, want)
		}
	}
}
