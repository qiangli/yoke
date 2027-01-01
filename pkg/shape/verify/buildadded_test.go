package verify

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// The record of an app that gains its first build script names the exact
// command, also where the build is refused; any other change records none.
func TestVerifyRecordsAddedBuild(t *testing.T) {
	useNPM(t, true)
	none := map[string]string{"package.json": withoutBuild, "src/app.tsx": "ok\n"}
	for name, c := range map[string]struct {
		base, cand map[string]string
		want       string
	}{
		"first build":     {none, map[string]string{"package.json": withBuild}, "vite build"},
		"no package.json": {map[string]string{"src/app.tsx": "ok\n"}, map[string]string{"package.json": withBuild}, "vite build"},
		"with hooks": {none, map[string]string{"package.json": `{"scripts":{"postbuild":"pack","build":"vite build","prebuild":"gen"}}`},
			"prebuild: gen; build: vite build; postbuild: pack"},
		"with npmrc":      {none, map[string]string{"package.json": withBuild, ".npmrc": "script-shell=/usr/bin/true\n"}, "(.npmrc changes too) vite build"},
		"had one already": {map[string]string{"package.json": withBuild, "src/app.tsx": "ok\n"}, map[string]string{"src/app.tsx": "new\n"}, ""},
		"adds none":       {none, map[string]string{"src/app.tsx": "new\n"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := verifyApp(t, appCase{base: c.base, cand: c.cand})
			if r.Record.BuildAdded != c.want {
				t.Fatalf("record says %q, want %q: %+v", r.Record.BuildAdded, c.want, r.Record)
			}
		})
	}
}

func TestBuildLineIsEscapedAndCut(t *testing.T) {
	const prefix = "This change adds a build command: "
	if got := BuildLine(""); got != "" {
		t.Fatalf("no command: %q", got)
	}
	// Markup stays as written (a page sets the line as text); what could
	// hide or reorder the line is escaped.
	got := BuildLine("a <b>\n\x1b[2K\u202e c\\n é")
	if want := prefix + `a <b>\n\x1b[2K\u202e c\\n é`; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	exact := strings.Repeat("é", 200-len(prefix))
	if got := BuildLine(exact); got != prefix+exact {
		t.Fatalf("200 characters are not cut: %q", got)
	}
	for _, command := range []string{exact + "x", strings.Repeat("\x1b", 500), strings.Repeat("x", 500)} {
		got := BuildLine(command)
		if n := utf8.RuneCountInString(got); n > 200 || !strings.HasSuffix(got, " … (cut)") {
			t.Fatalf("%d characters: %q", n, got)
		}
		// No escape is cut in half.
		if body := strings.TrimSuffix(got[len(prefix):], " … (cut)"); strings.HasPrefix(command, "\x1b") &&
			body != strings.Repeat(`\x1b`, len(body)/4) {
			t.Fatalf("split escape: %q", got)
		}
	}
}
