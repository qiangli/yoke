package git

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// nativeArchive is `git archive [--format=tar] [--prefix=P/] TREE-ISH
// [--] [PATH...]` with host git's tar layout: a pax global header whose
// comment is the commit id (commits only), then each entry in tree order,
// (Go's tar writer leaves that header's own mtime 0; git stamps it with
// the archive time, which no reader of the comment uses), then the entries
// owned by root (uid/gid 0), mtime the committer time (archive time for a
// bare tree), directories and executables 0775, files 0664, symlinks 0777,
// leading directories of a path operand included, the stream padded to
// git's 10240-byte record. Other formats, --output, --remote, globbing
// pathspecs and export-ignore/export-subst attributes stay host git's.
func nativeArchive(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	format, prefix := "tar", ""
	var operands []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			operands = append(operands, args[i+1:]...)
			i = len(args)
		case a == "--format" && i+1 < len(args):
			i++
			format = args[i]
		case strings.HasPrefix(a, "--format="):
			format = strings.TrimPrefix(a, "--format=")
		case strings.HasPrefix(a, "--prefix="):
			prefix = strings.TrimPrefix(a, "--prefix=")
		case strings.HasPrefix(a, "-"):
			return nil, ErrUnsupported
		default:
			operands = append(operands, a)
		}
	}
	if format != "tar" || len(operands) == 0 {
		return nil, ErrUnsupported
	}
	treeish, specs := operands[0], operands[1:]
	for _, s := range specs {
		if s == "" || strings.HasPrefix(s, ":") || strings.ContainsAny(s, "*?[\\") {
			return nil, ErrUnsupported
		}
	}
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}
	tree, commit, err := archiveTree(repo, treeish)
	if err != nil {
		return nil, err
	}
	// Run from a subdirectory, git archives that subtree.
	wt, err := repo.Worktree()
	if err != nil {
		return nil, ErrUnsupported
	}
	sub := filepath.ToSlash(relToRepoRoot(wt.Filesystem.Root(), dir, "."))
	if sub != "." && sub != "" {
		if tree, err = tree.Tree(sub); err != nil {
			return nil, ErrUnsupported
		}
	}
	attrs := map[string][]byte{}
	overrides := ConfigOverridesFromContext(ctx)
	if _, ok := overrides["core.attributesfile"]; ok || exportAttributes(repo, wt.Filesystem.Root(), tree, attrs) {
		return nil, ErrUnsupported
	}
	filter := buildEOLFilter(repo, wt.Filesystem.Root(), wt.Filesystem.Root(), attrs, overrides)
	for i, s := range specs {
		if c := path.Clean(s); c != "." && (c == ".." || strings.HasPrefix(c, "../") || path.IsAbs(c)) {
			return nil, ErrUnsupported
		} else {
			specs[i] = c
		}
	}

	mtime := time.Now()
	if commit != nil {
		mtime = commit.Committer.When
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if commit != nil {
		if err := tw.WriteHeader(&tar.Header{
			Typeflag:   tar.TypeXGlobalHeader,
			Name:       "pax_global_header",
			PAXRecords: map[string]string{"comment": commit.Hash.String()},
		}); err != nil {
			return nil, ErrUnsupported
		}
	}
	header := func(name string, typ byte, mode int64) *tar.Header {
		return &tar.Header{Typeflag: typ, Name: name, Mode: mode, ModTime: mtime, Uname: "root", Gname: "root"}
	}
	if strings.HasSuffix(prefix, "/") {
		if err := tw.WriteHeader(header(prefix, tar.TypeDir, 0o775)); err != nil {
			return nil, ErrUnsupported
		}
	}
	matched := make([]bool, len(specs))
	// want reports whether p is selected (it or an ancestor is a path
	// operand) and whether it leads to one (an ancestor directory of one).
	want := func(p string) (selected, leads bool) {
		if len(specs) == 0 {
			return true, false
		}
		for i, s := range specs {
			if s == "." || p == s || strings.HasPrefix(p, s+"/") {
				matched[i] = true
				selected = true
			} else if strings.HasPrefix(s, p+"/") {
				leads = true
			}
		}
		return selected, leads
	}
	var walk func(t *object.Tree, base string, all bool) error
	walk = func(t *object.Tree, base string, all bool) error {
		for _, e := range t.Entries {
			p := e.Name
			if base != "" {
				p = base + "/" + e.Name
			}
			selected, leads := all, false
			if !all {
				selected, leads = want(p)
			}
			if !selected && !leads {
				continue
			}
			name := prefix + p
			switch e.Mode {
			case filemode.Dir:
				if err := tw.WriteHeader(header(name+"/", tar.TypeDir, 0o775)); err != nil {
					return ErrUnsupported
				}
				sub, err := repo.TreeObject(e.Hash)
				if err != nil {
					return ErrUnsupported
				}
				if err := walk(sub, p, selected); err != nil {
					return err
				}
			case filemode.Submodule:
				if !selected {
					continue
				}
				if err := tw.WriteHeader(header(name+"/", tar.TypeDir, 0o775)); err != nil {
					return ErrUnsupported
				}
			case filemode.Regular, filemode.Deprecated, filemode.Executable, filemode.Symlink:
				if !selected {
					continue
				}
				data, err := blobBytes(repo, e.Hash)
				if err != nil {
					return ErrUnsupported
				}
				if e.Mode != filemode.Symlink {
					if err := filter.refuseConversion(p); err != nil {
						return ErrUnsupported
					}
					data = filter.toWorktree(p, data)
				}
				var h *tar.Header
				switch e.Mode {
				case filemode.Symlink:
					h = header(name, tar.TypeSymlink, 0o777)
					h.Linkname = string(data)
					data = nil
				case filemode.Executable:
					h = header(name, tar.TypeReg, 0o775)
				default:
					h = header(name, tar.TypeReg, 0o664)
				}
				h.Size = int64(len(data))
				if err := tw.WriteHeader(h); err != nil {
					return ErrUnsupported
				}
				if _, err := tw.Write(data); err != nil {
					return ErrUnsupported
				}
			default:
				return ErrUnsupported
			}
		}
		return nil
	}
	if err := walk(tree, "", false); err != nil {
		return nil, err
	}
	for i, ok := range matched {
		if !ok {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: pathspec '%s' did not match any files\n", specs[i]), ExitCode: 128}, nil
		}
	}
	if err := tw.Close(); err != nil {
		return nil, ErrUnsupported
	}
	const record = 10240
	if n := buf.Len() % record; n != 0 {
		buf.Write(make([]byte, record-n))
	}
	return &ExecResult{Stdout: buf.String()}, nil
}

