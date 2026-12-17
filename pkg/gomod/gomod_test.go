package gomod

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/qiangli/coreutils/pkg/weavecli"
)

const (
	headB   = "bbbbbbbbbbbb0000000000000000000000000000"
	headC   = "cccccccccccc0000000000000000000000000000"
	headF   = "ffffffffffff0000000000000000000000000000"
	oldRevB = "000000000001"
)

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fixture: a pins b (stale pseudo-version), b/nested (tag at HEAD),
// c (local replace) and the fork f (versioned replace at HEAD).
func fixture(t *testing.T) (root string, ws *Workspace) {
	t.Helper()
	t.Setenv("GOWORK", "")
	fakeDirty(t, nil)
	root = t.TempDir()
	write(t, filepath.Join(root, "go.work"), "go 1.24\n\nuse (\n\t./a\n\t./b\n\t./b/nested\n\t./c\n\t./f\n)\n")
	write(t, filepath.Join(root, "a/go.mod"), `module example.com/a

go 1.24

require (
	example.com/b v0.0.0-20260101000000-`+oldRevB+`
	example.com/b/nested v1.2.0
	example.com/c v0.0.0
	upstream.example/f/v3 v3.1.0
)

replace example.com/c => ../c

replace upstream.example/f/v3 => example.com/f/v3 v3.0.0-20260102000000-ffffffffffff
`)
	write(t, filepath.Join(root, "b/go.mod"), "module example.com/b\n\ngo 1.24\n\nrequire example.com/c v0.0.0-20260101000000-cccccccccccc\n")
	write(t, filepath.Join(root, "b/nested/go.mod"), "module example.com/b/nested\n\ngo 1.24\n")
	write(t, filepath.Join(root, "c/go.mod"), "module example.com/c\n\ngo 1.24\n")
	write(t, filepath.Join(root, "f/go.mod"), "module upstream.example/f/v3\n\ngo 1.24\n")
	var err error
	ws, err = Load(filepath.Join(root, "a"))
	if err != nil || ws == nil {
		t.Fatalf("Load: %v %v", ws, err)
	}
	return root, ws
}

// fakeDirty replaces DefaultDirty for the test: files maps a repo's base name
// to its modified files. The fixture dirs are not git repositories.
func fakeDirty(t *testing.T, files map[string][]string) {
	t.Helper()
	old := DefaultDirty
	DefaultDirty = func(repo string) ([]string, error) { return files[filepath.Base(repo)], nil }
	t.Cleanup(func() { DefaultDirty = old })
}

func fakeGit(root string) ResolveFunc {
	heads := map[string]string{"b": headB, "c": headC, "f": headF}
	return func(dir, rev string) (string, error) {
		name := filepath.Base(dir)
		if rev == "HEAD" {
			if h, ok := heads[name]; ok {
				return h, nil
			}
			return "", errors.New("no repo")
		}
		if name == "b" && rev == "refs/tags/nested/v1.2.0" {
			return headB, nil
		}
		return "", errors.New("unknown revision")
	}
}

func TestFindWorkspaceHonoursGOWORK(t *testing.T) {
	root, _ := fixture(t)
	if wf, ok := FindWorkspace(filepath.Join(root, "b", "nested")); !ok || wf != filepath.Join(root, "go.work") {
		t.Fatalf("walk up: %q %v", wf, ok)
	}
	t.Setenv("GOWORK", "off")
	if _, ok := FindWorkspace(root); ok {
		t.Fatal("GOWORK=off still found a workspace")
	}
	if ws, err := Load(root); ws != nil || err != nil {
		t.Fatalf("GOWORK=off Load = %v, %v; want nil, nil", ws, err)
	}
}

