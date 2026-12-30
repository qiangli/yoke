package cligw

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/toolcmd"
)

func TestNamesHostPath(t *testing.T) {
	for _, c := range []struct {
		windowsOnly bool
		words       []string
	}{
		{false, []string{
			"/", "/etc/x", "//etc/x", "--file=/etc/x", "-f/etc/x", "-rf/etc/x", "+f/etc/x", "-/etc/x", "@/etc/x", "--a=b=/etc/x", "x:/etc/x", "x://etc/x",
			"data=@/etc/x", "x=</etc/x", "a,/etc/x", "a;/etc/x", "[/etc/x]", "{/etc/x,b}", `"/etc/x"`, `{"file":"/etc/x"}`, "read /etc/x now", "--dir=/", "tar -C /",
			"..", "../x", "a/../x", "a/..", "-f../x", "--file=../x", "x:../y", "@../x", "see ../x",
			"~", "~/x", "~root/x", "--file=~/x", "-f~/x", "@~/x", "x:~/y",
			"file:///etc/x", "file:/etc/x", "FILE:///etc/x", "-ofile:///etc/x", "readfile:///etc/x",
			"$HOME/x", "${HOME}/x", "--file=$HOME/x", "a$HOME/x",
			"https:///etc/x", "https://a.example,/etc/x", "https://a.example /etc/x", "bashy:///etc/x",
		}},
		{true, []string{
			`C:\x`, `C:/x`, `--file=C:\x`, `-fC:\x`, `@C:\x`, `--a=b=C:\x`, `x:C:\y`, `"C:\x"`, `{"file":"C:\\x"}`, `read C:\x`,
			`\\server\share`, `--file=\\server\share`, `-f\\server\share`, `\Users\x`, `\\?\C:\x`, `..\x`, `a\..\x`, `-f..\x`, `%USERPROFILE%\x`, `--file=%TEMP%\x`,
		}},
	} {
		for _, w := range c.words {
			if namesHostPath(w, true) == "" {
				t.Errorf("%s: allowed on Windows", w)
			}
			if !c.windowsOnly && namesHostPath(w, false) == "" {
				t.Errorf("%s: allowed", w)
			}
		}
	}
	for _, w := range []string{
		"", "hello", "https://a.example/x/../y?next=/team/&t=16:9#top", "see https://a.example/x.", "-uhttps://a.example/x", "--url=http://a.example:80/x", "wss://a.example/x",
		"16:9", "12/25/2026", "2026-12-29T19:10:42", "and/or", "this / that", "application/json", "text/*", "C++/Rust", "C#/Java", "<b>bold</b>", "s/a/b/", "1..10", "wait...", "wait..", "main..topic",
		"sub/file.txt", "./file.txt", "--out=sub/file.txt", "about ~5 minutes", "$5/month", "50%/50%", "100% sure", "a=b", "key: value", "who@a.example", "10:30", "note: yes", "**/*.go",
	} {
		for _, windows := range []bool{false, true} {
			if part := namesHostPath(w, windows); part != "" {
				t.Errorf("%q (windows=%v): refused for %q", w, windows, part)
			}
		}
	}
	for _, w := range []string{`\d+\s\w`, `a\.b`, `^foo\b$`, `time:\d+`} { // regular expressions
		if part := namesHostPath(w, false); part != "" {
			t.Errorf("%q: refused for %q", w, part)
		}
	}
	for _, w := range []string{`a\.b`, `^foo\b$`, `time:x`} {
		if part := namesHostPath(w, true); part != "" {
			t.Errorf("%q on Windows: refused for %q", w, part)
		}
	}
}

// Both ways into a tool use the same check, for a file that exists.
func TestPeerWordsRefusedBothWays(t *testing.T) {
	file := filepath.Join(t.TempDir(), "private.json")
	if err := os.WriteFile(file, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, lead := range []string{"", "--file=", "-f", "@", "--a=b=", "x:"} {
		word := lead + file
		if _, _, release, err := preparePeerFiles(t.Context(), word, toolcmd.Options{Argv: []string{word}}); err == nil || release != nil || !strings.Contains(err.Error(), "bashy://") {
			t.Errorf("text %sFILE: %v", lead, err)
		}
		if _, release, err := preparePeerArgv(t.Context(), toolcmd.Options{Argv: []string{word}}); err == nil || release != nil || !strings.Contains(err.Error(), "bashy://") {
			t.Errorf("operand %sFILE: %v", lead, err)
		}
	}
	text := `compare 16:9 and/or 4:3, see https://a.example/x`
	_, opts, release, err := preparePeerFiles(context.Background(), text, toolcmd.Options{Argv: []string{text}})
	if err != nil {
		t.Fatal(err)
	}
	release()
	if len(opts.Argv) != 1 || opts.Argv[0] != text {
		t.Fatalf("text changed: %q", opts.Argv)
	}
}
