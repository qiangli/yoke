package jqcmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/coreutils/tool"
)

func runTool(t *testing.T, dir, stdin string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	if dir == "" {
		dir = t.TempDir()
	}
	var out, errb bytes.Buffer
	rc := &tool.RunContext{
		Ctx:   context.Background(),
		Dir:   dir,
		Env:   []string{"USER=tester"},
		Stdio: tool.Stdio{In: strings.NewReader(stdin), Out: &out, Err: &errb},
	}
	code = cmd.Run(rc, args)
	return out.String(), errb.String(), code
}

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestJQFilterStdin(t *testing.T) {
	out, errb, code := runTool(t, "", `{"foo":128}`, ".foo")
	if code != 0 || out != "128\n" || errb != "" {
		t.Fatalf("jq .foo = (%q, %q, %d)", out, errb, code)
	}
}

func TestJQPrettyAndCompactOutput(t *testing.T) {
	out, _, code := runTool(t, "", `{"b":2,"a":1}`, ".")
	if code != 0 || out != "{\n  \"a\": 1,\n  \"b\": 2\n}\n" {
		t.Fatalf("pretty output = (%q, %d)", out, code)
	}

	out, _, code = runTool(t, "", `{"b":2,"a":1}`, "-c", ".")
	if code != 0 || out != "{\"a\":1,\"b\":2}\n" {
		t.Fatalf("compact output = (%q, %d)", out, code)
	}
}

func TestJQRawOutput(t *testing.T) {
	out, _, code := runTool(t, "", `{"name":"coreutils"}`, "-r", ".name")
	if code != 0 || out != "coreutils\n" {
		t.Fatalf("raw output = (%q, %d)", out, code)
	}
}

func TestJQMultipleInputsAndFiles(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "data.json", `{"id":1} {"id":2}`)

	out, _, code := runTool(t, dir, "", ".id", "data.json")
	if code != 0 || out != "1\n2\n" {
		t.Fatalf("file inputs = (%q, %d)", out, code)
	}
}

func TestJQNullInputAndEnv(t *testing.T) {
	out, _, code := runTool(t, "", "", "-n", "-r", `env.USER`)
	if code != 0 || out != "tester\n" {
		t.Fatalf("null input env = (%q, %d)", out, code)
	}
}

func TestJQExitStatus(t *testing.T) {
	_, _, code := runTool(t, "", `false`, "-e", ".")
	if code != 1 {
		t.Fatalf("false exit status = %d, want 1", code)
	}

	_, _, code = runTool(t, "", `true`, "-e", ".")
	if code != 0 {
		t.Fatalf("true exit status = %d, want 0", code)
	}
}

func TestJQErrors(t *testing.T) {
	_, errb, code := runTool(t, "", `{"x":1}`, ".foo & .bar")
	if code != 2 || !strings.Contains(errb, "invalid query") {
		t.Fatalf("query error = (%q, %d)", errb, code)
	}

	_, errb, code = runTool(t, "", `{x}`, ".")
	if code != 1 || !strings.Contains(errb, "invalid json") {
		t.Fatalf("json error = (%q, %d)", errb, code)
	}

	_, errb, code = runTool(t, "", "", "--not-a-jq-option")
	if code != 2 || !strings.Contains(errb, "pure-Go") {
		t.Fatalf("unsupported flag = (%q, %d)", errb, code)
	}
}

