package shape

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/gitignore"
	"github.com/go-git/go-git/v5/plumbing/object"
	ygit "github.com/qiangli/yoke/git"
)

// validForkPath checks both sides of the reviewed delta before it is mapped
// into the target. Tree entries avoid ambiguity from quoted diff headers.
func validForkPath(name string) error {
	if !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\:\r\n\x00") {
		return fmt.Errorf("patch path %q escapes the mapped root", name)
	}
	for _, part := range strings.Split(strings.ToLower(name), "/") {
		switch strings.TrimRight(part, " .") {
		case ".git", "data", ".data", "secrets", ".secrets", "personal", ".personal":
			return fmt.Errorf("patch path %q is repository metadata, data, secrets or personal content", name)
		}
		if strings.HasPrefix(part, ".env") || strings.HasSuffix(part, ".pem") || strings.HasSuffix(part, ".key") {
			return fmt.Errorf("patch path %q may contain secrets", name)
		}
	}
	return nil
}

func forkChanges(base, head *object.Commit) (object.Changes, error) {
	bt, err := base.Tree()
	if err != nil {
		return nil, err
	}
	ht, err := head.Tree()
	if err != nil {
		return nil, err
	}
	changes, err := object.DiffTree(bt, ht)
	if err != nil {
		return nil, err
	}
	for _, change := range changes {
		for _, entry := range []object.ChangeEntry{change.From, change.To} {
			if entry.Name == "" {
				continue
			}
			if err := validForkPath(entry.Name); err != nil {
				return nil, err
			}
			switch entry.TreeEntry.Mode {
			case filemode.Regular, filemode.Executable, filemode.Deprecated:
			default:
				return nil, fmt.Errorf("patch path %q is not a regular source file", entry.Name)
			}
			ignored, err := forkIgnored(bt, entry.Name)
			if err != nil {
				return nil, err
			}
			if ignored {
				return nil, fmt.Errorf("patch path %q is excluded by the source tree's .gitignore", entry.Name)
			}
		}
	}
	return changes, nil
}

// The reviewed base carries app-specific exclusions such as club's
// runtime directory. Read those rules from Git, independent of local edits
// or a change to .gitignore in the patch being promoted.
func forkIgnored(base *object.Tree, name string) (bool, error) {
	parts := strings.Split(name, "/")
	var patterns []gitignore.Pattern
	for i := range parts {
		file, err := base.File(path.Join(strings.Join(parts[:i], "/"), ".gitignore"))
		if errors.Is(err, object.ErrFileNotFound) {
			continue
		}
		if err != nil {
			return false, err
		}
		text, err := file.Contents()
		if err != nil {
			return false, err
		}
		for _, line := range strings.Split(text, "\n") {
			line = strings.TrimSuffix(line, "\r")
			if line != "" && !strings.HasPrefix(line, "#") {
				patterns = append(patterns, gitignore.ParsePattern(line, parts[:i]))
			}
		}
	}
	return gitignore.NewMatcher(patterns).Match(parts, false), nil
}

func forkBlob(repo *gogit.Repository, entry object.ChangeEntry) ([]byte, error) {
	if entry.Name == "" {
		return nil, nil
	}
	blob, err := repo.BlobObject(entry.TreeEntry.Hash)
	if err != nil {
		return nil, err
	}
	reader, err := blob.Reader()
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return io.ReadAll(reader)
}

func applyForkPatch(dir, prefix string, target *object.Tree, source *gogit.Repository, changes object.Changes) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, change := range changes {
		name := change.To.Name
		if name == "" {
			name = change.From.Name
		}
		mapped := path.Join(prefix, name)
		ignored, err := forkIgnored(target, mapped)
		if err != nil {
			return err
		}
		if ignored {
			return fmt.Errorf("mapped path %q is excluded by the target .gitignore", mapped)
		}
		rel := filepath.FromSlash(mapped)
		// Refuse symlink components even when they resolve inside the clone,
		// where they could redirect a mapped change into an unrelated path.
		for p := rel; p != "."; p = filepath.Dir(p) {
			info, e := root.Lstat(p)
			if e != nil && !errors.Is(e, os.ErrNotExist) {
				return e
			}
			if e == nil && (info.Mode()&os.ModeSymlink != 0 || (p == rel && !info.Mode().IsRegular())) {
				return fmt.Errorf("%s crosses a symlink or non-regular file", name)
			}
		}
		before, err := forkBlob(source, change.From)
		if err != nil {
			return err
		}
		after, err := forkBlob(source, change.To)
		if err != nil {
			return err
		}
		current, err := root.ReadFile(rel)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if change.From.Name == "" && err == nil || change.From.Name != "" && err != nil {
			return fmt.Errorf("path %s changed upstream", name)
		}
		mode := fs.FileMode(0644)
		if change.To.TreeEntry.Mode == filemode.Executable {
			mode = 0755
		}
		if change.From.Name != "" {
			info, err := root.Stat(rel)
			if err != nil {
				return err
			}
			if currentExec := info.Mode()&0111 != 0; currentExec != (change.From.TreeEntry.Mode == filemode.Executable) {
				if change.To.Name == "" {
					return fmt.Errorf("file mode changed upstream at %s", name)
				}
				if currentExec {
					mode = 0755
				} else {
					mode = 0644
				}
			}
		}
		if !bytes.Equal(current, before) {
			if change.To.Name == "" {
				return fmt.Errorf("deleted file %s changed upstream", name)
			}
			var ok bool
			after, ok = ygit.MergeFileContents(before, current, after)
			if !ok {
				return fmt.Errorf("patch conflicts at %s", name)
			}
		}
		if change.To.Name == "" {
			if err := root.Remove(rel); err != nil {
				return err
			}
			continue
		}
		if err := root.MkdirAll(filepath.Dir(rel), 0755); err != nil {
			return err
		}
		if err := root.WriteFile(rel, after, mode); err != nil {
			return err
		}
		if err := root.Chmod(rel, mode); err != nil {
			return err
		}
	}
	return nil
}
