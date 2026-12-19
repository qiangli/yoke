// Package closure records the immutable tool and dependency declarations
// carried by a shaped app. Read Git objects, never a user's mutable checkout.
package closure

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"golang.org/x/mod/modfile"

	"github.com/qiangli/yoke/pkg/artifact"
	"github.com/qiangli/yoke/pkg/gomod"
)

// A manifest is a declaration, not proof that a dependency is available.
// Blobs are in the app's tree, including vendored sources and local replaces.
type Manifest struct {
	Schema  string  `json:"schema"`
	Tree    string  `json:"tree"`
	Runtime string  `json:"runtime"`
	Inputs  []Input `json:"inputs"`
}
type Input struct {
	Path      string   `json:"path"`
	Digest    string   `json:"digest"`
	Tool      string   `json:"tool,omitempty"`
	Minimum   string   `json:"minimum,omitempty"`
	Toolchain string   `json:"toolchain,omitempty"`
	Requires  []string `json:"requires,omitempty"`
}

func Describe(tree *object.Tree) (Manifest, error) {
	m := Manifest{Schema: "bashy.app-closure/v1", Tree: tree.Hash.String(), Runtime: "bashy", Inputs: []Input{}}
	err := tree.Files().ForEach(func(f *object.File) error {
		name := path.Base(f.Name)
		var tool string
		switch name {
		case "go.mod", "app.mod":
			tool = "go"
		case "package.json":
			tool = "node"
		case "pyproject.toml", "requirements.txt":
			tool = "python"
		case "go.sum", "package-lock.json", "pnpm-lock.yaml", "yarn.lock", "uv.lock", "poetry.lock", "Cargo.lock":
		case "Cargo.toml":
			tool = "cargo"
		default:
			return nil
		}
		if strings.HasPrefix(f.Name, "vendor/") || strings.Contains(f.Name, "/vendor/") || strings.Contains("/"+f.Name, "/testdata/") {
			return nil
		}
		if f.Mode != filemode.Regular && f.Mode != filemode.Executable {
			return fmt.Errorf("closure: expected regular declaration %s", f.Name)
		}
		if f.Size > 16<<20 {
			return fmt.Errorf("closure: declaration %s exceeds 16 MiB", f.Name)
		}
		data, err := f.Contents()
		if err != nil {
			return err
		}
		in := Input{Path: f.Name, Digest: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(data))), Tool: tool}
		if tool == "go" {
			mod, err := modfile.ParseLax(f.Name, []byte(data), nil)
			if err != nil {
				return err
			}
			if mod.Go != nil {
				in.Minimum = mod.Go.Version
			}
			if mod.Toolchain != nil {
				in.Toolchain = mod.Toolchain.Name
			}
			for _, r := range mod.Require {
				in.Requires = append(in.Requires, r.Mod.String())
			}
		}
		m.Inputs = append(m.Inputs, in)
		return nil
	})
	return m, err
}

// Record keeps the derived index outside the signed tree. An adopted merge
// may not be checked out; always resolve the precise candidate revision.
func Record(dir, revision string) error {
	repo, err := git.PlainOpen(dir)
	if err != nil {
		return err
	}
	hash, err := repo.ResolveRevision(plumbing.Revision(revision))
	if err != nil {
		return err
	}
	c, err := repo.CommitObject(*hash)
	if err != nil {
		return err
	}
	tree, err := c.Tree()
	if err != nil {
		return err
	}
	m, err := Describe(tree)
	if err != nil {
		return err
	}
	for _, in := range m.Inputs {
		if in.Path == "go.sum" {
			f, err := tree.File(in.Path)
			if err != nil {
				return err
			}
			content, err := f.Contents()
			if err != nil {
				return err
			}
			if err := retainModules([]byte(content)); err != nil {
				return err
			}
		}
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	root := filepath.Join(dir, ".git", "bashy-closure")
	if err = os.MkdirAll(root, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(root, ".closure-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(append(data, '\n'))
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmp.Name(), filepath.Join(root, m.Tree+".json"))
}

// BuildEnv propagates the seal across the verifier's HOME/environment scrub.
// Never let a private module pattern, a user GOENV or toolchain auto-selection
// turn a local miss into an upstream fetch.
func BuildEnv() []string {
	dir := gomod.ProxyDir()
	if !artifact.IsSealed("") {
		return gomod.BuildEnv(dir, nil)
	}
	proxy := gomod.FileURL(dir)
	if strings.ContainsAny(proxy, ",|") {
		proxy = "off"
	}
	return append(gomod.SealedBuildEnv(proxy, nil),
		"BASHY_OFFLINE=1", "GOENV=off", "GOFLAGS=", "GOWORK=off", "GOVCS=*:off", "CGO_ENABLED=0")
}