func TestJQInvocationFlags(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "values", "1\n{\"x\":2}\n")
	writeFile(t, dir, "raw", "hello\nworld\n")
	writeFile(t, dir, "empty", "")
	writeFile(t, dir, "partial", "prefix ")
	writeFile(t, dir, "partial.json", "[1,")
	writeFile(t, dir, "end.json", "2]")
	writeFile(t, dir, "filter.jq", "# a filter file\n.x + 1\n")
	writeFile(t, dir, "input.json", `{"x":4}`)
	writeFile(t, dir, "--null", `{"x":6}`)

	// Expected results follow https://jqlang.org/manual/v1.7/#invoking-jq.
	tests := []struct {
		name, stdin string
		args        []string
		want        string
	}{
		// The --arg and --argjson examples bind foo to "123" and 123, respectively.
		{"arg", "", []string{"-nc", "--arg", "foo", "123", "$foo"}, "\"123\"\n"},
		{"arg option-like value", "", []string{"-nc", "--arg", "foo", "--help", "$foo"}, "\"--help\"\n"},
		{"argjson and exit status", "", []string{"-ne", "--argjson", "foo", "123", "$foo == 123"}, "true\n"},
		{"args", "", []string{"-nc", "--arg", "foo", "bar", "--args", "$ARGS", "123", "--", "--null"},
			"{\"named\":{\"foo\":\"bar\"},\"positional\":[\"123\",\"--null\"]}\n"},
		{"jsonargs", "", []string{"-nc", "$ARGS", "--jsonargs", "-123", `{"a":true}`},
			"{\"named\":{},\"positional\":[-123,{\"a\":true}]}\n"},
		{"mixed positional modes", "", []string{"-nc", "--args", "$ARGS.positional", "123", "--jsonargs", "456"},
			"[\"123\",456]\n"},
		{"first binding wins", "", []string{"-nc", "--arg", "foo", "first", "--arg", "foo", "second", "$ARGS.named.foo"},
			"\"first\"\n"},
		// The file argument examples bind the file's JSON values or contents to $foo.
		{"slurpfile", "", []string{"-nc", "--slurpfile", "foo", "values", "$foo"}, "[1,{\"x\":2}]\n"},
		{"slurpfile empty", "", []string{"-nc", "--slurpfile", "foo", "empty", "$foo"}, "[]\n"},
		{"rawfile", "", []string{"-nr", "--rawfile", "foo", "raw", "$foo"}, "hello\nworld\n\n"},
		{"slurp", "1 null\n2", []string{"-sc", "."}, "[1,null,2]\n"},
		{"slurp empty", "", []string{"-c", "--slurp", "."}, "[]\n"},
		{"raw input", "hi\r\n\nthere", []string{"-Rc", "."}, "\"hi\\r\"\n\"\"\n\"there\"\n"},
		{"raw slurp", "hi\n\nthere", []string{"-c", "-s", "--raw-input", "."}, "\"hi\\n\\nthere\"\n"},
		{"raw slurp files", "", []string{"-Rsc", ".", "raw", "input.json"}, "\"hello\\nworld\\n{\\\"x\\\":4}\"\n"},
		{"raw line spans files", "", []string{"-Rc", ".", "partial", "raw"}, "\"prefix hello\"\n\"world\"\n"},
		{"slurped JSON spans files", "", []string{"-sc", ".", "partial.json", "end.json"}, "[[1,2]]\n"},
		{"raw slurp empty", "", []string{"-Rsc", "."}, "\"\"\n"},
		// The manual's inputs example runs jq -n 'reduce inputs as $i (0; . + $i)' on 1 2 3.
		{"inputs manual example", "1 2 3", []string{"-n", "reduce inputs as $i (0; . + $i)"}, "6\n"},
		{"null input with inputs", "1 2 3", []string{"-nc", "[inputs]"}, "[1,2,3]\n"},
		{"raw null input with inputs", "hi\nthere\n", []string{"-nRc", "[inputs]"}, "[\"hi\",\"there\"]\n"},
		// The manual's input example runs jq '[., input]' on 1 2 3 4.
		{"input shares the stream", "1 2 3 4", []string{"-c", "[., input]"}, "[1,2]\n[3,4]\n"},
		{"null input ignores unused stdin", "invalid JSON", []string{"-n", "."}, "null\n"},
		{"join output alias", "", []string{"-ncj", `"a", 2, {b:3}`}, "a2{\"b\":3}"},
		{"join output long", "", []string{"-n", "--join-output", `"a","b"`}, "ab"},
		{"combined raw compact", "", []string{"-nrc", `"hi", {x:1}`}, "hi\n{\"x\":1}\n"},
		{"sort keys nested", `{"z":[{"y":0,"x":1}],"a":{"d":2,"c":3}}`, []string{"-Sc", "."},
			"{\"a\":{\"c\":3,\"d\":2},\"z\":[{\"x\":1,\"y\":0}]}\n"},
		{"sort keys long", `{"z":0,"a":1}`, []string{"--sort-keys", "-c", "."}, "{\"a\":1,\"z\":0}\n"},
		{"filter file", "", []string{"-f", "filter.jq", "input.json"}, "5\n"},
		{"filter file with terminator", "", []string{"--from-file", "filter.jq", "--", "--null"}, "7\n"},
		{"indent zero", "", []string{"-n", "--indent", "0", "{a:[1]}"}, "{\"a\":[1]}\n"},
		{"indent seven", "", []string{"-n", "--indent", "7", "{a:1}"}, "{\n       \"a\": 1\n}\n"},
		{"tab", "", []string{"-nc", "--tab", "{a:[1]}"}, "{\n\t\"a\": [\n\t\t1\n\t]\n}\n"},
		{"indent overrides tab", "", []string{"-n", "--tab", "--indent", "3", "{a:1}"}, "{\n   \"a\": 1\n}\n"},
		// The --ascii-output discussion uses a Greek mu. Supplementary Unicode
		// code points use a surrogate pair in JSON.
		{"ascii output alias", "", []string{"-na", `"µ😀"`}, "\"\\u00b5\\ud83d\\ude00\"\n"},
		{"ascii output long", "", []string{"-nc", "--ascii-output", `{"μ":"µ"}`}, "{\"\\u03bc\":\"\\u00b5\"}\n"},
		{"ascii output quotes raw strings", "", []string{"-nar", `"µ"`}, "\"\\u00b5\"\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, stderr, code := runTool(t, dir, tt.stdin, tt.args...)
			if code != 0 || stderr != "" || out != tt.want {
				t.Fatalf("jq %v = (%q, %q, %d), want (%q, empty stderr, 0)", tt.args, out, stderr, code, tt.want)
			}
		})
	}
}

