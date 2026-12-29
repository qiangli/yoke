package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	fleetdata "github.com/dhnt/fleet"

	"github.com/qiangli/yoke/pkg/gomod"
)

const (
	testBuiltin = "v0.0.0-20261201000000-aaaaaaaaaaaa"
	commitOld   = "0123456789ab0123456789ab0123456789ab0123"
	commitOne   = "1111111111111111111111111111111111111111"
	commitTwo   = "2222222222222222222222222222222222222222"
	versionOld  = "v0.0.0-20261101000000-0123456789ab"
	versionOne  = "v0.0.0-20261210000000-111111111111"
	versionTwo  = "v0.0.0-20261220000000-222222222222"
)

// catalogHome gives the test its own empty home and a known built-in version.
func catalogHome(t *testing.T) {
	t.Helper()
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_FLEET_DIR", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	old := builtinCatalogVersion
	builtinCatalogVersion = func() string { return testBuiltin }
	t.Cleanup(func() { builtinCatalogVersion = old })
}

// published is a copy of the shipped catalog that adds one model and one agent.
func published(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, fleetdata.FS); err != nil {
		t.Fatal(err)
	}
	put(t, dir, "models/"+name+".yaml", "name: "+name+"\nprovider: test\nkind: local\nband: 1\n")
	put(t, dir, "agents/"+name+"-agent.yaml", "name: "+name+"-agent\ntool: opencode\nmodel: "+name+"\n")
	return dir
}

