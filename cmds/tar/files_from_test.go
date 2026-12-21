package tarcmd

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// -T FILE / --files-from=FILE: names to archive (or to list and extract),
// one per line, as GNU tar and bsdtar document. Todo 06f6232f: `tar -czf
// OUT -T list.txt` was refused as a missing flag and wrote nothing.
func TestFilesFromCreateListExtract(t *testing.T) {
	dir := t.TempDir()
	makeTree(t, dir)
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("list.txt", "src/a.txt\n\nsrc/sub/b.txt\n")

	// The todo's exact form: gzip, archive to a file, names from a list.
	if _, errb, code := runTool(t, dir, nil, "-czf", "out.tgz", "-T", "list.txt"); code != 0 {
		t.Fatalf("-czf out.tgz -T list.txt: code=%d err=%q", code, errb)
	}
	lst, _, code := runTool(t, dir, nil, "-tzf", "out.tgz")
	if code != 0 || lst != "src/a.txt\nsrc/sub/b.txt\n" {
		t.Fatalf("archived %q (code %d), want exactly the two listed files in order", lst, code)
	}

	// Long form with '=', old-style bundle, and stdin as the list.
	for _, args := range [][]string{
		{"-cf", "-", "--files-from=list.txt"},
		{"cTf", "list.txt", "-"},
		{"-cf", "-", "-T", "-"},
	} {
		out, errb, code := runTool(t, dir, strings.NewReader("src/a.txt\nsrc/sub/b.txt\n"), args...)
		if code != 0 {
			t.Fatalf("%q: code=%d err=%q", args, code, errb)
		}
		if got := archiveNames(t, []byte(out)); !reflect.DeepEqual(got, []string{"src/a.txt", "src/sub/b.txt"}) {
			t.Fatalf("%q archived %q", args, got)
		}
	}

	// Names from a list sit where -T sits: an --exclude before it applies.
	out, _, code := runTool(t, dir, nil, "-cf", "-", "--exclude=b.txt", "-T", "list.txt")
	if code != 0 {
		t.Fatalf("exclude before -T: code=%d", code)
	}
	if got := archiveNames(t, []byte(out)); !reflect.DeepEqual(got, []string{"src/a.txt"}) {
		t.Fatalf("exclude before -T archived %q", got)
	}

	// -t and -x take the list as member names.
	write("members.txt", "src/sub/b.txt\n")
	if lst, _, code := runTool(t, dir, nil, "-tzf", "out.tgz", "-T", "members.txt"); code != 0 || lst != "src/sub/b.txt\n" {
		t.Fatalf("-t -T: %q code=%d", lst, code)
	}
	dest := filepath.Join(dir, "dest")
	if err := os.Mkdir(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, errb, code := runTool(t, dir, nil, "-xzf", "out.tgz", "-C", "dest", "-T", "members.txt"); code != 0 {
		t.Fatalf("-x -T: code=%d err=%q", code, errb)
	}
	if _, err := os.Stat(filepath.Join(dest, "src", "sub", "b.txt")); err != nil {
		t.Fatalf("listed member not extracted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "src", "a.txt")); err == nil {
		t.Fatal("unlisted member extracted")
	}
}

// What is not supported fails loudly and writes nothing: GNU's option lines
// inside a -T file, a missing list, and a list that names nothing.
func TestFilesFromRefusals(t *testing.T) {
	dir := t.TempDir()
	makeTree(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "opts.txt"), []byte("src/a.txt\n-C src\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "empty.txt"), []byte("\n\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		list, want string
	}{
		{"opts.txt", `option line "-C src"`},
		{"missing.txt", "missing.txt: Cannot open"},
		{"empty.txt", "Cowardly refusing to create an empty archive"},
	} {
		_, errb, code := runTool(t, dir, nil, "-cf", "out.tar", "-T", c.list)
		if code == 0 || !strings.Contains(errb, c.want) {
			t.Errorf("-T %s: code=%d err=%q, want %q", c.list, code, errb, c.want)
		}
		if _, err := os.Stat(filepath.Join(dir, "out.tar")); err == nil {
			t.Errorf("-T %s: an archive was written", c.list)
			os.Remove(filepath.Join(dir, "out.tar"))
		}
	}
}