func TestJQInvocationErrors(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"unsupported seq", []string{"--seq"}, "--seq is not supported by bashy jq. Use bashy jq -c"},
		{"unsupported short in a group", []string{"-nC"}, "-C is not supported by bashy jq"},
		{"missing named value", []string{"--arg", "foo"}, "--arg requires two arguments"},
		{"invalid named JSON", []string{"--argjson", "foo", "1 2"}, "--argjson foo: expected exactly one JSON value"},
		{"invalid positional JSON", []string{"-n", "$ARGS", "--jsonargs", "not-json"}, "--jsonargs: invalid JSON argument"},
		{"indent too large", []string{"--indent", "8"}, "--indent requires an integer from 0 through 7"},
		{"negative indent", []string{"--indent", "-1"}, "--indent requires an integer from 0 through 7"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, stderr, code := runTool(t, "", "", tt.args...)
			if code != 2 || out != "" || !strings.Contains(stderr, tt.want) {
				t.Fatalf("jq %v = (%q, %q, %d), want empty stdout and exit 2 with %q", tt.args, out, stderr, code, tt.want)
			}
		})
	}
}

func TestJQCommonOptions(t *testing.T) {
	out, stderr, code := runTool(t, "", "1", "--no-input", ".")
	if code != 0 || out != "1\n" || stderr != "" {
		t.Fatalf("--no-input = (%q, %q, %d)", out, stderr, code)
	}
	out, stderr, code = runTool(t, "", "", "--explain", "--arg", "foo", "bar", "-f", "absent.jq")
	if code != 0 || !strings.Contains(out, "explain: jq\n") || stderr != "" {
		t.Fatalf("--explain = (%q, %q, %d)", out, stderr, code)
	}
	for _, args := range [][]string{{"--null"}, {"--json"}, {"--fields", "x"}} {
		_, stderr, code := runTool(t, "", "", args...)
		if code != 2 || !strings.Contains(stderr, args[0]) {
			t.Errorf("%s = (%q, %d)", args[0], stderr, code)
		}
	}
}

func TestJQInvocationHelp(t *testing.T) {
	out, stderr, code := runTool(t, "", "", "-h")
	if code != 0 || stderr != "" {
		t.Fatalf("jq -h = (%q, %q, %d)", out, stderr, code)
	}
	for _, option := range []string{"--arg", "--argjson", "--args", "--jsonargs", "--slurpfile", "--rawfile",
		"--slurp", "--raw-input", "--join-output", "--sort-keys", "--from-file", "--tab", "--indent", "--ascii-output"} {
		if !strings.Contains(out, option) {
			t.Errorf("help missing %s", option)
		}
	}
}
