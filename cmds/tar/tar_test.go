package tarcmd

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/coreutils/tool"
)

// runTool is the canonical test harness shape for cmds packages
// (output captured AFTER Run).
func runTool(t *testing.T, dir string, stdin io.Reader, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	if stdin == nil {
		stdin = strings.NewReader("")
	}
	var out, errb bytes.Buffer
	rc := &tool.RunContext{
		Ctx:   context.Background(),
		Dir:   dir,
		Stdio: tool.Stdio{In: stdin, Out: &out, Err: &errb},
	}
	code = cmd.Run(rc, args)
	return out.String(), errb.String(), code
}

// makeTree builds the source tree used by the roundtrip tests and
// returns the fixed mtime stamped on src/a.txt.
func makeTree(t *testing.T, dir string) time.Time {
	t.Helper()
	src := filepath.Join(dir, "src")
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("alpha\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	// WriteFile perms are umask-filtered; pin the mode explicitly.
	if err := os.Chmod(filepath.Join(src, "a.txt"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "sub", "b.txt"), []byte("beta\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mtime := time.Date(2024, 3, 14, 15, 9, 26, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(src, "a.txt"), mtime, mtime); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink("a.txt", filepath.Join(src, "link")); err != nil {
			t.Fatal(err)
		}
	}
	return mtime
}

func TestCreateListExtractRoundtrip(t *testing.T) {
	dir := t.TempDir()
	mtime := makeTree(t, dir)

	_, errb, code := runTool(t, dir, nil, "-cf", "a.tar", "src")
	if code != 0 {
		t.Fatalf("create: code=%d err=%q", code, errb)
	}

	out, _, code := runTool(t, dir, nil, "-tf", "a.tar")
	if code != 0 {
		t.Fatalf("list: code=%d", code)
	}
	for _, want := range []string{"src/\n", "src/a.txt\n", "src/sub/\n", "src/sub/b.txt\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("list missing %q in:\n%s", want, out)
		}
	}
	if runtime.GOOS != "windows" && !strings.Contains(out, "src/link\n") {
		t.Errorf("list missing symlink entry:\n%s", out)
	}

	dest := filepath.Join(dir, "dest")
	if err := os.Mkdir(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	_, errb, code = runTool(t, dir, nil, "-xf", "a.tar", "-C", "dest")
	if code != 0 {
		t.Fatalf("extract: code=%d err=%q", code, errb)
	}
	got, err := os.ReadFile(filepath.Join(dest, "src", "a.txt"))
	if err != nil || string(got) != "alpha\n" {
		t.Fatalf("extracted a.txt = %q, %v", got, err)
	}
	got, err = os.ReadFile(filepath.Join(dest, "src", "sub", "b.txt"))
	if err != nil || string(got) != "beta\n" {
		t.Fatalf("extracted b.txt = %q, %v", got, err)
	}
	fi, err := os.Stat(filepath.Join(dest, "src", "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !fi.ModTime().Equal(mtime) {
		t.Errorf("mtime not preserved: got %v want %v", fi.ModTime(), mtime)
	}
	if runtime.GOOS != "windows" {
		if perm := fi.Mode().Perm(); perm != 0o640 {
			t.Errorf("mode not preserved: got %o want 640", perm)
		}
		target, err := os.Readlink(filepath.Join(dest, "src", "link"))
		if err != nil || target != "a.txt" {
			t.Errorf("symlink not preserved: %q, %v", target, err)
		}
	}
}

func TestGzipRoundtripAndOldStyle(t *testing.T) {
	dir := t.TempDir()
	makeTree(t, dir)

	// old option style: bundled letters without dash, f consumes operand
	_, errb, code := runTool(t, dir, nil, "czf", "a.tgz", "src")
	if code != 0 {
		t.Fatalf("old-style czf: code=%d err=%q", code, errb)
	}
	out, _, code := runTool(t, dir, nil, "tzf", "a.tgz")
	if code != 0 || !strings.Contains(out, "src/a.txt\n") {
		t.Fatalf("old-style tzf: code=%d out=%q", code, out)
	}

	// gzip auto-detection on read (no -z)
	out, _, code = runTool(t, dir, nil, "-tf", "a.tgz")
	if code != 0 || !strings.Contains(out, "src/a.txt\n") {
		t.Fatalf("auto-detect gzip: code=%d out=%q", code, out)
	}

	dest := filepath.Join(dir, "dest")
	_, errb, code = runTool(t, dir, nil, "-xzf", "a.tgz", "-C", "dest")
	if code == 0 {
		t.Fatalf("extract to missing -C dir should fail")
	}
	if err := os.Mkdir(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	_, errb, code = runTool(t, dir, nil, "-xzf", "a.tgz", "-C", "dest")
	if code != 0 {
		t.Fatalf("extract -z: code=%d err=%q", code, errb)
	}
	if got, err := os.ReadFile(filepath.Join(dest, "src", "sub", "b.txt")); err != nil || string(got) != "beta\n" {
		t.Fatalf("extracted b.txt = %q, %v", got, err)
	}
}

func TestListFromStdinAndCreateToStdout(t *testing.T) {
	dir := t.TempDir()
	makeTree(t, dir)

	// create to stdout (-f -); verbose goes to stderr then
	out, errb, code := runTool(t, dir, nil, "-cvf", "-", "src")
	if code != 0 {
		t.Fatalf("create to stdout: code=%d", code)
	}
	if !strings.Contains(errb, "src/a.txt\n") {
		t.Errorf("-cv with stdout archive should list on stderr, got %q", errb)
	}

	// list the bytes back via stdin
	lst, _, code := runTool(t, dir, strings.NewReader(out), "-tf", "-")
	if code != 0 || !strings.Contains(lst, "src/a.txt\n") {
		t.Fatalf("list from stdin: code=%d out=%q", code, lst)
	}
}

func archiveNames(t *testing.T, data []byte) []string {
	t.Helper()
	tr := tar.NewReader(bytes.NewReader(data))
	var names []string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return names
		}
		if err != nil {
			t.Fatalf("invalid tar stream: %v", err)
		}
		names = append(names, hdr.Name)
	}
}

func archiveNameSet(t *testing.T, data []byte) map[string]bool {
	t.Helper()
	names := make(map[string]bool)
	for _, name := range archiveNames(t, data) {
		names[name] = true
	}
	return names
}

func TestCreateExcludePatternsPruneDirectoriesAndKeepStdoutArchiveValid(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"tree/keep.txt":             "keep",
		"tree/nested/remove.tmp":    "tmp",
		"tree/pruned/also-keep.txt": "must be pruned",
	} {
		full := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Exercise the reported -cf form and old-style cf. In both cases f must
	// consume - as the archive name before the long options are processed.
	for _, prefix := range [][]string{{"-cf", "-"}, {"cf", "-"}} {
		args := append(prefix, "--exclude=tree/pruned", "--exclude", "*.tmp", "tree")
		out, errb, code := runTool(t, dir, nil, args...)
		if code != 0 {
			t.Fatalf("create with excludes %v: code=%d err=%q", prefix, code, errb)
		}
		names := archiveNames(t, []byte(out))
		got := strings.Join(names, "\n")
		if !strings.Contains(got, "tree/\n") || !strings.Contains(got, "tree/keep.txt") {
			t.Errorf("wanted retained members for %v, got %q", prefix, got)
		}
		for _, unwanted := range []string{"tree/nested/remove.tmp", "tree/pruned/", "tree/pruned/also-keep.txt"} {
			if strings.Contains(got, unwanted) {
				t.Errorf("excluded member %q present for %v in %q", unwanted, prefix, got)
			}
		}
	}
}

func writeFiles(t *testing.T, dir string, files ...string) {
	t.Helper()
	for _, name := range files {
		full := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCreateExcludeGNUDefaultMatching(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir,
		"top/foo", "top/sub/foo", "top/foobar", "top/sub/keep",
		"top/prune/deep/hidden", "top/file1.txt", "top/filea.txt", "top/fileb.txt", "top/filec.txt",
	)

	tests := []struct {
		name     string
		patterns []string
		present  []string
		absent   []string
	}{
		{
			name:     "unanchored basename",
			patterns: []string{"foo"},
			present:  []string{"top/foobar"},
			absent:   []string{"top/foo", "top/sub/foo"},
		},
		{
			name:     "unanchored path suffix",
			patterns: []string{"sub/foo"},
			present:  []string{"top/foo"},
			absent:   []string{"top/sub/foo"},
		},
		{
			name:     "directory pruning",
			patterns: []string{"prune"},
			present:  []string{"top/sub/keep"},
			absent:   []string{"top/prune/", "top/prune/deep/hidden"},
		},
		{
			name:     "GNU bracket negation",
			patterns: []string{"file[!b].txt"},
			present:  []string{"top/fileb.txt"},
			absent:   []string{"top/filea.txt", "top/filec.txt"},
		},
		{
			name:     "POSIX named bracket class",
			patterns: []string{"file[[:digit:]].txt"},
			present:  []string{"top/foo", "top/filea.txt", "top/fileb.txt", "top/filec.txt"},
			absent:   []string{"top/file1.txt"},
		},
		{
			name:     "wildcard crosses slash",
			patterns: []string{"sub*keep"},
			present:  []string{"top/foo"},
			absent:   []string{"top/sub/keep"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := []string{"-cf", "-"}
			for i, pattern := range tt.patterns {
				if i%2 == 0 {
					args = append(args, "--exclude="+pattern)
				} else {
					args = append(args, "--exclude", pattern)
				}
			}
			args = append(args, "top")
			out, errb, code := runTool(t, dir, nil, args...)
			if code != 0 {
				t.Fatalf("create: code=%d err=%q", code, errb)
			}
			names := archiveNameSet(t, []byte(out))
			for _, want := range tt.present {
				if !names[want] {
					t.Errorf("missing retained member %q in %v", want, names)
				}
			}
			for _, unwanted := range tt.absent {
				if names[unwanted] {
					t.Errorf("excluded member %q present in %v", unwanted, names)
				}
			}
		})
	}
}

func TestTarRejectsLongOptionAbbreviationsBeforeOrderedScan(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, "tree/foo")
	for _, arg := range []string{"--excl=foo", "--excl", "--ex=foo"} {
		_, errb, code := runTool(t, dir, nil, "-cf", "-", arg, "tree")
		if code != 2 || !strings.Contains(errb, "not supported") || !strings.Contains(errb, "pure-Go") {
			t.Errorf("tar %s: code=%d err=%q", arg, code, errb)
		}
	}
}

func TestCreateExcludeMatchesDotOperandMemberNames(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, "foo", "keep")
	out, errb, code := runTool(t, dir, nil, "-cf", "-", "--exclude=./foo", ".")
	if code != 0 {
		t.Fatalf("create: code=%d err=%q", code, errb)
	}
	names := archiveNameSet(t, []byte(out))
	if !names["./"] || names["./foo"] || !names["./keep"] {
		t.Fatalf("archive members = %v, want directory header and unexcluded ./keep only", names)
	}
}

