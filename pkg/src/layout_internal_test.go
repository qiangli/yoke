package src

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing/object"
	srchome "github.com/qiangli/yoke/pkg/src/home"
)

func TestResolveBusyLegacyCheckout(t *testing.T) {
	type renameCase struct {
		name string
		err  error
	}
	cases := []renameCase{
		{"busy", syscall.EBUSY},
		{"unrelated failure", syscall.EIO},
	}
	if runtime.GOOS == "windows" {
		cases = append(cases,
			renameCase{"access denied", syscall.Errno(5)},
			renameCase{"sharing violation", syscall.Errno(32)},
		)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home, legacy, dest := initLegacyBashy(t)
			stderr, err := os.CreateTemp(t.TempDir(), "stderr")
			if err != nil {
				t.Fatal(err)
			}
			prevStderr, prevRename := os.Stderr, renameCheckout
			t.Cleanup(func() {
				os.Stderr, renameCheckout = prevStderr, prevRename
				_ = stderr.Close()
			})
			os.Stderr = stderr
			renameCheckout = func(from, to string) error {
				return &os.LinkError{Op: "rename", Old: from, New: to, Err: tc.err}
			}

			got, err := ResolveCheckout(home, "bashy")
			if tc.err == syscall.EIO {
				if !errors.Is(err, tc.err) {
					t.Fatalf("ResolveCheckout = %q, %v, want %v", got, err, tc.err)
				}
				return
			}
			if err != nil || got != legacy {
				t.Fatalf("ResolveCheckout = %q, %v, want %q", got, err, legacy)
			}
			notice, err := os.ReadFile(stderr.Name())
			if err != nil {
				t.Fatal(err)
			}
			checkRelocationNotice(t, string(notice), legacy)
			checkDeferredRelocation(t, legacy, dest)

			renameCheckout = os.Rename
			got, err = ResolveCheckout(home, "bashy")
			if err != nil || got != dest {
				t.Fatalf("ResolveCheckout retry = %q, %v, want %q", got, err, dest)
			}
			if got := srchome.RelocatedCheckout(legacy); got != dest {
				t.Fatalf("completed relocation points at %q, want %q", got, dest)
			}
		})
	}
}

func TestFetchBusyLegacyCheckout(t *testing.T) {
	home, legacy, dest := initLegacyBashy(t)
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_OFFLINE", "1")
	prevRename := renameCheckout
	t.Cleanup(func() { renameCheckout = prevRename })
	renameCheckout = func(from, to string) error {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: syscall.EBUSY}
	}
	run := func(args ...string) (string, string) {
		t.Helper()
		var out, stderr bytes.Buffer
		cmd := NewSrcCmd()
		cmd.SetOut(&out)
		cmd.SetErr(&stderr)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("src %v: %v", args, err)
		}
		return out.String(), stderr.String()
	}
	out, notice := run("fetch", "bashy")
	if !strings.Contains(out, legacy+" already at ") {
		t.Fatalf("src fetch = %q, want existing checkout at %q", out, legacy)
	}
	checkRelocationNotice(t, notice, legacy)
	checkDeferredRelocation(t, legacy, dest)
	resolvedLegacy, err := filepath.EvalSymlinks(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := RequireManagedCheckout(home, "bashy", legacy); err != nil || got != resolvedLegacy {
		t.Fatalf("RequireManagedCheckout = %q, %v, want %q", got, err, resolvedLegacy)
	}

	renameCheckout = os.Rename
	out, notice = run("fetch", "bashy")
	if !strings.Contains(out, dest+" already at ") || notice != "" {
		t.Fatalf("src fetch retry = %q, stderr %q, want existing checkout at %q", out, notice, dest)
	}
}

func TestWindowsCheckoutRenameErrors(t *testing.T) {
	for _, code := range []syscall.Errno{5, 32} { // ERROR_ACCESS_DENIED, ERROR_SHARING_VIOLATION
		err := &os.LinkError{Op: "rename", Err: code}
		if !checkoutInUse(err, "windows") || checkoutInUse(err, "linux") {
			t.Errorf("rename errno %d should be treated as in use only on Windows", code)
		}
	}
}

func initLegacyBashy(t *testing.T) (home, legacy, dest string) {
	t.Helper()
	home = t.TempDir()
	legacy = filepath.Join(home, "src", "bashy")
	dest = filepath.Join(home, "src", "github.com", "qiangli", "bashy")
	r, err := gogit.PlainInit(legacy, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.CreateRemote(&config.RemoteConfig{Name: "origin", URLs: []string{"https://github.com/qiangli/bashy.git"}}); err != nil {
		t.Fatal(err)
	}
	w, err := r.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "README.md"), []byte("legacy checkout\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Add("README.md"); err != nil {
		t.Fatal(err)
	}
	head, err := w.Commit("legacy checkout", &gogit.CommitOptions{Author: &object.Signature{
		Name: "Test", Email: "test@example.com", When: time.Unix(1, 0),
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASHY_SRC_COMMIT", head.String())
	return home, legacy, dest
}

func checkRelocationNotice(t *testing.T, notice, legacy string) {
	t.Helper()
	for _, want := range []string{legacy, "in use", "bashy service status", "bashy service stop NAME", "bashy src fetch bashy", "bashy service start NAME"} {
		if !strings.Contains(notice, want) {
			t.Errorf("relocation notice = %q, want %q", notice, want)
		}
	}
}

func checkDeferredRelocation(t *testing.T, legacy, dest string) {
	t.Helper()
	if raw, err := os.ReadFile(filepath.Join(legacy, "README.md")); err != nil || string(raw) != "legacy checkout\n" {
		t.Fatalf("legacy README = %q, %v", raw, err)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("destination exists after failed rename: %v", err)
	}
	if got := srchome.RelocatedCheckout(legacy); got != legacy {
		t.Fatalf("deferred relocation points at %q, want %q", got, legacy)
	}
	record, err := os.ReadFile(srchome.RelocationRecord(legacy))
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if got := filepath.Join(filepath.Dir(legacy), filepath.FromSlash(strings.TrimSpace(string(record)))); got != dest {
		t.Fatalf("relocation record points at %q, want %q", got, dest)
	}
}
