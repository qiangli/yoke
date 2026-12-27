//go:build unix

package git

import (
	"bufio"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestCommitInterruptedIndexLock(t *testing.T) {
	if path := os.Getenv("YOKE_INDEX_SIGNAL_TEST_LOCK"); path != "" {
		if os.Getenv("YOKE_IGNORE_HUP") == "1" {
			signal.Ignore(syscall.SIGHUP)
		}
		repo, err := openRepo(path)
		if err != nil {
			t.Fatal(err)
		}
		wt, err := repo.Worktree()
		if err != nil {
			t.Fatal(err)
		}
		release, err := lockWriteIndex(repo, wt)
		if err != nil {
			t.Fatal(err)
		}
		defer release(false, &err)
		finish, err := prepareOrigHead(repo, plumbing.ZeroHash)
		if err != nil {
			t.Fatal(err)
		}
		defer finish(false)
		os.Stdout.WriteString("locked\n")
		select {}
	}
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, 0} {
		t.Run(sig.String(), func(t *testing.T) {
			dir := safetyRepo(t)
			path := filepath.Join(dir, ".git", "index.lock")
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestCommitInterruptedIndexLock$")
			cmd.Env = append(os.Environ(), "YOKE_INDEX_SIGNAL_TEST_LOCK="+dir)
			if sig == 0 {
				cmd.Env = append(cmd.Env, "YOKE_IGNORE_HUP=1")
			}
			pipe, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err = cmd.Start(); err != nil {
				t.Fatal(err)
			}
			if line, err := bufio.NewReader(pipe).ReadString('\n'); err != nil || line != "locked\n" {
				t.Fatal(line, err)
			}
			if sig == 0 {
				if e := cmd.Process.Signal(syscall.SIGHUP); e != nil {
					t.Fatal(e)
				}
				time.Sleep(100 * time.Millisecond)
				if _, e := os.Stat(path); e != nil {
					t.Error("ignored HUP removed lock", e)
				}
				sig = syscall.SIGTERM
			}
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err == nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != sig {
				t.Fatalf("exit %v, want signal %v", err, sig)
			}
			if _, err := os.Stat(filepath.Join(dir, ".git", "ORIG_HEAD.lock")); !os.IsNotExist(err) {
				t.Fatal("ORIG_HEAD lock survived", err)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatal("lock survived", err)
			}
		})
	}
}

func TestCheckoutMergeUmask(t *testing.T) {
	dir := safetyRepo(t)
	repo, e := openRepo(dir)
	if e != nil {
		t.Fatal(e)
	}
	head, e := repo.Head()
	if e != nil {
		t.Fatal(e)
	}
	commit, e := repo.CommitObject(head.Hash())
	if e != nil {
		t.Fatal(e)
	}
	tree, e := commit.Tree()
	if e != nil {
		t.Fatal(e)
	}
	old := syscall.Umask(0077)
	defer syscall.Umask(old)
	entry := tree.Entries[0]
	entry.Mode = filemode.Executable
	if _, e := writeBlobToWorktree(repo, dir, "checkout-new", entry); e != nil {
		t.Fatal(e)
	}
	if _, _, e := writeBytesBlob(repo, dir, "merge-new", []byte("x"), filemode.Regular); e != nil {
		t.Fatal(e)
	}
	for name, want := range map[string]os.FileMode{"checkout-new": 0700, "merge-new": 0600} {
		fi, e := os.Stat(filepath.Join(dir, name))
		if e != nil {
			t.Fatal(e)
		}
		if fi.Mode().Perm() != want {
			t.Fatal(name, fi.Mode())
		}
	}
}