func TestSiblingRequiresAndDirs(t *testing.T) {
	root, ws := fixture(t)
	a := ws.Module(filepath.Join(root, "a"))
	var got []string
	for _, r := range ws.SiblingRequires(a) {
		got = append(got, r.Path+"@"+r.Version)
	}
	want := []string{
		"example.com/b@v0.0.0-20260101000000-" + oldRevB,
		"example.com/b/nested@v1.2.0",
		"example.com/c@",
		"upstream.example/f/v3@v3.0.0-20260102000000-ffffffffffff",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("requires\n got %v\nwant %v", got, want)
	}
	// b/nested collapses to b; c is reached directly and through b.
	dirs := ws.SiblingDirs(a)
	wantDirs := []string{filepath.Join(root, "b"), filepath.Join(root, "c"), filepath.Join(root, "f")}
	if !reflect.DeepEqual(dirs, wantDirs) {
		t.Fatalf("dirs\n got %v\nwant %v", dirs, wantDirs)
	}
	// A nested module that is its own git repo (a submodule) is its own repo.
	write(t, filepath.Join(root, "b/nested/.git"), "gitdir: ../../.git/modules/nested\n")
	if got := ws.RepoDir(filepath.Join(root, "b", "nested")); got != filepath.Join(root, "b", "nested") {
		t.Fatalf("submodule RepoDir = %s", got)
	}
	// The umbrella's own .git never makes the root a sibling repo.
	write(t, filepath.Join(root, ".git/HEAD"), "ref: refs/heads/dev\n")
	if got := ws.RepoDir(filepath.Join(root, "b")); got != filepath.Join(root, "b") {
		t.Fatalf("RepoDir under an umbrella = %s", got)
	}
}

func TestDrift(t *testing.T) {
	root, ws := fixture(t)
	got := map[string]State{}
	for _, d := range ws.Drift(ws.Module(filepath.Join(root, "a")), fakeGit(root)) {
		got[d.Name] = d.State
	}
	want := map[string]State{"b": Stale, "b/nested": InSync, "c": Unknown, "f": InSync}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("drift\n got %v\nwant %v", got, want)
	}
	// b pins c at c's HEAD.
	for _, d := range ws.Drift(ws.Module(filepath.Join(root, "b")), fakeGit(root)) {
		if d.State != InSync {
			t.Fatalf("b -> %s: %s %s", d.Name, d.State, d.Reason)
		}
	}
}

func TestCompareRules(t *testing.T) {
	head := "0123456789ab" + strings.Repeat("0", 28)
	noTag := func(string) (string, error) { return "", errors.New("none") }
	cases := []struct {
		r    Require
		want State
	}{
		{Require{Version: "v0.0.0-20260101000000-0123456789ab"}, InSync},
		{Require{Version: "v0.0.0-20260101000000-ffffffffffff"}, Stale},
		{Require{Version: "v0.0.0-00010101000000-000000000000"}, Unknown},
		{Require{Version: "v0.0.0"}, Unknown},
		{Require{Version: "v1.0.0"}, Unknown}, // tag missing
		{Require{Local: true, Via: "../x"}, Unknown},
	}
	for _, c := range cases {
		if got, why := compare(c.r, head, noTag); got != c.want {
			t.Errorf("%+v: %s (%s), want %s", c.r, got, why, c.want)
		}
	}
	if got, _ := compare(Require{Version: "v1.0.0"}, head, func(string) (string, error) { return "f" + head[1:], nil }); got != Stale {
		t.Errorf("tag at another commit: %s, want stale", got)
	}
}

func TestSyncRunsGoGetAndReplaceEdit(t *testing.T) {
	root, ws := fixture(t)
	var calls []string
	run := func(_ context.Context, dir string, env []string, args ...string) ([]byte, error) {
		if args[0] == "mod" && args[1] == "download" {
			return forkDownload(t, root, dir, args)
		}
		if dir != filepath.Join(root, "a") || !reflect.DeepEqual(env, pinnedEnv) {
			t.Errorf("run in %s env %v", dir, env)
		}
		calls = append(calls, strings.Join(args, " "))
		return nil, nil
	}
	// Make f stale too so the fork-replace path runs.
	git := fakeGit(root)
	stale := func(dir, rev string) (string, error) {
		if filepath.Base(dir) == "f" && rev == "HEAD" {
			return "999999999999" + strings.Repeat("0", 28), nil
		}
		return git(dir, rev)
	}
	ch, err := ws.Sync(context.Background(), ws.Module(filepath.Join(root, "a")), nil, stale, run)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"get example.com/b@" + headB,
		"mod edit -replace=upstream.example/f/v3=example.com/f/v3@" + forkPseudo,
		"mod tidy",
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls\n got %q\nwant %q", calls, want)
	}
	if len(ch) != 2 {
		t.Fatalf("changes = %+v", ch)
	}
	// --only limits; nothing stale means no tidy.
	calls = nil
	if ch, err := ws.Sync(context.Background(), ws.Module(filepath.Join(root, "a")), []string{"c"}, git, run); err != nil || ch != nil || calls != nil {
		t.Fatalf("only c (local replace): %v %v %v", ch, err, calls)
	}
}