func TestCreateExcludeRepeatedFormsAndArchiveDestinations(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, "top/foo", "top/drop.tmp", "top/keep")

	for _, archive := range []string{"-", "named.tar"} {
		t.Run(archive, func(t *testing.T) {
			out, errb, code := runTool(t, dir, nil, "-cf", archive,
				"--exclude=foo", "--exclude", "*.tmp", "top")
			if code != 0 {
				t.Fatalf("create: code=%d err=%q", code, errb)
			}
			data := []byte(out)
			if archive != "-" {
				var err error
				data, err = os.ReadFile(filepath.Join(dir, archive))
				if err != nil {
					t.Fatal(err)
				}
			}
			names := archiveNameSet(t, data)
			if !names["top/keep"] || names["top/foo"] || names["top/drop.tmp"] {
				t.Fatalf("archive members = %v", names)
			}
		})
	}
}

func TestCreateExcludeIsPositionalForDashedAndOldStyle(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, "a/foo", "a/keep", "b/a/foo", "b/keep")

	for _, prefix := range [][]string{{"-cf", "-"}, {"cf", "-"}} {
		args := append(append([]string(nil), prefix...), "a", "--exclude=a/foo", "b")
		out, errb, code := runTool(t, dir, nil, args...)
		if code != 0 {
			t.Fatalf("create %v: code=%d err=%q", prefix, code, errb)
		}
		names := archiveNameSet(t, []byte(out))
		if !names["a/foo"] {
			t.Errorf("later exclusion retroactively filtered a for %v: %v", prefix, names)
		}
		if names["b/a/foo"] {
			t.Errorf("cumulative exclusion did not filter b for %v: %v", prefix, names)
		}
		if !names["b/keep"] {
			t.Errorf("missing retained b member for %v: %v", prefix, names)
		}
	}
}