func put(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// downloads answers `go mod download` with a folder, as the go command does.
func downloads(t *testing.T, info gomod.Info) catalogDownloads {
	t.Helper()
	s := defaultDownloads()
	s.run = func(context.Context, string, []string, ...string) ([]byte, error) {
		b, err := json.Marshal(info)
		return b, err
	}
	return s
}

func release(version, dir string) gomod.Info {
	return gomod.Info{Path: CatalogModule, Version: version, Sum: "h1:test", Dir: dir}
}

func mustUpdate(t *testing.T, commit, version, dir string) CatalogUpdate {
	t.Helper()
	res, err := downloads(t, release(version, dir)).update(context.Background(), commit)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func hasModel(name string, opts ...Option) bool {
	_, ok := New(opts...).Model(name)
	return ok
}

func hasAgent(name string) bool { _, ok := New().Agent(name); return ok }

func TestCatalogUpdateAndUndo(t *testing.T) {
	catalogHome(t)
	service := New() // a background service that was running all along
	if _, ok := service.Model("newone"); ok {
		t.Fatal("newone is there before the update")
	}
	res := mustUpdate(t, commitOne, versionOne, published(t, "newone"))
	if res.Used != "downloaded" || res.Downloaded.Version != versionOne || res.Downloaded.Commit != commitOne {
		t.Fatalf("status after update: %+v", res.CatalogStatus)
	}
	if len(res.Changes) != 2 || res.Changes[0].Added[0] != "newone" || res.Changes[1].Added[0] != "newone-agent" {
		t.Fatalf("changes = %+v", res.Changes)
	}
	if !hasModel("newone") || !hasAgent("newone-agent") {
		t.Fatal("the new entries are not in the catalog")
	}
	if _, ok := service.Model("newone"); !ok {
		t.Fatal("a running service does not see the update")
	}
	if _, _, _, err := New().Binding("newone-agent"); err != nil {
		t.Fatal(err)
	}

	mustUpdate(t, commitTwo, versionTwo, published(t, "newtwo"))
	if !hasModel("newtwo") || hasModel("newone") {
		t.Fatal("the second download must replace the first")
	}
	for i, want := range []struct{ one, two bool }{{true, false}, {false, false}} {
		if _, err := defaultDownloads().undo(); err != nil {
			t.Fatal(err)
		}
		if hasModel("newone") != want.one || hasModel("newtwo") != want.two {
			t.Fatalf("undo %d: newone=%v newtwo=%v", i+1, hasModel("newone"), hasModel("newtwo"))
		}
	}
	if st := defaultDownloads().status(); st.Used != "built-in" {
		t.Fatalf("status after the last undo: %+v", st)
	}
	if _, err := defaultDownloads().undo(); err == nil {
		t.Fatal("undo with nothing to undo must say so")
	}
}

func TestCatalogUpdateTakesOnlyAnExactCommit(t *testing.T) {
	catalogHome(t)
	for _, name := range []string{"main", "latest", "v1.2.3", "9d7c528", "HEAD", strings.ToUpper("abcdefabcdef"), ""} {
		s := defaultDownloads()
		s.run = func(context.Context, string, []string, ...string) ([]byte, error) {
			t.Errorf("%q reached the download", name)
			return nil, errors.New("no")
		}
		if _, err := s.update(context.Background(), name); err == nil || !strings.Contains(err.Error(), "bashy fleet update COMMIT") {
			t.Errorf("%q: %v", name, err)
		}
	}
	// A branch may be named like a commit; the answer then names another one.
	if _, err := downloads(t, release(versionTwo, published(t, "x"))).update(context.Background(), commitOne); err == nil {
		t.Error("a commit that resolved to another one was accepted")
	}
	tagged := release("v0.1.0", published(t, "x"))
	tagged.Origin = &gomod.Origin{Hash: commitTwo}
	if _, err := downloads(t, tagged).update(context.Background(), commitOne); err == nil {
		t.Error("a tag on another commit was accepted")
	}
	if _, err := downloads(t, tagged).update(context.Background(), commitTwo); err != nil {
		t.Errorf("a tag on the named commit: %v", err)
	}
}

// Every refusal names a next command and leaves the catalog in use.
func TestCatalogUpdateRefusalChangesNothing(t *testing.T) {
	edit := func(name, body string) func(*testing.T, *gomod.Info) {
		return func(t *testing.T, i *gomod.Info) { put(t, i.Dir, name, body) }
	}
	for name, tc := range map[string]struct {
		commit string
		spoil  func(*testing.T, *gomod.Info)
		want   string
	}{
		"checksum":            {commitTwo, func(_ *testing.T, i *gomod.Info) { i.Error = "verifying module: checksum mismatch" }, "checksum mismatch"},
		"no checksum":         {commitTwo, func(_ *testing.T, i *gomod.Info) { i.Sum = "" }, "no checksum"},
		"unreadable tool":     {commitTwo, edit("tools/codex.yaml", "name: [codex"), "codex"},
		"unreadable plan":     {commitTwo, edit("plans/broken.yaml", "name: [x"), "broken"},
		"agent without model": {commitTwo, edit("agents/lost.yaml", "name: lost\ntool: opencode\nmodel: not-there\n"), "not-there"},
		"no first-party tool": {commitTwo, func(t *testing.T, i *gomod.Info) {
			if err := os.Remove(filepath.Join(i.Dir, "tools", "ycode.yaml")); err != nil {
				t.Fatal(err)
			}
		}, "ycode"},
		"missing folder": {commitTwo, func(t *testing.T, i *gomod.Info) {
			if err := os.RemoveAll(filepath.Join(i.Dir, "plans")); err != nil {
				t.Fatal(err)
			}
		}, "plans"},
		"newer format":  {commitTwo, edit("SCHEMA", fmt.Sprintln(CatalogSchema+1)), "bashy self update"},
		"broken format": {commitTwo, edit("SCHEMA", "two\n"), "SCHEMA"},
		"older":         {commitOld, func(_ *testing.T, i *gomod.Info) { i.Version = versionOld }, "older than the built-in"},
	} {
		t.Run(name, func(t *testing.T) {
			catalogHome(t)
			mustUpdate(t, commitOne, versionOne, published(t, "kept"))
			before := defaultDownloads().status()
			info := release(versionTwo, published(t, "refused"))
			tc.spoil(t, &info)
			_, err := downloads(t, info).update(context.Background(), tc.commit)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "nothing was changed") {
				t.Fatalf("error = %v, want %q and that nothing was changed", err, tc.want)
			}
			if !hasModel("kept") || hasModel("refused") {
				t.Fatal("a refused update changed the catalog")
			}
			if after := defaultDownloads().status(); *after.Downloaded != *before.Downloaded || after.Previous != before.Previous {
				t.Fatalf("status changed: %+v, was %+v", after, before)
			}
			left, _ := filepath.Glob(filepath.Join(catalogDir(), "new-*"))
			if len(left) > 0 {
				t.Fatalf("left behind: %v", left)
			}
		})
	}
}

// A bashy that ships a newer catalog must not be held back by an old download.
func TestCatalogOlderDownloadIsNotUsed(t *testing.T) {
	catalogHome(t)
	mustUpdate(t, commitOne, versionOne, published(t, "newone"))
	for builtin, want := range map[string]string{versionTwo: "older", versionOne: "same", "": "local catalog folder"} {
		builtinCatalogVersion = func() string { return builtin }
		if hasModel("newone") {
			t.Errorf("built-in %q: the download is still used", builtin)
		}
		if st := defaultDownloads().status(); st.Used != "built-in" || !strings.Contains(st.Reason, want) || st.Downloaded.Version != versionOne {
			t.Errorf("built-in %q: %+v", builtin, st)
		}
	}
}

func TestCatalogDownloadKeepsTheLayersAbove(t *testing.T) {
	catalogHome(t)
	mustUpdate(t, commitOne, versionOne, published(t, "newone"))
	shared := t.TempDir()
	put(t, shared, "newone.yaml", "name: newone\nprovider: shared\nkind: local\nband: 2\n")
	t.Setenv("BASHY_MODELS_PATH", shared)
	if m, _ := New().Model("newone"); m.Provider != "shared" {
		t.Errorf("shared folder: provider = %q", m.Provider)
	}
	local := filepath.Join(DefaultRoot(), dirModels)
	if err := os.MkdirAll(local, 0o755); err != nil {
		t.Fatal(err)
	}
	put(t, local, "newone.yaml", "name: newone\nprovider: mine\nkind: local\nband: 3\n")
	if m, _ := New().Model("newone"); m.Provider != "mine" {
		t.Errorf("local override: provider = %q", m.Provider)
	}
	t.Setenv("BASHY_MODELS_PATH", "")
	if err := os.RemoveAll(local); err != nil {
		t.Fatal(err)
	}

	t.Setenv(SeedsEnv, "off")
	if models, _ := New().Models(); len(models) != 0 {
		t.Errorf("seeds off: %d models", len(models))
	}
	tools, _ := New().Tools(true)
	for _, tool := range tools {
		if !tool.Builtin {
			t.Errorf("seeds off: tool %s is still there", tool.Name)
		}
	}
	if len(tools) == 0 {
		t.Error("seeds off dropped the first-party tools")
	}
	if st := defaultDownloads().status(); st.Seeds == "" {
		t.Error("status does not mention the switch")
	}
	// The check looks at the download alone, so the switch cannot fail it.
	mustUpdate(t, commitTwo, versionTwo, published(t, "newtwo"))
}

// A test or tool that names its own folder never reads the person's download.
func TestCatalogDownloadStaysInItsHome(t *testing.T) {
	catalogHome(t)
	mustUpdate(t, commitOne, versionOne, published(t, "newone"))
	if hasModel("newone", WithRoot(t.TempDir())) {
		t.Error("another root reads the download")
	}
	if !hasModel("newone", WithRoot(DefaultRoot())) {
		t.Error("the default root, named, does not read the download")
	}
	t.Setenv("BASHY_FLEET_DIR", t.TempDir())
	if hasModel("newone") {
		t.Error("another fleet folder reads the download")
	}
}

func TestCatalogDamagedDownloadFallsBack(t *testing.T) {
	catalogHome(t)
	dir := published(t, "newone")
	mustUpdate(t, commitOne, versionOne, dir)
	if err := os.RemoveAll(filepath.Join(defaultDownloads().versionDir(versionOne), baselineRoot, dirTools)); err != nil {
		t.Fatal(err)
	}
	if hasModel("newone") {
		t.Error("half a download is used")
	}
	if st := defaultDownloads().status(); !strings.Contains(st.Reason, "--undo") {
		t.Errorf("reason = %q", st.Reason)
	}
	mustUpdate(t, commitOne, versionOne, dir)
	if !hasModel("newone") {
		t.Error("the same commit does not repair the download")
	}

	put(t, catalogDir(), catalogActiveFile, "{")
	if st := defaultDownloads().status(); st.Used != "built-in" || !strings.Contains(st.Reason, "--undo") {
		t.Errorf("unreadable record: %+v", st)
	}
	if _, ok := New().Tool("codex"); !ok {
		t.Error("an unreadable record emptied the catalog")
	}
	if _, err := defaultDownloads().undo(); err != nil {
		t.Errorf("the named fix fails: %v", err)
	}
}

func TestCatalogUndoSkipsADamagedVersion(t *testing.T) {
	catalogHome(t)
	mustUpdate(t, commitOne, versionOne, published(t, "newone"))
	mustUpdate(t, commitTwo, versionTwo, published(t, "newtwo"))
	if err := os.RemoveAll(filepath.Join(defaultDownloads().versionDir(versionOne), baselineRoot, dirAgents)); err != nil {
		t.Fatal(err)
	}
	res, err := defaultDownloads().undo()
	if err != nil {
		t.Fatal(err)
	}
	if res.Used != "built-in" || res.Downloaded != nil || hasModel("newone") || hasModel("newtwo") {
		t.Fatalf("undo to a damaged version: %+v", res)
	}
	if !strings.Contains(res.Note, versionOne) || !strings.Contains(res.Note, "missing") {
		t.Fatalf("note = %q", res.Note)
	}
}

func TestCatalogFailedSwitchSaysNothingChanged(t *testing.T) {
	catalogHome(t)
	mustUpdate(t, commitOne, versionOne, published(t, "newone"))
	active := filepath.Join(catalogDir(), catalogActiveFile)
	record, err := os.ReadFile(active)
	if err != nil {
		t.Fatal(err)
	}
	s := defaultDownloads()
	s.run = func(context.Context, string, []string, ...string) ([]byte, error) {
		return json.Marshal(release(versionTwo, published(t, "newtwo")))
	}
	versions := filepath.Join(catalogDir(), "versions")
	fails := func(when string) {
		t.Helper()
		_, err := s.update(context.Background(), commitTwo)
		if err == nil || !strings.Contains(err.Error(), "not changed") || !strings.Contains(err.Error(), "bashy fleet status") {
			t.Fatalf("%s: error = %v", when, err)
		}
	}
	if runtime.GOOS != "windows" && os.Getuid() != 0 {
		if err := os.Chmod(versions, 0o555); err != nil {
			t.Fatal(err)
		}
		fails("at the switch")
		if !hasModel("newone") {
			t.Fatal("the catalog in use is gone")
		}
		if err := os.Chmod(versions, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.RemoveAll(versions); err != nil {
		t.Fatal(err)
	}
	put(t, catalogDir(), "versions", "in the way")
	fails("before the switch")
	if after, _ := os.ReadFile(active); string(after) != string(record) {
		t.Fatalf("the record changed: %s", after)
	}
}

func TestCatalogSecondUpdateIsNamedAsSuch(t *testing.T) {
	catalogHome(t)
	l, err := defaultDownloads().lock("update")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	_, err = defaultDownloads().undo()
	if err == nil || !strings.Contains(err.Error(), "another catalog update is running") || strings.Contains(err.Error(), "Free the disk") {
		t.Fatalf("error = %v", err)
	}
}

func TestCheckCatalogAcceptsTheShippedOne(t *testing.T) {
	t.Setenv(SeedsEnv, "off")
	var shipped fs.FS = baselineFS
	if err := checkCatalog(shipped); err != nil {
		t.Fatal(err)
	}
}