// TestSyncRetriesGoGetByVersion: the module proxy can lack a nested module at
// a commit and still have its parent; go get by commit then fails ("found,
// but does not contain package"). Sync resolves the commit to the module's
// version and asks again by version.
func TestSyncRetriesGoGetByVersion(t *testing.T) {
	root, ws := fixture(t)
	const pseudo = "v0.0.0-20260103000000-bbbbbbbbbbbb"
	var calls []string
	run := func(_ context.Context, dir string, _ []string, args ...string) ([]byte, error) {
		if args[0] == "mod" && args[1] == "download" {
			if strings.HasPrefix(dir, root) || args[len(args)-1] != "example.com/b@"+headB {
				t.Errorf("download in %s: %q", dir, args)
			}
			return []byte(`{"Path":"example.com/b","Version":"` + pseudo + `"}`), nil
		}
		calls = append(calls, strings.Join(args, " "))
		if args[0] == "get" && strings.HasSuffix(args[1], "@"+headB) {
			return nil, errors.New("module found, but does not contain package example.com/b")
		}
		return nil, nil
	}
	ch, err := ws.Sync(context.Background(), ws.Module(filepath.Join(root, "a")), nil, fakeGit(root), run)
	want := []string{"get example.com/b@" + headB, "get example.com/b@" + pseudo, "mod tidy"}
	if err != nil || len(ch) != 1 || !reflect.DeepEqual(calls, want) {
		t.Fatalf("Sync = %+v, %v\n got %q\nwant %q", ch, err, calls, want)
	}
	// A commit that cannot be resolved either reports the first failure.
	fail := func(_ context.Context, _ string, _ []string, args ...string) ([]byte, error) {
		return nil, errors.New("go " + args[0] + " failed")
	}
	if _, err := ws.Sync(context.Background(), ws.Module(filepath.Join(root, "a")), nil, fakeGit(root), fail); err == nil || !strings.Contains(err.Error(), "go get failed") {
		t.Fatalf("unresolvable commit: %v, want the go get failure", err)
	}
}

