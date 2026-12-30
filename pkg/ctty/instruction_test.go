package ctty

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestFinishAnswer(t *testing.T) {
	for _, tc := range []struct {
		value, instruction string
		offered            bool
		wantErr            error
		wantText           string
	}{
		{"v", "", true, nil, ""},
		{"v", " note ", true, nil, "note"},
		{"", "do it", true, ErrInstructed, "do it"},
		{"", "  ", true, ErrDeclined, ""},
		{"", "do it", false, ErrDeclined, ""},
	} {
		var got string
		req := Request{}
		if tc.offered {
			req.OnInstruction = func(s string) { got = s }
		}
		v, err := req.finish([]byte(tc.value), tc.instruction)
		if !errors.Is(err, tc.wantErr) || got != tc.wantText || (err == nil && string(v) != tc.value) {
			t.Errorf("%+v: value %q, text %q, err %v", tc, v, got, err)
		}
	}
}

func TestTerminalOffersInstructionOnlyAfterAnEmptyValue(t *testing.T) {
	var got string
	lines := 0
	line := func(string) ([]byte, error) { lines++; return []byte("do it"), nil }
	req := Request{Hidden: true, OnInstruction: func(s string) { got = s }}

	v, err := readAnswer(req, func(string) ([]byte, error) { return []byte("v"), nil }, line)
	if err != nil || string(v) != "v" || lines != 0 {
		t.Fatalf("value %q, err %v, extra prompts %d", v, err, lines)
	}
	empty := func(string) ([]byte, error) { return nil, nil }
	if _, err = readAnswer(req, empty, line); !errors.Is(err, ErrInstructed) || got != "do it" {
		t.Fatalf("text %q, err %v", got, err)
	}
	if _, err = readAnswer(req, empty, empty); !errors.Is(err, ErrDeclined) {
		t.Fatalf("both empty: %v", err)
	}
}

func TestZenityTwoFields(t *testing.T) {
	req := Request{Prompt: " KEY: ", Hidden: true, OnInstruction: func(string) {}}
	args := zenityArgs(req)
	for _, want := range []string{"--forms", "--separator=\n", "--add-password=KEY:", "--add-entry=" + instructionLabel} {
		if !slices.Contains(args, want) {
			t.Errorf("missing %q in %q", want, args)
		}
	}
	req.OnInstruction = nil
	if args = zenityArgs(req); args[0] != "--entry" || !slices.Contains(args, "--hide-text") {
		t.Errorf("value-only dialog changed: %q", args)
	}
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell script")
	}
	for out, want := range map[string]struct {
		value, text string
		err         error
	}{
		`a|b\n\n`:   {"a|b", "", nil},
		`\ndo it\n`: {"", "do it", ErrInstructed},
		`\n\n`:      {"", "", ErrDeclined},
	} {
		fake := filepath.Join(t.TempDir(), "zenity")
		if err := os.WriteFile(fake, []byte("#!/bin/sh\nprintf '"+out+"'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		var text string
		v, err := runZenity(context.Background(), fake, Request{Hidden: true, OnInstruction: func(s string) { text = s }})
		if string(v) != want.value || text != want.text || !errors.Is(err, want.err) {
			t.Errorf("%q: value %q, text %q, err %v", out, v, text, err)
		}
	}
}

func TestNativeFormsReturnTheInstruction(t *testing.T) {
	for _, want := range []string{"argv[8]", "result.instruction="} {
		if !strings.Contains(macFormSrc, want) {
			t.Errorf("mac form missing %s", want)
		}
	}
	for _, want := range []string{"[string]$Instruction", "instruction=$said", `'[^\x00-\x7F]'`, `'\u{0:x4}'`} {
		if !strings.Contains(windowsFormSrc, want) {
			t.Errorf("Windows form missing %s", want)
		}
	}
	a, err := parseFormAnswer([]byte(`{"choice":"OK","value":"","instruction":"do it"}`), []string{"OK", "Cancel"})
	if err != nil || a.Instruction != "do it" {
		t.Fatalf("%+v %v", a, err)
	}
	// What the Windows form writes for accents, Chinese and an emoji.
	a, err = parseFormAnswer([]byte(`{"choice":"OK","value":"p\u00e4ss","instruction":"\u5bc6\u94a5 \ud83d\udd11"}`), []string{"OK", "Cancel"})
	if err != nil || a.Value != "päss" || a.Instruction != "密钥 🔑" {
		t.Fatalf("%+v %v", a, err)
	}
}
