package closure

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/qiangli/yoke/pkg/gomod"
)

func TestRecordRetainsGoDependency(t *testing.T) {
	home, dep, proxy, app := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("GOMODCACHE", t.TempDir())
	t.Setenv(gomod.ProxyEnv, proxy)
	write := func(dir, file, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, file), []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
	}
	const mod = "module example.com/lib\n\ngo 1.22\n"
	write(dep, "go.mod", mod)
	write(dep, "lib.go", "package lib\nconst V = 5\n")
	pub, err := gomod.Publish(dep, "v0.1.0", proxy)
	if err != nil {
		t.Fatal(err)
	}
	modHash, err := gomod.HashGoModBytes([]byte(mod))
	if err != nil {
		t.Fatal(err)
	}
	lock := "example.com/lib v0.1.0 " + pub.Hash + "\nexample.com/lib v0.1.0/go.mod " + modHash + "\n"
	write(app, "go.mod", "module example.com/demo\n\ngo 1.22\nrequire example.com/lib v0.1.0\n")
	write(app, "go.sum", lock)
	write(app, "main.go", "package main\nimport \"example.com/lib\"\nfunc main(){ println(lib.V) }\n")
	repo, err := git.PlainInit(app, false)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if err := wt.AddWithOptions(&git.AddOptions{All: true}); err != nil {
		t.Fatal(err)
	}
	h, err := wt.Commit("starter", &git.CommitOptions{Author: &object.Signature{Name: "fixture", Email: "fixture@example.test", When: time.Now()}})
	if err != nil {
		t.Fatal(err)
	}
	write(app, "go.sum", "modified")
	if err := Record(app, h.String()); err != nil {
		t.Fatal(err)
	}
	write(app, "go.sum", lock)
	if err := retainModules([]byte(strings.Replace(lock, pub.Hash, "h1:bad", 1))); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("corrupt lock accepted: %v", err)
	}
	if err := os.RemoveAll(proxy); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASHY_OFFLINE", "1")
	t.Setenv("GOPROXY", "https://example.invalid,direct")
	t.Setenv("GONOPROXY", "*")
	t.Setenv("GOMODCACHE", t.TempDir())
	cmd := exec.Command("go", "build", "-modcacherw", "-mod=readonly", "-o", filepath.Join(t.TempDir(), "demo"), ".")
	cmd.Dir = app
	cmd.Env = append(os.Environ(), ForApp(app)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sealed build: %v: %s", err, out)
	}
}
