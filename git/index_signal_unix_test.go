//go:build unix

package git

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

func TestInterruptedIndexLock(t *testing.T) {
	if path := os.Getenv("YOKE_INDEX_SIGNAL_TEST_LOCK"); path != "" {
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
		os.Stdout.WriteString("locked\n")
		select {}
	}
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			dir := safetyRepo(t)
			path := filepath.Join(dir, ".git", "index.lock")
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestInterruptedIndexLock$")
			cmd.Env = append(os.Environ(), "YOKE_INDEX_SIGNAL_TEST_LOCK="+dir)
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
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err == nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != sig {
				t.Fatalf("exit %v, want signal %v", err, sig)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatal("lock survived", err)
			}
		})
	}
}