func TestCreateAllExcludedProducesValidArchive(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, "only/file")
	for _, archive := range []string{"-", "empty.tar"} {
		out, errb, code := runTool(t, dir, nil, "-cf", archive, "--exclude=only", "only")
		if code != 0 {
			t.Fatalf("create %q: code=%d err=%q", archive, code, errb)
		}
		data := []byte(out)
		if archive != "-" {
			var err error
			data, err = os.ReadFile(filepath.Join(dir, archive))
			if err != nil {
				t.Fatal(err)
			}
		}
		if names := archiveNames(t, data); len(names) != 0 {
			t.Fatalf("all-excluded archive %q contains %q", archive, names)
		}
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("forced write failure") }

func TestCreateReportsFailingWriter(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, "file")
	var errb bytes.Buffer
	rc := &tool.RunContext{
		Ctx: context.Background(),
		Dir: dir,
		Stdio: tool.Stdio{
			In:  strings.NewReader(""),
			Out: failingWriter{},
			Err: &errb,
		},
	}
	if code := cmd.Run(rc, []string{"-cf", "-", "file"}); code != 1 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	if !strings.Contains(errb.String(), "forced write failure") {
		t.Fatalf("missing writer error: %q", errb.String())
	}
}

func TestExcludeOnlySupportedForCreateAndUnsupportedVariantsFailLoudly(t *testing.T) {
	dir := t.TempDir()
	makeTree(t, dir)
	if _, errb, code := runTool(t, dir, nil, "-tf", "a.tar", "--exclude=*.tmp"); code != 2 || !strings.Contains(errb, "only supported with -c") {
		t.Errorf("exclude with list: code=%d err=%q", code, errb)
	}
	if _, errb, code := runTool(t, dir, nil, "-cf", "a.tar", "--exclude-from=patterns", "src"); code != 2 || !strings.Contains(errb, "exclude-from") || !strings.Contains(errb, "pure-Go") {
		t.Errorf("unsupported exclusion variant: code=%d err=%q", code, errb)
	}
}

