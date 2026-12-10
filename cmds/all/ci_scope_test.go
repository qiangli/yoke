package all

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCIScopeDoesNotImportEmbeddedPodman pins the scope that scripts/crossvet.sh
// and CI both state: every package of this module EXCEPT external/. The embedded
// podman fork is outside it on purpose — it needs cgo (gpgme) and has unix-only
// files that do not compile for windows.
//
// Leaving external/ out of the package LIST is not enough. `go vet` and `go test`
// compile a package's tests and everything they import, so one _test.go in the
// scope that imports the engine puts the whole fork back into the gate. That is
// what happened: cmds/all/nft_default_test.go blank-imported the engine and the
// cross-OS vet failed for windows (podman's pkg/util/rlimit.go: undefined
// unix.Rlimit) and for linux (gpgme: build constraints exclude all Go files),
// while darwin — the only OS a local `go test` sees — stayed green.
//
// The walk covers every .go file of this module outside external/, tests
// included, under every build tag (imports are read without evaluating
// constraints, since the break was on OSes other than the one running the test).
func TestCIScopeDoesNotImportEmbeddedPodman(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("module root not found at %s: %v", root, err)
	}
	forbidden := []string{
		"github.com/qiangli/yoke/external/podman/engine",
		"go.podman.io/podman/v6",
	}
	fset := token.NewFileSet()
	files := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == root {
				return nil
			}
			switch d.Name() {
			case "external", "testdata", "node_modules":
				return filepath.SkipDir
			}
			if strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			// A nested module (pkg/oci, …) is not part of this module's ./...
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return nil // not this test's business; the compiler reports it
		}
		files++
		rel, _ := filepath.Rel(root, path)
		for _, imp := range f.Imports {
			p := strings.Trim(imp.Path.Value, "\"`")
			for _, bad := range forbidden {
				if p == bad || strings.HasPrefix(p, bad+"/") {
					t.Errorf("%s imports %s: that puts the embedded podman fork into the CI scope, "+
						"which excludes external/ because the fork does not build for windows or without cgo. "+
						"Move the file under external/podman/ (tests that need the engine belong in external/podman/engine), "+
						"or depend on the thin github.com/qiangli/yoke/external/podman wrapper instead; "+
						"then run scripts/crossvet.sh",
						filepath.ToSlash(rel), p)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files < 100 {
		t.Fatalf("walked only %d Go files under %s: the scope walk is broken", files, root)
	}
}
