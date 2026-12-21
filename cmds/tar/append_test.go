package tarcmd

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runAppendCase(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, stderr, code := runTool(t, dir, nil, args...)
	if code != 0 {
		t.Fatalf("tar %q: exit %d: %s", args, code, stderr)
	}
	return out
}

func TestAppend(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, "first", "work/.vsc-phase-gate", "second", "third", "fourth")
	// Two zero blocks inside a member are not the trailer.
	first := strings.Repeat("\x00", 1024) + "tail"
	if err := os.WriteFile(filepath.Join(dir, "first"), []byte(first), 0644); err != nil {
		t.Fatal(err)
	}
	runAppendCase(t, dir, "-cf", "a.tar", "first")
	t.Setenv("COPYFILE_DISABLE", "1")
	runAppendCase(t, dir, "-rf", "a.tar", "-C", "work", ".vsc-phase-gate")
	if got := runAppendCase(t, dir, "-tf", "a.tar"); got != "first\n.vsc-phase-gate\n" {
		t.Fatalf("after -rf: %q", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "names"), []byte("third\nfourth\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runAppendCase(t, dir, "--append", "--file=a.tar", "second", "-T", "names")
	if got := runAppendCase(t, dir, "-xOf", "a.tar", "first"); got != first {
		t.Fatal("append changed the first member")
	}
	if err := os.WriteFile(filepath.Join(dir, "first"), []byte("replacement"), 0644); err != nil {
		t.Fatal(err)
	}
	runAppendCase(t, dir, "rf", "a.tar", "first")
	if got := runAppendCase(t, dir, "-tf", "a.tar"); got != "first\n.vsc-phase-gate\nsecond\nthird\nfourth\nfirst\n" {
		t.Fatalf("after repeat append: %q", got)
	}
	if err := os.Remove(filepath.Join(dir, "first")); err != nil {
		t.Fatal(err)
	}
	runAppendCase(t, dir, "-xf", "a.tar")
	if got, err := os.ReadFile(filepath.Join(dir, "first")); err != nil || string(got) != "replacement" {
		t.Fatalf("last copy should win: %q, %v", got, err)
	}
}

func TestAppendNewAndEmpty(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, "one", "two")
	for _, name := range []string{"new", "empty", "trailer"} {
		if name != "new" {
			var data []byte
			if name == "trailer" {
				data = make([]byte, 10240)
			}
			if err := os.WriteFile(filepath.Join(dir, name), data, 0644); err != nil {
				t.Fatal(err)
			}
		}
		runAppendCase(t, dir, "-rf", name, "one", "two")
		if got := runAppendCase(t, dir, "-tf", name); got != "one\ntwo\n" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestAppendRefusesCompressed(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, "one", "two")
	for _, flag := range []string{"-czf", "-cJf"} {
		before := runAppendCase(t, dir, flag, "-", "one")
		file := filepath.Join(dir, "archive")
		if err := os.WriteFile(file, []byte(before), 0644); err != nil {
			t.Fatal(err)
		}
		for _, mode := range []string{"-rf", strings.Replace(flag, "c", "r", 1)} {
			_, stderr, code := runTool(t, dir, nil, mode, "archive", "two")
			if code == 0 || !strings.Contains(stderr, "Cannot update compressed archives") || !strings.Contains(strings.ToLower(stderr), "decompress") {
				t.Errorf("%s %s: exit %d, %q", flag, mode, code, stderr)
			}
			if after, err := os.ReadFile(file); err != nil || string(after) != before {
				t.Fatalf("%s: compressed archive changed: %v", mode, err)
			}
		}
	}
}

func TestAppendHostTar(t *testing.T) {
	for _, name := range []string{"tar", "gtar", "bsdtar"} {
		t.Run(name, func(t *testing.T) {
			bin, err := exec.LookPath(name)
			if err != nil {
				t.Skip("not installed")
			}
			dir := t.TempDir()
			writeFiles(t, dir, "one", "two")
			host := func(args ...string) []byte {
				t.Helper()
				c := exec.Command(bin, args...)
				c.Dir = dir
				c.Env = append(os.Environ(), "COPYFILE_DISABLE=1", "TAR_OPTIONS=")
				out, err := c.CombinedOutput()
				if err != nil {
					t.Fatalf("%s %q: %v: %s", bin, args, err, out)
				}
				return out
			}
			t.Logf("%s", host("--version"))
			host("-cf", "host.tar", "one")
			runAppendCase(t, dir, "-rf", "host.tar", "two")
			if got := host("-tf", "host.tar"); !bytes.Equal(got, []byte("one\ntwo\n")) {
				t.Fatalf("host list: %q", got)
			}
			if got := host("-xOf", "host.tar"); string(got) != "onetwo" {
				t.Fatalf("host extract: %q", got)
			}
			if got := runAppendCase(t, dir, "-xOf", "host.tar"); got != "onetwo" {
				t.Fatalf("applet extract: %q", got)
			}
		})
	}
}