func TestVerboseListing(t *testing.T) {
	dir := t.TempDir()
	makeTree(t, dir)
	if _, _, code := runTool(t, dir, nil, "-cf", "a.tar", "src"); code != 0 {
		t.Fatal("create failed")
	}
	out, _, code := runTool(t, dir, nil, "-tvf", "a.tar")
	if code != 0 {
		t.Fatalf("tv: code=%d", code)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	var aline string
	for _, l := range lines {
		if strings.HasSuffix(l, " src/a.txt") {
			aline = l
		}
		if strings.HasPrefix(l, "d") && !strings.Contains(l, "drwx") {
			t.Errorf("dir line lacks d-perms: %q", l)
		}
	}
	if aline == "" {
		t.Fatalf("no -tv line for src/a.txt in:\n%s", out)
	}
	// permissions owner/group size date name
	if runtime.GOOS != "windows" && !strings.HasPrefix(aline, "-rw-r-----") {
		t.Errorf("perm string: %q", aline)
	}
	if !strings.Contains(aline, " 6 ") { // len("alpha\n")
		t.Errorf("size missing in %q", aline)
	}
	if !strings.Contains(aline, "/") || !strings.Contains(aline, "-03-14 ") && !strings.Contains(aline, "2024-") {
		t.Errorf("date/owner missing in %q", aline)
	}
}

func TestStripComponents(t *testing.T) {
	dir := t.TempDir()
	makeTree(t, dir)
	if _, _, code := runTool(t, dir, nil, "-cf", "a.tar", "src"); code != 0 {
		t.Fatal("create failed")
	}
	dest := filepath.Join(dir, "flat")
	if err := os.Mkdir(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	_, errb, code := runTool(t, dir, nil, "-xf", "a.tar", "-C", "flat", "--strip-components=1")
	if code != 0 {
		t.Fatalf("strip: code=%d err=%q", code, errb)
	}
	if got, err := os.ReadFile(filepath.Join(dest, "a.txt")); err != nil || string(got) != "alpha\n" {
		t.Fatalf("stripped a.txt = %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(dest, "src")); !os.IsNotExist(err) {
		t.Errorf("src/ should not exist after --strip-components=1")
	}
	// only valid with -x
	_, errb, code = runTool(t, dir, nil, "-tf", "a.tar", "--strip-components=1")
	if code != 2 || !strings.Contains(errb, "strip-components") {
		t.Errorf("strip with -t: code=%d err=%q", code, errb)
	}
}

func TestMemberSelection(t *testing.T) {
	dir := t.TempDir()
	makeTree(t, dir)
	if _, _, code := runTool(t, dir, nil, "-cf", "a.tar", "src"); code != 0 {
		t.Fatal("create failed")
	}
	out, _, code := runTool(t, dir, nil, "-tf", "a.tar", "src/a.txt")
	if code != 0 || strings.TrimSpace(out) != "src/a.txt" {
		t.Errorf("member select: code=%d out=%q", code, out)
	}
	// directory operand selects everything beneath
	out, _, code = runTool(t, dir, nil, "-tf", "a.tar", "src/sub")
	if code != 0 || !strings.Contains(out, "src/sub/b.txt\n") {
		t.Errorf("dir member select: code=%d out=%q", code, out)
	}
	_, errb, code := runTool(t, dir, nil, "-tf", "a.tar", "nope")
	if code != 1 || !strings.Contains(errb, "Not found in archive") {
		t.Errorf("missing member: code=%d err=%q", code, errb)
	}
}

// writeRawArchive writes a tar with arbitrary member names — used to
// craft hostile archives.
func writeRawArchive(t *testing.T, path string, names map[string]string) {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, content := range names {
		hdr := &tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPathTraversalRefused(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "dest")
	if err := os.Mkdir(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	writeRawArchive(t, filepath.Join(dir, "evil.tar"), map[string]string{
		"../evil.txt":      "pwned",
		"ok/../../zap.txt": "pwned",
		"safe.txt":         "fine",
	})
	_, errb, code := runTool(t, dir, nil, "-xf", "evil.tar", "-C", "dest")
	if code != 1 {
		t.Fatalf("traversal extract: code=%d err=%q", code, errb)
	}
	if !strings.Contains(errb, "refusing to extract") {
		t.Errorf("missing refusal diagnostic: %q", errb)
	}
	if _, err := os.Stat(filepath.Join(dir, "evil.txt")); !os.IsNotExist(err) {
		t.Fatalf("evil.txt escaped the target directory")
	}
	if _, err := os.Stat(filepath.Join(dir, "zap.txt")); !os.IsNotExist(err) {
		t.Fatalf("zap.txt escaped the target directory")
	}
	if got, err := os.ReadFile(filepath.Join(dest, "safe.txt")); err != nil || string(got) != "fine" {
		t.Fatalf("safe member should still extract: %q, %v", got, err)
	}
}

func TestAbsoluteMemberRefusedOnExtract(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "dest")
	if err := os.Mkdir(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	writeRawArchive(t, filepath.Join(dir, "abs.tar"), map[string]string{
		"/abs.txt": "pwned",
	})
	_, errb, code := runTool(t, dir, nil, "-xf", "abs.tar", "-C", "dest")
	if code != 1 || !strings.Contains(errb, "absolute") {
		t.Errorf("absolute member: code=%d err=%q", code, errb)
	}
}

func TestLeadingSlashStrippedOnCreate(t *testing.T) {
	dir := t.TempDir()
	abs := filepath.Join(dir, "f.txt")
	if err := os.WriteFile(abs, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		t.Skip("absolute-operand member naming differs with drive letters")
	}
	_, errb, code := runTool(t, dir, nil, "-cf", "a.tar", abs)
	if code != 0 || !strings.Contains(errb, "Removing leading '/'") {
		t.Fatalf("create abs: code=%d err=%q", code, errb)
	}
	out, _, _ := runTool(t, dir, nil, "-tf", "a.tar")
	if strings.HasPrefix(out, "/") {
		t.Errorf("member name kept leading slash: %q", out)
	}
}

func TestUsageErrors(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"-f", "a.tar"}, "You must specify one of"},
		{[]string{"-ctf", "a.tar"}, "may not specify more than one"},
		{[]string{"-r", "x"}, "no archive file specified"},
		{[]string{"-cf", "a.tar"}, "Cowardly refusing to create an empty archive"},
	}
	for _, c := range cases {
		_, errb, code := runTool(t, dir, nil, c.args...)
		if code != 2 || !strings.Contains(errb, c.want) {
			t.Errorf("tar %v: code=%d err=%q (want %q)", c.args, code, errb, c.want)
		}
	}
	// unknown flag: contract error
	_, errb, code := runTool(t, dir, nil, "--frobnicate")
	if code != 2 || !strings.Contains(errb, "frobnicate") || !strings.Contains(errb, "pure-Go") {
		t.Errorf("unknown flag: code=%d err=%q", code, errb)
	}
	// missing archive file
	_, errb, code = runTool(t, dir, nil, "-tf", "nope.tar")
	if code != 1 || !strings.Contains(errb, "Cannot open") {
		t.Errorf("missing archive: code=%d err=%q", code, errb)
	}
}

func TestHelpAndVersion(t *testing.T) {
	out, _, code := runTool(t, t.TempDir(), nil, "--help")
	if code != 0 || !strings.Contains(out, "Usage: tar") {
		t.Errorf("--help: code=%d out=%q", code, out)
	}
	out, _, code = runTool(t, t.TempDir(), nil, "--version")
	if code != 0 || !strings.Contains(out, "tar") {
		t.Errorf("--version: code=%d out=%q", code, out)
	}
}

func TestExtractVerbosePrintsNames(t *testing.T) {
	dir := t.TempDir()
	makeTree(t, dir)
	if _, _, code := runTool(t, dir, nil, "-cf", "a.tar", "src"); code != 0 {
		t.Fatal("create failed")
	}
	dest := filepath.Join(dir, "dest")
	if err := os.Mkdir(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	out, _, code := runTool(t, dir, nil, "-xvf", "a.tar", "-C", "dest")
	if code != 0 || !strings.Contains(out, "src/a.txt\n") {
		t.Errorf("-xv: code=%d out=%q", code, out)
	}
}

func TestNotGzipWithZ(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "junk.tgz"), []byte("not gzip at all"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, errb, code := runTool(t, dir, nil, "-tzf", "junk.tgz")
	if code != 1 || !strings.Contains(errb, "not in gzip format") {
		t.Errorf("bad gzip: code=%d err=%q", code, errb)
	}
}

// sanity: the gzip stream a -z archive produces really is gzip
func TestCreateZProducesGzip(t *testing.T) {
	dir := t.TempDir()
	makeTree(t, dir)
	if _, _, code := runTool(t, dir, nil, "-czf", "a.tgz", "src"); code != 0 {
		t.Fatal("create -z failed")
	}
	f, err := os.Open(filepath.Join(dir, "a.tgz"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("not gzip: %v", err)
	}
	tr := tar.NewReader(zr)
	if _, err := tr.Next(); err != nil {
		t.Fatalf("not a tar inside gzip: %v", err)
	}
}

// writeOrderedArchive writes members in the given order (writeRawArchive's
// map loses order), with explicit types, gzip-compressed when gz is set.
func writeOrderedArchive(t *testing.T, path string, gz bool, hdrs []*tar.Header, bodies []string) {
	t.Helper()
	var buf bytes.Buffer
	var w io.Writer = &buf
	var zw *gzip.Writer
	if gz {
		zw = gzip.NewWriter(&buf)
		w = zw
	}
	tw := tar.NewWriter(w)
	for i, hdr := range hdrs {
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if bodies[i] != "" {
			if _, err := tw.Write([]byte(bodies[i])); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if zw != nil {
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func stdoutFixture(t *testing.T, dir string, gz bool) string {
	t.Helper()
	name := "s.tar"
	if gz {
		name = "s.tgz"
	}
	hdrs := []*tar.Header{
		{Name: "./", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "./z.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 4},
		{Name: "./agent.yaml", Typeflag: tar.TypeReg, Mode: 0o644, Size: 9},
		{Name: "./lnk", Typeflag: tar.TypeSymlink, Linkname: "z.txt", Mode: 0o777},
		{Name: "./d/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "./d/a.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 2},
	}
	bodies := []string{"", "zed\n", "name: x\n\n", "", "", "A\n"}
	writeOrderedArchive(t, filepath.Join(dir, name), gz, hdrs, bodies)
	return name
}

// assertNoExtraction fails if anything other than the archive itself
// appeared in dir.
func assertNoExtraction(t *testing.T, dir, archive string) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if e.Name() != archive {
			t.Errorf("-O must not touch the filesystem; found %q", e.Name())
		}
	}
}

func TestExtractToStdoutSelectedMemberGzip(t *testing.T) {
	dir := t.TempDir()
	arc := stdoutFixture(t, dir, true)
	// The reported invocation: tar -xzOf archive ./agent.yaml
	out, errb, code := runTool(t, dir, nil, "-xzOf", arc, "./agent.yaml")
	if code != 0 || out != "name: x\n\n" || errb != "" {
		t.Fatalf("-xzOf member: code=%d out=%q err=%q", code, out, errb)
	}
	assertNoExtraction(t, dir, arc)
}

func TestExtractToStdoutArchiveOrderRegularOnly(t *testing.T) {
	dir := t.TempDir()
	arc := stdoutFixture(t, dir, false)
	// All members: regular-file contents concatenated in archive order;
	// dirs and symlinks contribute nothing.
	for _, args := range [][]string{
		{"-xOf", arc},
		{"-x", "--to-stdout", "-f", arc},
		{"xOf", arc},
	} {
		out, errb, code := runTool(t, dir, nil, args...)
		if code != 0 || out != "zed\nname: x\n\nA\n" || errb != "" {
			t.Errorf("%v: code=%d out=%q err=%q", args, code, out, errb)
		}
	}
	// Operand order does not reorder output: archive order wins.
	out, _, code := runTool(t, dir, nil, "-xOf", arc, "./d", "./z.txt")
	if code != 0 || out != "zed\nA\n" {
		t.Errorf("operand order: code=%d out=%q", code, out)
	}
	assertNoExtraction(t, dir, arc)
}

func TestExtractToStdoutVerboseNamesGoToStderr(t *testing.T) {
	dir := t.TempDir()
	arc := stdoutFixture(t, dir, false)
	out, errb, code := runTool(t, dir, nil, "-xvOf", arc, "./z.txt")
	if code != 0 || out != "zed\n" || errb != "./z.txt\n" {
		t.Errorf("-xvO: code=%d out=%q err=%q", code, out, errb)
	}
	assertNoExtraction(t, dir, arc)
}

func TestExtractToStdoutMissingMemberAndModeErrors(t *testing.T) {
	dir := t.TempDir()
	arc := stdoutFixture(t, dir, false)
	out, errb, code := runTool(t, dir, nil, "-xOf", arc, "./z.txt", "nope")
	if code != 1 || out != "zed\n" || !strings.Contains(errb, "nope: Not found in archive") {
		t.Errorf("missing member: code=%d out=%q err=%q", code, out, errb)
	}
	if _, errb, code := runTool(t, dir, nil, "-tOf", arc); code != 2 || !strings.Contains(errb, "only supported with -x") {
		t.Errorf("-O without -x: code=%d err=%q", code, errb)
	}
	assertNoExtraction(t, dir, arc)
	// Plain -x still extracts to the filesystem.
	if _, errb, code := runTool(t, dir, nil, "-xf", arc, "./z.txt"); code != 0 {
		t.Fatalf("plain extract: code=%d err=%q", code, errb)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "z.txt")); err != nil || string(b) != "zed\n" {
		t.Errorf("plain extract content: %q %v", b, err)
	}
}

func TestJSONListing(t *testing.T) {
	dir := t.TempDir()
	makeTree(t, dir)

	_, errb, code := runTool(t, dir, nil, "-cf", "a.tar", "src")
	if code != 0 {
		t.Fatalf("create: code=%d err=%q", code, errb)
	}

	// -tf a.tar --json
	out, errb, code := runTool(t, dir, nil, "-tf", "a.tar", "--json")
	if code != 0 {
		t.Fatalf("list --json: code=%d err=%q", code, errb)
	}
	var entries []map[string]any
	if err := json.Unmarshal([]byte(out), &entries); err != nil {
		t.Fatalf("unmarshal json: %v\noutput: %s", err, out)
	}
	if len(entries) < 3 {
		t.Fatalf("expected at least 3 entries, got %d", len(entries))
	}
	for _, e := range entries {
		if e["filename"] == nil || e["flags"] == nil || e["date"] == nil {
			t.Errorf("missing required keys in entry: %+v", e)
		}
	}

	// -tvf a.tar --json produces same valid JSON
	outV, errbV, codeV := runTool(t, dir, nil, "-tvf", "a.tar", "--json")
	if codeV != 0 || outV != out {
		t.Fatalf("tvf --json mismatch: code=%d err=%q", codeV, errbV)
	}

	// --json on create or extract must be rejected
	if _, errb, code := runTool(t, dir, nil, "-cf", "b.tar", "src", "--json"); code != 2 || !strings.Contains(errb, "--json is only supported with -t") {
		t.Errorf("expected usage error on -c --json, got code=%d err=%q", code, errb)
	}
	if _, errb, code := runTool(t, dir, nil, "-xf", "a.tar", "--json"); code != 2 || !strings.Contains(errb, "--json is only supported with -t") {
		t.Errorf("expected usage error on -x --json, got code=%d err=%q", code, errb)
	}
}

// GNU tar's -h follows symlinks and its -V names the volume. Here they are the
// short forms of --help and --version, so next to other words they printed that
// text, wrote no archive and reported success.
func TestHelpLettersInARealCommandAreRefused(t *testing.T) {
	for _, args := range [][]string{
		{"-chf", "o.tar", "f"}, {"-h", "-cf", "o.tar", "f"}, {"-cf", "o.tar", "-h", "f"},
		{"-V", "label", "-cf", "o.tar", "f"}, {"-cVf", "o.tar", "f"},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "f"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		out, errb, code := runTool(t, dir, nil, args...)
		if code == 0 || out != "" || !strings.Contains(errb, "not supported") {
			t.Errorf("tar %v: code %d, out %q, err %q", args, code, out, errb)
		}
	}
	// A file called like the letter, a value, and the plain questions stay.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "-h"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, errb, code := runTool(t, dir, nil, "-cfh", "--", "-h"); code != 0 {
		t.Errorf("tar -cfh -- -h: code %d, err %q", code, errb)
	}
	for _, arg := range []string{"-h", "-V", "--help", "--version"} {
		if out, errb, code := runTool(t, dir, nil, arg); code != 0 || out == "" {
			t.Errorf("tar %s: code %d, err %q", arg, code, errb)
		}
	}
}

// Without -f, GNU tar as shipped uses standard input and output:
// git archive REV | tar -x -C DIR.
func TestNoArchiveFileUsesStdio(t *testing.T) {
	dir := t.TempDir()
	makeTree(t, dir)
	for _, z := range []string{"", "z"} {
		archive, errb, code := runTool(t, dir, nil, "-c"+z, "src")
		if code != 0 || archive == "" {
			t.Fatalf("tar -c%s: code=%d err=%q", z, code, errb)
		}
		names, errb, code := runTool(t, dir, strings.NewReader(archive), "-t"+z)
		if code != 0 || !strings.Contains(names, "src/a.txt") {
			t.Fatalf("tar -t%s: code=%d out=%q err=%q", z, code, names, errb)
		}
		dest := t.TempDir()
		if _, errb, code := runTool(t, dir, strings.NewReader(archive), "-x"+z, "-C", dest); code != 0 {
			t.Fatalf("tar -x%s: code=%d err=%q", z, code, errb)
		}
		want, err := os.ReadFile(filepath.Join(dir, "src", "a.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(filepath.Join(dest, "src", "a.txt")); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("tar -x%s: got %q, %v", z, got, err)
		}
	}
}

func TestNoArchiveFileRefusesTerminal(t *testing.T) {
	old := isTerminal
	isTerminal = func(any) bool { return true }
	t.Cleanup(func() { isTerminal = old })
	dir := t.TempDir()
	makeTree(t, dir)
	for _, args := range [][]string{{"-c", "src"}, {"-t"}, {"-x"}} {
		out, errb, code := runTool(t, dir, nil, args...)
		if code != 2 || out != "" || !strings.Contains(errb, "terminal; use -f FILE") {
			t.Errorf("tar %v: code=%d out=%d bytes err=%q", args, code, len(out), errb)
		}
	}
}
