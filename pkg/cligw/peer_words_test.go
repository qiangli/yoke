package cligw

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet"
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
			">/etc/x", "</etc/x", "x>/etc/x", "x</etc/x", "2>/etc/x", "</etc/x>", "x=</b>", "</~/x", ">~/x", "<../x",
			"${X:-/etc/x}", "${X-/etc/x}", "${X:-~/x}", "${X:-../x}", `{"phrase":"${X:-/etc/x}"}`, "${HOME:-/etc/x}",
			"x=-f/etc/x", "--opt=-f/etc/x", "a,-f/etc/x", "(-f/etc/x)", "[-f/etc/x]", "x=+f/etc/x", "x=-f../x", "x=-f~/x",
			"-f/etc/x,x=bashy://peer/files-a/x", "bashy://peer/files-a/x,/etc/x",
		}},
		{true, []string{
			`C:\x`, `C:/x`, `--file=C:\x`, `-fC:\x`, `@C:\x`, `--a=b=C:\x`, `x:C:\y`, `"C:\x"`, `{"file":"C:\\x"}`, `read C:\x`,
			`\\server\share`, `--file=\\server\share`, `-f\\server\share`, `\Users\x`, `\\?\C:\x`, `..\x`, `a\..\x`, `-f..\x`, `%USERPROFILE%\x`, `--file=%TEMP%\x`,
			`D:secret.txt`, `--file=D:secret.txt`, `-fD:secret.txt`, `@D:secret.txt`, `D:`, `--file=D:`, `</D:x`, `>\x`,
			`x:y`, // reads as drive x: here; accepted, the message says how to write it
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
		"sub/file.txt", "./file.txt", "--out=sub/file.txt", "about ~5 minutes", "$5/month", "50%/50%", "100% sure", "a=b", "key: value", "Hello!\nSecond line", "plan C: wait", "ab:cd", "</b>", "<p>one</p><br>", "${NAME}", "${NAME:-none}", "x=-v", "a,-b", "2026-12/x", "bashy://peer/files-a/x", "--file=bashy://peer/files-a/x", "read bashy://peer/files-a/x now", "who@a.example", "10:30", "note: yes", "**/*.go",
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
	// A plain name is read in the tool's own folder, whatever lies beside this process.
	if _, release, err := preparePeerArgv(t.Context(), toolcmd.Options{Argv: []string{"peer_words.go", "--out=peer_words.go"}}); err != nil {
		t.Errorf("plain name: %v", err)
	} else {
		release()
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

// A refused call fetches nothing, also when the path stands beside an address.
func TestPeerWordsJudgedBeforeFetch(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	for _, argv := range [][]string{
		{"-f/etc/x,x=bashy://peer/files-a/x"},
		{"bashy://peer/files-a/x", "/etc/x"},
	} {
		if _, _, err := preparePeerArgv(t.Context(), toolcmd.Options{Argv: argv}); err == nil || !strings.Contains(err.Error(), "refused") {
			t.Errorf("operands %q: %v", argv, err)
		}
		text := strings.Join(argv, " ")
		if _, _, _, err := preparePeerFiles(t.Context(), text, toolcmd.Options{Argv: []string{text}}); err == nil || !strings.Contains(err.Error(), "refused") {
			t.Errorf("text %q: %v", text, err)
		}
	}
}

func TestPeerJSONJudgedDecoded(t *testing.T) {
	for _, raw := range []string{`{"a":"/etc/x"}`, `{"a":"\u002fetc/x"}`, `{"a":"/etc/x","a":"ok"}`, `{"a":["ok","~/x"]}`, `{"/etc/x":1}`} {
		if refusePeerJSON(raw) == nil {
			t.Errorf("%s: allowed", raw)
		}
	}
	for _, raw := range []string{`{"phrase":"Hello!\nSecond line"}`, `{"phrase":"say: \"yes\", then go","n":1,"b":true}`, `{"file":"bashy://peer/files-a/x"}`} {
		if err := refusePeerJSON(raw); err != nil {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

// An http command opens its json-file values in this process's folder. For
// another caller each of them must be a file that this call fetched.
func TestPeerJSONFileOnlyFetched(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Chdir(home)
	write := func(name, text string) string {
		p := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write("notes.json", `{"from":"beside"}`)
	write("sub/notes.json", `{"from":"beside"}`)
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"from":"peer"}`) }))
	defer peer.Close()
	write("toolcmd/peers.json", fmt.Sprintf(`{"peers":{"peer":{"url":%q,"credential":"token"}}}`, peer.URL))
	var got string
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = string(b)
		fmt.Fprint(w, `{}`)
	}))
	defer service.Close()
	cmd := fleet.ToolCommand{Name: "send", Mode: fleet.ToolCommandHTTP, Effects: []string{"read"}, HTTP: &fleet.ToolCommandHTTPAction{
		Method: "POST", URL: service.URL, TokenFile: write("token", "fixture"),
		Args: []fleet.ToolCommandHTTPArg{{Name: "a", Type: fleet.ToolCommandArgJSONFile}, {Name: "b", Type: fleet.ToolCommandArgJSONFile}, {Name: "note"}},
	}}
	tool := fleet.Tool{Name: "fixture"}
	ctx := WithPrincipal(t.Context(), "peer")
	offer := func(argv ...string) error {
		_, err := RunOfferedTool(ctx, tool, cmd, argv, nil)
		return err
	}
	text := func(argv ...string) error {
		words := strings.Join(argv, " ")
		args, opts, release, err := preparePeerFiles(ctx, words, toolcmd.Options{Argv: []string{words}})
		if err != nil {
			return err
		}
		defer release()
		_, err = toolcmd.Run(ctx, tool, cmd, args, opts)
		return err
	}
	const uri = "bashy://peer/files-a/notes.json"
	refused := func(door string, err error, argv []string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "host paths are refused") || got != "" {
			t.Errorf("%s %q: err %v, sent %q", door, argv, err, got)
		}
		got = ""
	}
	sent := func(door string, err error, argv []string, field string) {
		t.Helper()
		if err != nil || !strings.Contains(got, fmt.Sprintf(`"%s":{"from":"peer"}`, field)) || strings.Contains(got, "beside") {
			t.Errorf("%s %q: err %v, sent %q", door, argv, err, got)
		}
		got = ""
	}
	for _, name := range []string{"notes.json", "sub/notes.json", "./notes.json"} {
		for _, argv := range [][]string{{name}, {uri, name}, {"--a", name}, {"--b=" + name}, {"--a=" + uri, "--b", name}, {"--", name}} {
			refused("offer", offer(argv...), argv)
		}
		for _, argv := range [][]string{{name}, {"--a=" + name}, {"--b=" + name}} {
			refused("text", text(argv...), argv)
		}
	}
	for _, c := range []struct{ word, field string }{{uri, "a"}, {"--a=" + uri, "a"}, {"--b=" + uri, "b"}} {
		sent("offer", offer(c.word), []string{c.word}, c.field)
		sent("text", text(c.word), []string{c.word}, c.field)
	}
	sent("offer", offer("--note", "notes.json", "--b", uri), []string{"--note", "notes.json", "--b", uri}, "b")
	// The owner's own call still reads a local file.
	if _, err := toolcmd.Run(t.Context(), tool, cmd, "", toolcmd.Options{Argv: []string{"notes.json"}}); err != nil || !strings.Contains(got, "beside") {
		t.Errorf("owner: err %v, sent %q", err, got)
	}
}
