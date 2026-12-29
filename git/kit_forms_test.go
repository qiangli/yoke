package git

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The git forms the POSIX harness kit's local scripts write (todo
// 2c6cfe42), each run natively and with host git on the same repository:
// stdout, stderr and exit status must match.

func kitFormsRepo(t *testing.T) string {
	t.Helper()
	needHostGit(t)
	if runtime.GOOS == "windows" {
		t.Skip("symlink and executable fixtures")
	}
	d := t.TempDir()
	hostGit(t, d, "init", "-q", "-b", "main")
	write(t, d, "a", "a\n")
	write(t, d, "s/b", "b\n")
	write(t, d, "s/t/x", "x\n")
	write(t, d, "old", "o\n")
	write(t, d, ".gitignore", "ign\nbuild/\n")
	write(t, d, "run", "#!/bin/sh\n")
	if err := os.Chmod(filepath.Join(d, "run"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("run", filepath.Join(d, "lnk")); err != nil {
		t.Fatal(err)
	}
	hostGit(t, d, "add", "-A")
	hostGit(t, d, "-c", "core.hooksPath=/dev/null", "commit", "-q", "-m", "one")
	hostGit(t, d, "tag", "-a", "v1", "-m", "v1")
	write(t, d, "a", "a2\n")
	write(t, d, "s/t/y", "y\n")
	hostGit(t, d, "rm", "-q", "old")
	hostGit(t, d, "add", "-A")
	hostGit(t, d, "-c", "core.hooksPath=/dev/null", "commit", "-q", "-m", "two")
	// Worktree state: untracked, ignored (file and directory), modified.
	write(t, d, "u", "u\n")
	write(t, d, "ud/f", "f\n")
	write(t, d, "ign", "i\n")
	write(t, d, "build/o", "o\n")
	write(t, d, "s/b", "b2\n")
	return d
}

func compareWithHost(t *testing.T, dir string, args ...string) {
	t.Helper()
	res, err := Exec(context.Background(), dir, args)
	if err != nil {
		t.Errorf("git %s: native engine refused it: %v", strings.Join(args, " "), err)
		return
	}
	out, errOut, code := hostGitCode(t, dir, args...)
	if res.Stdout != out || res.Stderr != errOut || res.ExitCode != code {
		t.Errorf("git %s:\nnative: out %q err %q code %d\nhost:   out %q err %q code %d",
			strings.Join(args, " "), res.Stdout, res.Stderr, res.ExitCode, out, errOut, code)
	}
}

func TestKitFormShowRefVerify(t *testing.T) {
	d := kitFormsRepo(t)
	for _, args := range [][]string{
		{"show-ref", "--verify", "refs/heads/main"},
		{"show-ref", "--verify", "--quiet", "refs/heads/main"},
		{"show-ref", "--verify", "--quiet", "refs/heads/nope"},
		{"show-ref", "-q", "--verify", "refs/heads/nope"},
		{"show-ref", "--verify", "refs/heads/nope"},
		{"show-ref", "--verify", "main"},
		{"show-ref", "--verify", "HEAD"},
		{"show-ref", "--verify", "refs/tags/v1"},
		{"show-ref", "--verify", "refs/heads/main", "refs/heads/nope"},
		{"show-ref", "--verify"},
	} {
		compareWithHost(t, d, args...)
	}
}

func TestKitFormCatFileExists(t *testing.T) {
	d := kitFormsRepo(t)
	head := strings.TrimSpace(hostGit(t, d, "rev-parse", "HEAD"))
	for _, args := range [][]string{
		{"cat-file", "-e", head + "^{commit}"},
		{"cat-file", "-e", "HEAD^{commit}"},
		{"cat-file", "-e", "v1^{commit}"},
		{"cat-file", "-e", "HEAD^{tree}"},
		{"cat-file", "-e", head},
		{"cat-file", "-e", "HEAD:a"},
		{"cat-file", "-e", "HEAD:nope"},
		{"cat-file", "-e", "0000000000000000000000000000000000000001"},
		{"cat-file", "-e", "0000000000000000000000000000000000000001^{commit}"},
	} {
		compareWithHost(t, d, args...)
	}
}

func TestKitFormShowRevPath(t *testing.T) {
	d := kitFormsRepo(t)
	for _, args := range [][]string{
		{"show", "HEAD:a"},
		{"show", "HEAD~1:a"},
		{"show", "v1:old"},
		{"show", "HEAD:lnk"},
		{"show", "HEAD:s"},
		{"show", "HEAD:s/"},
		{"show", "HEAD:"},
		{"show", "HEAD:nope"},
		{"show", "nope:a"},
	} {
		compareWithHost(t, d, args...)
	}
}

func TestKitFormDiffNameOnly(t *testing.T) {
	d := kitFormsRepo(t)
	old := strings.TrimSpace(hostGit(t, d, "rev-parse", "HEAD~1"))
	for _, args := range [][]string{
		{"diff", "--name-only", old, "HEAD"},
		{"diff", "--name-only", "HEAD~1", "HEAD"},
		{"diff", "--name-only", "HEAD", "HEAD~1"},
		{"diff", "--name-only", "HEAD~1..HEAD"},
		{"diff", "--name-only", "HEAD~1", "HEAD", "--", "s"},
		{"diff", "--name-only", "HEAD", "HEAD"},
		{"diff", "--name-only", "HEAD"},
	} {
		compareWithHost(t, d, args...)
	}
}

func TestKitFormStatusIgnored(t *testing.T) {
	d := kitFormsRepo(t)
	compareWithHost(t, d, "status", "--porcelain", "--untracked-files=all", "--ignored")
	compareWithHost(t, d, "status", "--porcelain", "-uall", "--ignored")
	// Clean apart from ignored files: the kit's emptiness check must see them.
	c := t.TempDir()
	hostGit(t, c, "init", "-q")
	write(t, c, ".gitignore", "*.o\n")
	hostGit(t, c, "add", "-A")
	hostGit(t, c, "-c", "core.hooksPath=/dev/null", "commit", "-q", "-m", "one")
	compareWithHost(t, c, "status", "--porcelain", "--untracked-files=all", "--ignored")
	write(t, c, "x.o", "o\n")
	compareWithHost(t, c, "status", "--porcelain", "--untracked-files=all", "--ignored")
	if res, err := Exec(context.Background(), c, []string{"status", "--porcelain", "--untracked-files=all", "--ignored"}); err != nil || res.Stdout != "!! x.o\n" {
		t.Fatalf("an ignored file must make the listing non-empty: %+v %v", res, err)
	}
}

// tarListing renders every header field git sets, and each file's bytes.
func tarListing(t *testing.T, b []byte) string {
	t.Helper()
	if len(b)%10240 != 0 {
		t.Errorf("archive length %d is not a multiple of the 10240-byte record", len(b))
	}
	var s strings.Builder
	tr := tar.NewReader(bytes.NewReader(b))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(tr)
		if h.Typeflag == tar.TypeXGlobalHeader {
			fmt.Fprintf(&s, "global pax=%v\n", h.PAXRecords)
			continue
		}
		fmt.Fprintf(&s, "%c %s %o %d %d/%d %s/%s %q %q pax=%v\n", h.Typeflag, h.Name, h.Mode, h.ModTime.Unix(),
			h.Uid, h.Gid, h.Uname, h.Gname, h.Linkname, data, h.PAXRecords)
	}
	return s.String()
}

func TestKitFormArchiveTar(t *testing.T) {
	d := kitFormsRepo(t)
	paths := strings.Fields(hostGit(t, d, "ls-tree", "-r", "--name-only", "HEAD"))
	for _, args := range [][]string{
		append([]string{"archive", "--format=tar", "HEAD", "--"}, paths...),
		{"archive", "--format=tar", "HEAD", "--", "s/t/x", "run"},
		{"archive", "--format=tar", "HEAD", "--", "s"},
		{"archive", "--format=tar", "HEAD"},
		{"archive", "HEAD~1"},
		{"archive", "--format=tar", "v1"},
		{"archive", "--format=tar", "--prefix=p/", "HEAD", "--", "a"},
	} {
		res, err := Exec(context.Background(), d, args)
		if err != nil {
			t.Errorf("git %s: native engine refused it: %v", strings.Join(args, " "), err)
			continue
		}
		out, errOut, code := hostGitCode(t, d, args...)
		if code != 0 || res.ExitCode != 0 {
			t.Errorf("git %s: native code %d err %q, host code %d err %q", strings.Join(args, " "), res.ExitCode, res.Stderr, code, errOut)
			continue
		}
		if n, h := tarListing(t, []byte(res.Stdout)), tarListing(t, []byte(out)); n != h {
			t.Errorf("git %s:\nnative:\n%s\nhost:\n%s", strings.Join(args, " "), n, h)
		}
	}
	// A path operand that matches nothing is an error, as in host git.
	compareWithHost(t, d, "archive", "--format=tar", "HEAD", "--", "nope")
	// A subdirectory archives its subtree.
	sub := filepath.Join(d, "s")
	res, err := Exec(context.Background(), sub, []string{"archive", "--format=tar", "HEAD"})
	if err != nil {
		t.Fatalf("archive from a subdirectory refused: %v", err)
	}
	out, _, _ := hostGitCode(t, sub, "archive", "--format=tar", "HEAD")
	if n, h := tarListing(t, []byte(res.Stdout)), tarListing(t, []byte(out)); n != h {
		t.Errorf("archive from s/:\nnative:\n%s\nhost:\n%s", n, h)
	}
}

// Forms outside the model stay loud (ErrUnsupported), never approximate.
func TestKitFormsUnmodelledStayLoud(t *testing.T) {
	d := kitFormsRepo(t)
	for _, args := range [][]string{
		{"archive", "--format=zip", "HEAD"},
		{"archive", "-o", "x.tar", "HEAD"},
		{"archive", "HEAD", "--", "s/*"},
		{"status", "--porcelain", "--ignored=matching", "-uall"},
		{"show-ref", "main"},
		{"cat-file", "-e", "HEAD^{blob}"},
	} {
		if _, err := Exec(context.Background(), d, args); err == nil {
			t.Errorf("git %s: want ErrUnsupported", strings.Join(args, " "))
		}
	}
}

func TestArchiveLineEndings(t *testing.T) {
	d := setupTestRepo(t)
	commitFiles(t, d, map[string]string{
		".gitattributes": "forced text eol=crlf\nraw -text\n",
		"forced":         "forced\n", "raw": "raw\n", "ordinary": "sample\n", "binary": "a\x00\n",
		"nested/.gitattributes": "local text eol=lf\n", "nested/local": "local\n",
	}, "archive")
	write(t, d, ".gitattributes", "* -text\n")
	write(t, d, "nested/.gitattributes", "* text eol=crlf\n")
	for _, mode := range []string{"true", "input", "false"} {
		runHostApply(t, d, "config", "core.autocrlf", mode)
		args := []string{"archive", "--format=tar", "HEAD"}
		out, stderr, code := hostGitCode(t, d, args...)
		r, err := Exec(t.Context(), d, args)
		if code != 0 || err != nil || r.ExitCode != 0 {
			t.Fatalf("%s: %v %d %q", mode, err, code, stderr)
		}
		if got, want := tarListing(t, []byte(r.Stdout)), tarListing(t, []byte(out)); got != want {
			t.Errorf("%s: got %s want %s", mode, got, want)
		}
	}
}