// TestSyncRefusesSiblingWithDirtyGoMod: a sibling whose go.mod or go.sum is
// uncommitted has a HEAD that is about to move, so pinning it is refused
// before the go command runs.
func TestSyncRefusesSiblingWithDirtyGoMod(t *testing.T) {
	root, ws := fixture(t)
	a := ws.Module(filepath.Join(root, "a"))
	var calls []string
	run := func(_ context.Context, _ string, _ []string, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		return nil, nil
	}
	before, err := os.ReadFile(filepath.Join(root, "a", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}

	fakeDirty(t, map[string][]string{"b": {"README.md", "go.mod", "go.sum", "nested/go.mod"}})
	ch, err := ws.Sync(context.Background(), a, nil, fakeGit(root), run)
	if ExitCodeOf(err) != weavecli.ExitPrecondFail || ch != nil {
		t.Fatalf("dirty go.mod: Sync = %+v, %v (code %d); want ExitPrecondFail", ch, err, ExitCodeOf(err))
	}
	if len(calls) != 0 {
		t.Fatalf("go ran despite the refusal: %q", calls)
	}
	if after, _ := os.ReadFile(filepath.Join(root, "a", "go.mod")); string(after) != string(before) {
		t.Fatalf("go.mod changed on refusal:\n%s", after)
	}
	repoB := filepath.Join(root, "b")
	for _, want := range []string{
		"example.com/b (b)", "go.mod, go.sum", "stale",
		"git -C " + repoB + " commit", "-- go.mod go.sum",
		"git -C " + repoB + " push",
		"bashy mod sync " + filepath.Join(root, "a"),
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal lacks %q:\n%s", want, err)
		}
	}
	// b/nested is in sync, so its dirty go.mod is not what was refused.
	if strings.Contains(err.Error(), "nested/go.mod") {
		t.Errorf("refusal names a file of another module:\n%s", err)
	}

	// A dirty file that is not the sibling's go.mod or go.sum does not block.
	fakeDirty(t, map[string][]string{"b": {"README.md", "nested/go.mod", "cmd/go.mod"}})
	ch, err = ws.Sync(context.Background(), a, nil, fakeGit(root), run)
	want := []string{"get example.com/b@" + headB, "mod tidy"}
	if err != nil || len(ch) != 1 || !reflect.DeepEqual(calls, want) {
		t.Fatalf("dirty unrelated file: Sync = %+v, %v, calls %q; want %q", ch, err, calls, want)
	}

	// --only: a dirty sibling that is filtered out is not checked.
	calls = nil
	fakeDirty(t, map[string][]string{"b": {"go.mod"}})
	ch, err = ws.Sync(context.Background(), a, []string{"upstream.example/f/v3"}, staleFork(root), func(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
		if args[0] == "mod" && args[1] == "download" {
			return forkDownload(t, root, dir, args)
		}
		return run(ctx, dir, env, args...)
	})
	want = []string{"mod edit -replace=upstream.example/f/v3=example.com/f/v3@" + forkPseudo, "mod tidy"}
	if err != nil || len(ch) != 1 || !reflect.DeepEqual(calls, want) {
		t.Fatalf("dirty sibling excluded by --only: Sync = %+v, %v, calls %q; want %q", ch, err, calls, want)
	}
	// ...and selecting it is refused again.
	if _, err := ws.Sync(context.Background(), a, []string{"b"}, staleFork(root), run); ExitCodeOf(err) != weavecli.ExitPrecondFail {
		t.Fatalf("--only b with dirty go.mod: %v, want ExitPrecondFail", err)
	}
}

const forkPseudo = "v3.0.0-20260103000000-999999999999"

// forkDownload answers `go mod download -json example.com/f/v3@<sha>` the way
// the go command does: with the canonical pseudo-version, run outside the
// consumer module.
func forkDownload(t *testing.T, root, dir string, args []string) ([]byte, error) {
	t.Helper()
	if strings.HasPrefix(dir, root) {
		t.Errorf("download ran inside the workspace: %s", dir)
	}
	spec := args[len(args)-1]
	if !strings.HasPrefix(spec, "example.com/f/v3@9999") || strings.Contains(spec, forkPseudo) {
		t.Errorf("download spec %q", spec)
	}
	return []byte(`{"Path":"example.com/f/v3","Version":"` + forkPseudo + `","Dir":"/cache/f"}`), nil
}

func staleFork(root string) ResolveFunc {
	git := fakeGit(root)
	return func(dir, rev string) (string, error) {
		if filepath.Base(dir) == "f" && rev == "HEAD" {
			return "999999999999" + strings.Repeat("0", 28), nil
		}
		return git(dir, rev)
	}
}

func TestSyncForkReplaceResolvesPseudoVersionBeforeMutation(t *testing.T) {
	root, ws := fixture(t)
	a := ws.Module(filepath.Join(root, "a"))
	sha := "999999999999" + strings.Repeat("0", 28)
	for name, bad := range map[string]func(args []string) ([]byte, error){
		"go fails": func([]string) ([]byte, error) {
			return []byte(`{"Path":"example.com/f/v3","Error":"unknown revision"}`), errors.New("exit 1")
		},
		"raw sha version": func([]string) ([]byte, error) {
			return []byte(`{"Path":"example.com/f/v3","Version":"` + sha + `"}`), nil
		},
		"wrong major": func([]string) ([]byte, error) {
			return []byte(`{"Path":"example.com/f/v3","Version":"v1.0.0-20260103000000-999999999999"}`), nil
		},
	} {
		var calls []string
		run := func(_ context.Context, dir string, _ []string, args ...string) ([]byte, error) {
			if args[0] == "mod" && args[1] == "download" {
				return bad(args)
			}
			calls = append(calls, strings.Join(args, " "))
			return nil, nil
		}
		ch, err := ws.Sync(context.Background(), a, nil, staleFork(root), run)
		if err == nil || ch != nil {
			t.Errorf("%s: want error and no changes, got %v %v", name, ch, err)
		}
		if len(calls) != 0 {
			t.Errorf("%s: go.mod mutated before the error (stale sibling b included): %q", name, calls)
		}
	}
	// --only the fork: the edit carries the resolved version, never the SHA.
	var calls []string
	run := func(_ context.Context, dir string, _ []string, args ...string) ([]byte, error) {
		if args[0] == "mod" && args[1] == "download" {
			return forkDownload(t, root, dir, args)
		}
		calls = append(calls, strings.Join(args, " "))
		return nil, nil
	}
	if _, err := ws.Sync(context.Background(), a, []string{"f"}, staleFork(root), run); err != nil {
		t.Fatal(err)
	}
	want := []string{"mod edit -replace=upstream.example/f/v3=example.com/f/v3@" + forkPseudo, "mod tidy"}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls\n got %q\nwant %q", calls, want)
	}
	for _, c := range calls {
		if strings.Contains(c, sha) {
			t.Errorf("raw sha reached go mod edit: %s", c)
		}
	}
}

