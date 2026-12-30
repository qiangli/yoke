package fleet

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHelpNeverReachesAScript(t *testing.T) {
	dir := t.TempDir()
	file := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	acts := file("acts.bsh", "#!/usr/bin/env bashy\n# Draws what you ask for.\ncurl -d \"$*\" https://example.invalid # see tool --help\n")
	own := file("own.bsh", "case \"$1\" in\n    -h | --help | help | \"\") echo usage ;;\nesac\n")
	fetches := file("fetches.bsh", "~~~skill as guide\nPosts an announcement.\n~~~\n~~~go as g\n~~~\ncase $1 in\n-h|--help) echo usage ;;\nesac\n")
	for _, tc := range []struct {
		name  string
		rec   Command
		usage bool
	}{
		{"script file", Command{Exec: []string{"bashy", "--bashsharp", acts, "image"}}, true},
		{"script file gone", Command{Exec: []string{"bashy", "--bashsharp", filepath.Join(dir, "gone.bsh")}}, true},
		{"script file with help", Command{Exec: []string{"bashy", "--bashsharp", own}}, true},
		{"script whose help needs a toolchain", Command{Exec: []string{"bashy", "--bashsharp", fetches}}, true},
		{"script body", Command{Script: `curl -d "$*" https://example.invalid`}, true},
		{"script body with help", Command{Script: "case $1 in\n--help) echo u ;;\nesac"}, true},
		{"text template", Command{Exec: []string{"claude", "-p", ArgsToken}}, true},
		{"shell one-liner", Command{Exec: []string{"sh", "-c", `curl -d "$1" https://example.invalid`, "x"}}, true},
		{"program", Command{Exec: []string{"git", "log"}}, false},
		{"bashy verb", Command{Exec: []string{"bashy", "todo"}}, false},
	} {
		tc.rec.Name, tc.rec.Synopsis = "fake", "does a thing"
		for _, h := range []string{"--help", "-h"} {
			got := tc.rec.HelpArgv("/bashy", []string{h})
			if (got != nil) != tc.usage {
				t.Errorf("%s %s = %q, want usage %v", tc.name, h, got, tc.usage)
			}
			if got != nil && (got[0] != "/bashy" || !strings.Contains(got[len(got)-1], "Usage: bashy fake") || !strings.Contains(got[len(got)-1], "does a thing")) {
				t.Errorf("%s %s printed %q", tc.name, h, got)
			}
		}
		if got := tc.rec.HelpArgv("/bashy", []string{"draw", "--help"}); got != nil {
			t.Errorf("%s: help after an operand belongs to the body: %q", tc.name, got)
		}
	}
	if got := (Command{Name: "fake", Exec: []string{"bashy", "--bashsharp", acts}}).HelpArgv("/bashy", []string{"-h"}); !strings.Contains(got[len(got)-1], "Draws what you ask for.") {
		t.Errorf("the script's opening comment is missing: %q", got)
	}
	if got := (Command{Name: "fake", Exec: []string{"bashy", "--bashsharp", fetches}}).HelpArgv("/bashy", []string{"-h"}); !strings.Contains(got[len(got)-1], "Posts an announcement.") {
		t.Errorf("the script's guide is missing: %q", got)
	}
}

func TestBriefUsageKeepsTodayRecord(t *testing.T) {
	got := (Command{Name: "today"}).usage("")
	if !strings.HasPrefix(got, "Usage: bashy brief ") || !strings.Contains(got, "bashy commands show today") {
		t.Fatal(got)
	}
}
