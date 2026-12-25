package src

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/shape/state"
)

// ShippedFile is one file of an installed app that a later release changed.
type ShippedFile struct {
	Path    string   // slash-separated, inside the app's source
	Data    []byte   // what this release ships
	Was     []string // sha256 of each earlier shipped version
	Replace bool     // also replace a copy somebody changed
}

// ShippedFileResult names what moved, or what stopped it.
type ShippedFileResult struct {
	Replaced []string `json:"replaced,omitempty"` // "base" or a principal
	Changed  []string `json:"changed,omitempty"`  // copies that match no shipped version
}

// ReplaceShippedFile brings one shipped file up to date in the app's base and in
// every version somebody runs. Each version keeps its other files and gains one
// commit, so undo returns to the one before. A changed copy stops the whole
// call before anything is written, unless f.Replace is set. App data is not touched.
func ReplaceShippedFile(home, app string, f ShippedFile) (ShippedFileResult, error) {
	var out ShippedFileResult
	if home == "" {
		home = Home()
	}
	dir, err := repoDir(home, app)
	if err != nil {
		return out, err
	}
	r, err := gogit.PlainOpen(dir)
	if err != nil {
		return out, fmt.Errorf("src: open %s: %w", dir, err)
	}
	base, err := readPristine(dir)
	if err != nil {
		return out, err
	}
	want := plumbing.ComputeHash(plumbing.BlobObject, f.Data)
	// stale reports a copy to replace; a copy somebody changed is noted under who.
	stale := func(c *object.Commit, who string) (bool, error) {
		file, err := c.File(f.Path)
		if err != nil {
			return false, fmt.Errorf("src: %s has no %s in %s: %w", app, f.Path, who, err)
		}
		if file.Hash == want {
			return false, nil
		}
		text, err := file.Contents()
		if err != nil {
			return false, err
		}
		sum := sha256.Sum256([]byte(text))
		if !slices.Contains(f.Was, hex.EncodeToString(sum[:])) {
			out.Changed = append(out.Changed, who)
		}
		return true, nil
	}
	oldBase, err := stale(base, "base")
	if err != nil {
		return out, err
	}
	lines, err := PrincipalLines(dir)
	if err != nil {
		return out, err
	}
	active := map[string]*object.Commit{}
	for _, l := range lines {
		store, err := state.OpenAt(home, app, l.Principal)
		if err != nil {
			return out, err
		}
		st, err := store.Read()
		if err != nil {
			return out, err
		}
		if st.ActiveRevision == "" {
			continue // served from the base
		}
		c, err := r.CommitObject(plumbing.NewHash(st.ActiveRevision))
		if err != nil {
			return out, fmt.Errorf("src: %s version %s of %s: %w", app, shortSHA(st.ActiveRevision), l.Principal, err)
		}
		old, err := stale(c, l.Principal)
		if err != nil {
			return out, err
		}
		if old {
			active[l.Principal] = c
		}
	}
	if len(out.Changed) > 0 && !f.Replace {
		return out, fmt.Errorf("src: %s: %s was changed here (%s), so it is not replaced", app, f.Path, strings.Join(out.Changed, ", "))
	}
	if oldBase {
		_, err := fleet.SeedShapedSource(dir, "Update "+f.Path+" from the release", func(root string) error {
			return writeTree(base, root, f)
		})
		if err != nil {
			return out, err
		}
		out.Replaced = append(out.Replaced, "base")
	}
	for _, l := range lines {
		c := active[l.Principal]
		if c == nil {
			continue
		}
		tree, err := treeWithFile(r, c.TreeHash, strings.Split(f.Path, "/"), f.Data)
		if err != nil {
			return out, err
		}
		what := "Update " + f.Path + " from the release"
		rev, err := recordLineCommit(dir, c.Hash, tree, what+"\n", "bashy", "bashy@localhost", c.Committer.When)
		if err != nil {
			return out, err
		}
		shipped := state.GateFunc(func(string, string, string) (state.EvidenceRef, error) {
			return state.EvidenceRef{Verdict: "shipped", EvidenceID: want.String()}, nil
		})
		if _, err := Activate(home, app, rev, l.Principal, ActivateOptions{ExpectedBase: c.Hash.String(), Gate: shipped, Request: what, Author: "bashy"}); err != nil {
			return out, err
		}
		out.Replaced = append(out.Replaced, l.Principal)
	}
	return out, nil
}

// writeTree lays out c's files under root with f in its new form.
func writeTree(c *object.Commit, root string, f ShippedFile) error {
	files, err := c.Files()
	if err != nil {
		return err
	}
	return files.ForEach(func(file *object.File) error {
		data := f.Data
		if file.Name != f.Path {
			text, err := file.Contents()
			if err != nil {
				return err
			}
			data = []byte(text)
		}
		to := filepath.Join(root, filepath.FromSlash(file.Name))
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		mode, err := file.Mode.ToOSFileMode()
		if err != nil {
			return err
		}
		return os.WriteFile(to, data, mode.Perm())
	})
}

// treeWithFile stores a copy of the tree in which path holds data.
func treeWithFile(r *gogit.Repository, hash plumbing.Hash, path []string, data []byte) (plumbing.Hash, error) {
	t, err := r.TreeObject(hash)
	if err != nil {
		return plumbing.ZeroHash, err
	}
	next := &object.Tree{Entries: slices.Clone(t.Entries)}
	i := slices.IndexFunc(next.Entries, func(e object.TreeEntry) bool { return e.Name == path[0] })
	if i < 0 || (len(path) > 1) != (next.Entries[i].Mode == filemode.Dir) {
		return plumbing.ZeroHash, fmt.Errorf("src: no file at %s", strings.Join(path, "/"))
	}
	store := func(kind plumbing.ObjectType, encode func(plumbing.EncodedObject) error) (plumbing.Hash, error) {
		o := r.Storer.NewEncodedObject()
		o.SetType(kind)
		if err := encode(o); err != nil {
			return plumbing.ZeroHash, err
		}
		return r.Storer.SetEncodedObject(o)
	}
	if len(path) > 1 {
		next.Entries[i].Hash, err = treeWithFile(r, next.Entries[i].Hash, path[1:], data)
	} else {
		next.Entries[i].Hash, err = store(plumbing.BlobObject, func(o plumbing.EncodedObject) error {
			w, err := o.Writer()
			if err != nil {
				return err
			}
			if _, err := w.Write(data); err != nil {
				return err
			}
			return w.Close()
		})
	}
	if err != nil {
		return plumbing.ZeroHash, err
	}
	return store(plumbing.TreeObject, func(o plumbing.EncodedObject) error { return next.Encode(o) })
}
