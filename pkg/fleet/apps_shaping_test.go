package fleet

import (
	ygit "github.com/qiangli/yoke/git"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestAppShapingTrustedSchema(t *testing.T) {
	app := App{Name: "hello", Type: AppTypeShaped, Source: t.TempDir(), Shaping: &AppShaping{Kind: "cli", Build: []string{"go", "build", "-o", "{output}", "."}, Test: []string{"{artifact}", "--help"}}}
	if err := app.Validate(); err != nil {
		t.Fatal(err)
	}
	app.Shaping.Kind = "service"
	app.Shaping.Service = "hello-unit"
	if err := app.Validate(); err != nil {
		t.Fatal(err)
	}
	app.Shaping.Service = ""
	if err := app.Validate(); err == nil {
		t.Fatal("missing service accepted")
	}
	app.Shaping.Kind = "cli"
	app.Shaping.Build = []string{"go", "build", "."}
	if err := app.Validate(); err == nil {
		t.Fatal("missing output accepted")
	}
}
func TestAppShapingSetUsesExistingSchema(t *testing.T) {
	// Nested shaping fields remain data on the app record and round-trip strictly.
	body := `name: hello
kind: app
type: shaped
source: SOURCE
shaping:
  kind: cli
  build: [go, build, -o, "{output}", .]
  test: ["{artifact}", --help]
`
	body = strings.Replace(body, "SOURCE", strconv.Quote(t.TempDir()), 1)
	a, err := ParseApp("hello", []byte(body), nil)
	if err != nil {
		t.Fatal(err)
	}
	if a.ShapingKind() != "cli" || a.Shaping.Build[3] != "{output}" {
		t.Fatal(a)
	}
	if _, err = ParseApp("hello", []byte(strings.Replace(body, "  kind: cli", "  unknown: cli", 1)), nil); err == nil {
		t.Fatal("unknown shaping policy accepted")
	}
}

func TestCLISourceRegistrationRecordsRelease(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	catalog := New(WithRoot(t.TempDir()), WithoutCloudOverlay())
	source := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "main.go"), []byte("package main\nfunc main() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	app := App{Name: "hello", Type: AppTypeShaped, Source: source, Shaping: &AppShaping{Kind: "cli", Build: []string{"builder", "{output}"}, Test: []string{"checker"}}}
	if err := catalog.SaveApp(app); err != nil {
		t.Fatal(err)
	}
	saved, ok := catalog.App(app.Name)
	revision, err := ygit.ResolveCommit(saved.Source, "HEAD")
	if err != nil || !ok || saved.ReleaseRevision != revision {
		t.Fatalf("registered identity: %+v %v", saved, err)
	}
	// Re-registration preserves the original identity, even with no field in
	// the supplied record, rather than certifying the current checkout again.
	if err := catalog.SaveApp(app); err != nil {
		t.Fatal(err)
	}
	again, _ := catalog.App(app.Name)
	if again.ReleaseRevision != revision {
		t.Fatal(again)
	}
}