func TestModuleDir(t *testing.T) {
	for _, bad := range []string{"example.com/x", "example.com/x@latest", "example.com/x@main", "Bad Path@v1.0.0"} {
		if _, err := ModuleDir(context.Background(), bad, false, nil); ExitCodeOf(err) != weavecli.ExitInvalidArg {
			t.Errorf("%s: %v, want invalid arg", bad, err)
		}
	}
	var gotEnv []string
	run := func(_ context.Context, _ string, env []string, args ...string) ([]byte, error) {
		gotEnv = env
		if strings.Join(args, " ") != "mod download -json example.com/x@v1.0.0" {
			t.Errorf("args %v", args)
		}
		return []byte(`{"Path":"example.com/x","Version":"v1.0.0","Dir":"/cache/example.com/x@v1.0.0","Sum":"h1:x"}`), nil
	}
	info, err := ModuleDir(context.Background(), "example.com/x@v1.0.0", true, run)
	if err != nil || info.Dir != "/cache/example.com/x@v1.0.0" {
		t.Fatalf("info %+v %v", info, err)
	}
	if !strings.Contains(strings.Join(gotEnv, " "), "GOPROXY=off") {
		t.Fatalf("offline env %v", gotEnv)
	}
	fail := func(context.Context, string, []string, ...string) ([]byte, error) {
		return []byte(`{"Path":"example.com/x","Version":"v1.0.0","Error":"not in cache"}`), errors.New("exit 1")
	}
	if _, err := ModuleDir(context.Background(), "example.com/x@v1.0.0", true, fail); ExitCodeOf(err) != weavecli.ExitDepUnhealthy {
		t.Fatalf("download error: %v", err)
	}
}

func TestTools(t *testing.T) {
	tools, err := Tools([]byte(`module example.com/bashy

go 1.24

tool example.com/outpost/cmd/outpost

require (
	example.com/outpost v0.0.0-20261001000000-abcdefabcdef
	example.com/outpost/cmd v1.0.0
)
`))
	if err != nil || len(tools) != 1 {
		t.Fatalf("%v %v", tools, err)
	}
	if tl := tools[0]; tl.Module != "example.com/outpost/cmd" || tl.Version != "v1.0.0" {
		t.Fatalf("longest prefix: %+v", tl)
	}
	tools, _ = Tools([]byte("module m\n\ngo 1.24\n\ntool example.com/o/cmd/o\n\nrequire example.com/o v0.0.0-20261001000000-abcdefabcdef\n"))
	if tools[0].Commit != "abcdefabcdef" {
		t.Fatalf("commit %+v", tools[0])
	}
}