// archiveTree resolves a tree-ish: a commit (its tree, and the commit for
// the mtime and the comment), an annotated tag (peeled), or a tree.
func archiveTree(repo *gogit.Repository, treeish string) (*object.Tree, *object.Commit, error) {
	var h plumbing.Hash
	if rev, p, ok := SplitRevPath(treeish); ok {
		rp, err := ResolveRevPath(repo, rev, p)
		if err != nil || rp.Mode != filemode.Dir {
			return nil, nil, ErrUnsupported
		}
		t, err := repo.TreeObject(rp.Hash)
		if err != nil {
			return nil, nil, ErrUnsupported
		}
		return t, nil, nil
	}
	if len(treeish) == 40 && plumbing.IsHash(treeish) {
		h = plumbing.NewHash(treeish)
	} else if r, err := repo.ResolveRevision(plumbing.Revision(treeish)); err == nil {
		h = *r
	} else {
		return nil, nil, ErrUnsupported
	}
	for i := 0; i < 16; i++ {
		obj, err := repo.Object(plumbing.AnyObject, h)
		if err != nil {
			return nil, nil, ErrUnsupported
		}
		switch o := obj.(type) {
		case *object.Tag:
			h = o.Target
		case *object.Commit:
			t, err := o.Tree()
			if err != nil {
				return nil, nil, ErrUnsupported
			}
			return t, o, nil
		case *object.Tree:
			return o, nil, nil
		default:
			return nil, nil, ErrUnsupported
		}
	}
	return nil, nil, ErrUnsupported
}

// exportAttributes collects committed rules and reports unsupported exports from
// any .gitattributes in the archived tree, or the repository's
// info/attributes, that names either attribute.
func exportAttributes(repo *gogit.Repository, root string, tree *object.Tree, attrs map[string][]byte) bool {
	uses := func(b []byte) bool {
		return bytes.Contains(b, []byte("export-ignore")) || bytes.Contains(b, []byte("export-subst"))
	}
	if gitDir, err := resolveGitDir(root); err == nil {
		if b, err := os.ReadFile(filepath.Join(gitDir, "info", "attributes")); err == nil && uses(b) {
			return true
		}
	}
	err := tree.Files().ForEach(func(f *object.File) error {
		if path.Base(f.Name) != ".gitattributes" || f.Mode == filemode.Symlink {
			return nil
		}
		b, err := blobBytes(repo, f.Hash)
		if err != nil || uses(b) {
			return io.EOF
		}
		dir, _ := path.Split(f.Name)
		attrs[strings.TrimSuffix(dir, "/")] = b
		return nil
	})
	return err != nil
}