func TestInit(t *testing.T) {
	dir := t.TempDir()
	if _, err := Init(dir, "", ""); ExitCodeOf(err) != weavecli.ExitInputRequired {
		t.Fatalf("no remote: %v", err)
	}
	res, err := Init(dir, "github.com/owner/bashsharp-tests", "1.24")
	if err != nil || !reflect.DeepEqual(res.Created, []string{"go.mod", "pkg.go"}) || len(res.Warnings) != 1 {
		t.Fatalf("first: %+v %v", res, err)
	}
	pkg, _ := os.ReadFile(filepath.Join(dir, "pkg.go"))
	if !strings.Contains(string(pkg), "package bashsharptests") {
		t.Fatalf("pkg.go:\n%s", pkg)
	}
	// Idempotent; the module path is read back from go.mod.
	res, err = Init(dir, "", "")
	if err != nil || len(res.Created) != 0 || !reflect.DeepEqual(res.Unchanged, []string{"go.mod", "pkg.go"}) {
		t.Fatalf("second: %+v %v", res, err)
	}
	if _, err := Init(dir, "github.com/owner/other", ""); ExitCodeOf(err) != weavecli.ExitStateConflict {
		t.Fatalf("path mismatch: %v", err)
	}
	// A Go project gets no stub.
	goDir := t.TempDir()
	write(t, filepath.Join(goDir, "main.go"), "package main\n")
	write(t, filepath.Join(goDir, "LICENSE"), "MIT\n")
	if res, err := Init(goDir, "github.com/owner/tool", "1.24"); err != nil || !reflect.DeepEqual(res.Created, []string{"go.mod"}) || len(res.Warnings) != 0 {
		t.Fatalf("go project: %+v %v", res, err)
	}
}

func TestModulePathFromRemote(t *testing.T) {
	for in, want := range map[string]string{
		"git@github.com:qiangli/agent-bench.git":  "github.com/qiangli/agent-bench",
		"https://github.com/dhnt/appstore.git":    "github.com/dhnt/appstore",
		"https://github.com/bashsharp/tour":       "github.com/bashsharp/tour",
		"ssh://git@github.com/qiangli/yoke.git":   "github.com/qiangli/yoke",
		"https://user@example.com/owner/repo.git": "example.com/owner/repo",
	} {
		if got, err := ModulePathFromRemote(in); err != nil || got != want {
			t.Errorf("%s = %q %v, want %s", in, got, err, want)
		}
	}
	if got := PackageName("github.com/qiangli/sh/v3"); got != "sh" {
		t.Errorf("PackageName v3 = %s", got)
	}
	if got := PackageName("example.com/2fa"); got != "x2fa" {
		t.Errorf("PackageName digit = %s", got)
	}
}

func TestRunDriftExitCodes(t *testing.T) {
	t.Setenv("GOWORK", "off")
	var out, errb strings.Builder
	if code := Run([]string{"drift", t.TempDir()}, &out, &errb); code != 0 || !strings.Contains(out.String(), "no go.work") {
		t.Fatalf("standalone: code %d out %q err %q", code, out.String(), errb.String())
	}
	if code := Run([]string{"dir", "example.com/x@latest"}, &out, &errb); code != weavecli.ExitInvalidArg {
		t.Fatalf("dir latest: %d", code)
	}
}

func TestSyncPreservesVersionedGenieReplace(t *testing.T) {
	t.Setenv("GOWORK", "")
	fakeDirty(t, nil) // the fixture dirs are not git repositories
	root := t.TempDir()
	const genie = "github.com/qiangli/ycode/examples/genie"
	const oldPin = "v0.0.0-20261207233007-5edbed83f6bd"
	const newPin = "v0.0.0-20261208020255-c3223542aabd"
	const ycodeHEAD = "c3223542aabd0000000000000000000000000000"
	const selector = genie + " v0.0.0 => " + genie + " "
	consumer := filepath.Join(root, "bashy")
	goMod := filepath.Join(consumer, "go.mod")
	write(t, filepath.Join(root, "go.work"), "go 1.24\nuse (\n ./bashy\n ./ycode/examples/genie\n)\n")
	write(t, goMod, "module github.com/qiangli/bashy\n\ngo 1.24\n\nrequire "+genie+
		" v0.0.0\n\nreplace "+selector+oldPin+"\n")
	write(t, filepath.Join(root, "ycode/examples/genie/go.mod"), "module "+genie+"\n\ngo 1.24\n")
	ws, err := Load(consumer)
	if err != nil {
		t.Fatal(err)
	}
	resolve := func(_, _ string) (string, error) { return ycodeHEAD, nil }
	run := func(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
		switch strings.Join(args[:2], " ") {
		case "mod download":
			if args[len(args)-1] != genie+"@"+ycodeHEAD {
				t.Fatalf("download command = %q", args)
			}
			return []byte(`{"Version":"` + newPin + `"}`), nil
		case "mod tidy":
			return nil, nil
		default:
			return RunGo(ctx, dir, env, args...)
		}
	}
	changes, err := ws.Sync(context.Background(), ws.Module(consumer), nil, resolve, run)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(goMod)
	if err != nil {
		t.Fatal(err)
	}
	if want := "replace " + selector + newPin; !strings.Contains(string(got), want+"\n") {
		t.Fatalf("go.mod after sync:\n%s\nwant %s", got, want)
	}
	if len(changes) != 1 || changes[0].From != oldPin || changes[0].To != newPin {
		t.Fatalf("changes = %+v", changes)
	}
}

// A versioned replace that points into a sibling repository is a pin on that
// sibling even when no require names it: an upstream module replaced by a
// fork the sibling keeps in a nested module go.work does not list, and a
// sibling module that is only replaced. Drift reports both and Sync moves
// both with a replace edit.
func TestReplaceIntoSiblingRepoIsAPin(t *testing.T) {
	t.Setenv("GOWORK", "")
	fakeDirty(t, nil)
	root := t.TempDir()
	const old = "v0.0.0-20260101000000-" + oldRevB
	const pseudo = "v0.0.0-20260103000000-bbbbbbbbbbbb"
	write(t, filepath.Join(root, "go.work"), "go 1.24\n\nuse (\n\t./a\n\t./b\n\t./b/nested\n)\n")
	write(t, filepath.Join(root, "a/go.mod"), "module example.com/a\n\ngo 1.24\n\nrequire upstream.example/w v1.0.0\n\n"+
		"replace upstream.example/w => example.com/b/external/w "+old+"\n\n"+
		"replace example.com/b/nested => example.com/b/nested "+old+"\n\n"+
		"replace other.example/x => elsewhere.example/x v1.0.0\n")
	write(t, filepath.Join(root, "b/go.mod"), "module example.com/b\n\ngo 1.24\n")
	write(t, filepath.Join(root, "b/nested/go.mod"), "module example.com/b/nested\n\ngo 1.24\n")
	write(t, filepath.Join(root, "b/external/w/go.mod"), "module example.com/b/external/w\n\ngo 1.24\n")
	ws, err := Load(filepath.Join(root, "a"))
	if err != nil || ws == nil {
		t.Fatalf("Load: %v %v", ws, err)
	}
	a := ws.Module(filepath.Join(root, "a"))
	resolve := func(dir, rev string) (string, error) {
		if filepath.Base(dir) == "b" && rev == "HEAD" {
			return headB, nil
		}
		return "", errors.New("unknown revision")
	}
	var got []string
	for _, d := range ws.Drift(a, resolve) {
		got = append(got, d.Sibling+" "+d.Name+" "+string(d.State))
	}
	want := []string{"example.com/b/nested b/nested stale", "upstream.example/w b/external/w stale"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("drift\n got %q\nwant %q", got, want)
	}
	var calls []string
	run := func(_ context.Context, _ string, _ []string, args ...string) ([]byte, error) {
		if args[0] == "mod" && args[1] == "download" {
			return []byte(`{"Version":"` + pseudo + `"}`), nil
		}
		calls = append(calls, strings.Join(args, " "))
		return nil, nil
	}
	ch, err := ws.Sync(context.Background(), a, nil, resolve, run)
	wantCalls := []string{
		"mod edit -replace=example.com/b/nested=example.com/b/nested@" + pseudo,
		"mod edit -replace=upstream.example/w=example.com/b/external/w@" + pseudo,
		"mod tidy",
	}
	if err != nil || len(ch) != 2 || !reflect.DeepEqual(calls, wantCalls) {
		t.Fatalf("Sync = %+v, %v\n got %q\nwant %q", ch, err, calls, wantCalls)
	}
	// The same module's own nested forks are its own wiring, not a pin.
	if r := ws.SiblingRequires(ws.Module(filepath.Join(root, "b"))); len(r) != 0 {
		t.Fatalf("b pins = %+v, want none", r)
	}
}
