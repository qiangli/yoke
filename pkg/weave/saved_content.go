package weave

import (
	"crypto/sha256"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Keep stdout separate: a warning on stderr isn't part of a patch or filename.
func saveOutput(dir string, args ...string) (string, error) {
	cmd := workspaceGit(append([]string{"-C", dir}, args...)...)
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s: %w", args[0], err)
	}
	return string(out), nil
}

type savedFile struct {
	Mode   os.FileMode
	Digest [32]byte
}

// Enumerate tracked and nonignored untracked files independently of the diff.
// A gitlink or embedded repository needs its own inventory, not just its OID.
// When dst is supplied, materialize the same files without their .git metadata.
func savedTree(root, dst string) (map[string]savedFile, []string, error) {
	files := map[string]savedFile{}
	var nested []string
	var visit func(string) error
	visit = func(rel string) error {
		dir := filepath.Join(root, rel)
		names, err := saveOutput(dir, "ls-files", "--cached", "--others", "--exclude-standard", "-z")
		if err != nil {
			return err
		}
		for _, name := range strings.Split(names, "\x00") {
			if name == "" {
				continue
			}
			path := filepath.Join(rel, filepath.FromSlash(name))
			if !filepath.IsLocal(path) || strings.EqualFold(filepath.Base(path), ".git") {
				return fmt.Errorf("invalid workspace path %q", path)
			}
			// A tracked directory may have been replaced by a symlink.
			// Do not follow it when reading its former children.
			for parent := filepath.Dir(path); parent != "."; parent = filepath.Dir(parent) {
				if st, e := os.Lstat(filepath.Join(root, parent)); e == nil && st.Mode()&os.ModeSymlink != 0 {
					return fmt.Errorf("symlink above %q", path)
				}
			}
			src := filepath.Join(root, path)
			info, err := os.Lstat(src)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return err
			}
			if info.IsDir() {
				if _, err := os.Lstat(filepath.Join(src, ".git")); err != nil {
					entries, e := os.ReadDir(src)
					if e == nil && len(entries) == 0 {
						continue
					}
					return fmt.Errorf("cannot inventory nested repository %q: %w", path, err)
				}
				nested = append(nested, path)
				if err := visit(path); err != nil {
					return err
				}
				continue
			}
			var data []byte
			switch {
			case info.Mode().IsRegular():
				data, err = os.ReadFile(src)
			case info.Mode()&os.ModeSymlink != 0:
				var target string
				target, err = os.Readlink(src)
				data = []byte(target)
			default:
				return fmt.Errorf("unsupported workspace file %q", path)
			}
			if err != nil {
				return err
			}
			files[path] = savedFile{info.Mode() & (os.ModeSymlink | 0100), sha256.Sum256(data)}
			if dst != "" {
				target := filepath.Join(dst, path)
				if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
					return err
				}
				if info.Mode().IsRegular() {
					err = os.WriteFile(target, data, 0600|info.Mode()&0100)
				} else {
					err = os.Symlink(string(data), target)
				}
				if err != nil {
					return err
				}
			}
		}
		return nil
	}
	err := visit("")
	return files, nested, err
}

func verifySavedTree(worker, restored string, patch bool) error {
	want, nested, err := savedTree(worker, "")
	if err != nil {
		return err
	}
	if patch && len(nested) > 0 {
		return fmt.Errorf("nested repositories need a bundle")
	}
	got, _, err := savedTree(restored, "")
	if err != nil {
		return err
	}
	if !maps.Equal(want, got) {
		return fmt.Errorf("restored files differ from workspace")
	}
	return nil
}

// Record the boundaries so repeated edits of the same path apply in order.
func writeSavedPatch(worker, base, path string) ([]int64, bool, error) {
	rev := "HEAD"
	if base != "" {
		rev = base + "..HEAD"
	}
	commits, err := saveOutput(worker, "rev-list", "--reverse", "--topo-order", "--parents", rev)
	if err != nil {
		return nil, false, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".reaped-*")
	if err != nil {
		return nil, false, err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	var parts []int64
	write := func(data string) error {
		n, err := tmp.WriteString(data)
		if n > 0 {
			parts = append(parts, int64(n))
		}
		return err
	}
	bundle := false
	for _, line := range strings.Split(commits, "\n") {
		ids := strings.Fields(line)
		if len(ids) == 0 {
			continue
		}
		if len(ids) > 2 {
			bundle = true
			continue
		}
		data, err := saveOutput(worker, "format-patch", "--stdout", "--binary", "--no-cover-letter", "-1", ids[0])
		if err != nil {
			return nil, false, err
		}
		if err := write(data); err != nil {
			return nil, false, err
		}
	}
	data, err := saveOutput(worker, "diff", "--binary", "--ignore-submodules=none", "HEAD")
	if err != nil {
		return nil, false, err
	}
	if err := write(data); err != nil {
		return nil, false, err
	}
	names, err := saveOutput(worker, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, false, err
	}
	for _, name := range strings.Split(names, "\x00") {
		if name == "" {
			continue
		}
		if strings.HasSuffix(name, "/") {
			bundle = true
			continue
		}
		out, err := workspaceGit("-C", worker, "diff", "--no-index", "--binary", "--", os.DevNull, name).Output()
		if err != nil {
			if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
				return nil, false, err
			}
		}
		if err := write(string(out)); err != nil {
			return nil, false, err
		}
	}
	if err := tmp.Sync(); err != nil {
		return nil, false, err
	}
	if err := tmp.Close(); err != nil {
		return nil, false, err
	}
	return parts, bundle, os.Rename(tmp.Name(), path)
}

func restoreSavedPatch(dir, base, path string, parts []int64) error {
	if base != "" {
		if _, err := saveOutput(dir, "checkout", "--detach", base); err != nil {
			return err
		}
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	for _, size := range parts {
		cmd := workspaceGit("-C", dir, "apply", "--allow-empty", "--binary", "-")
		cmd.Stdin = io.LimitReader(file, size)
		if err := cmd.Run(); err != nil {
			return err
		}
	}
	return nil
}

// The index can contain a version that exists in neither HEAD nor the
// checkout. Rebuild it in the local clone, which also has unstaged objects.
func saveIndex(worker, dir, ref string) (string, error) {
	entries, err := saveOutput(worker, "ls-files", "--stage", "-z")
	if err != nil {
		return "", err
	}
	if _, err := saveOutput(dir, "read-tree", "--empty"); err != nil {
		return "", err
	}
	cmd := workspaceGit("-C", dir, "update-index", "-z", "--index-info")
	cmd.Stdin = strings.NewReader(entries)
	if err := cmd.Run(); err != nil {
		return "", err
	}
	tree, err := saveOutput(dir, "write-tree")
	if err != nil {
		return "", err
	}
	id, err := saveOutput(dir, "-c", "user.name=weave", "-c", "user.email=weave@localhost", "commit-tree", strings.TrimSpace(tree), "-m", "Recover staged files")
	if err != nil {
		return "", err
	}
	if _, err := saveOutput(dir, "update-ref", "refs/heads/"+ref, strings.TrimSpace(id)); err != nil {
		return "", err
	}
	_, err = saveOutput(dir, "read-tree", "--empty")
	return tree, err
}

func saveWorkerFiles(worker, base, path string) (string, error) {
	scratch, err := os.MkdirTemp("", "weave-restore-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(scratch)
	clone := func(name string) (string, error) {
		dir := filepath.Join(scratch, name)
		_, err := saveOutput(scratch, "clone", "--quiet", "--local", "--no-hardlinks", "--no-checkout", "--", worker, dir)
		return dir, err
	}
	parts, bundle, patchErr := writeSavedPatch(worker, base, path)
	staged := workspaceGit("-C", worker, "diff", "--cached", "--quiet", "--ignore-submodules=none", "HEAD").Run() != nil
	where := ""
	if patchErr == nil {
		where = "patch " + path
		if !bundle && !staged {
			dir, err := clone("apply")
			if err == nil && restoreSavedPatch(dir, base, path, parts) == nil && verifySavedTree(worker, dir, true) == nil {
				return where, nil
			}
		}
	}
	// The recovery commit has the original tip as parent, preserving all
	// commits including merge resolutions. Flatten nested files for checkout.
	dir, err := clone("snapshot")
	if err != nil {
		return "", err
	}
	var indexTree string
	if staged {
		indexTree, err = saveIndex(worker, dir, "weave-index")
		if err != nil {
			return "", fmt.Errorf("recover staged files: %w", err)
		}
	}
	_, nested, err := savedTree(worker, dir)
	if err != nil {
		return "", err
	}
	for i, rel := range nested {
		sub := filepath.Join(worker, rel)
		// A newly initialized repository can already contain work even
		// though its symbolic HEAD has no commit to fetch.
		if _, err := saveOutput(sub, "rev-parse", "--verify", "HEAD^{commit}"); err != nil {
			if _, e := saveOutput(sub, "symbolic-ref", "-q", "HEAD"); e != nil {
				return "", err
			}
			refs, e := saveOutput(sub, "for-each-ref", "--count=1", "--format=%(objectname)")
			if e != nil || refs != "" {
				return "", err
			}
			continue
		}
		if _, err := saveOutput(dir, "fetch", "--no-tags", "--no-recurse-submodules", "--", sub, fmt.Sprintf("HEAD:refs/heads/nested-%d", i)); err != nil {
			return "", err
		}
	}
	if _, err := saveOutput(dir, "add", "-f", "-A"); err != nil {
		return "", err
	}
	if _, err := saveOutput(dir, "-c", "user.name=weave", "-c", "user.email=weave@localhost", "commit", "--allow-empty", "-qm", "Recover workspace files"); err != nil {
		return "", err
	}
	bundlePath := strings.TrimSuffix(path, ".patch") + ".bundle"
	stage, err := os.MkdirTemp(filepath.Dir(path), ".bundle-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	candidate := filepath.Join(stage, "save.bundle")
	if _, err := saveOutput(dir, "bundle", "create", candidate, "HEAD", "--branches"); err != nil {
		return "", err
	}
	restored := filepath.Join(scratch, "restore")
	if _, err := saveOutput(scratch, "clone", "--quiet", "--", candidate, restored); err != nil {
		return "", err
	}
	head, err := saveOutput(worker, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	parent, err := saveOutput(restored, "rev-parse", "HEAD^")
	if err != nil || parent != head {
		return "", fmt.Errorf("bundle missing worker tip")
	}
	if staged {
		tree, err := saveOutput(restored, "rev-parse", "refs/remotes/origin/weave-index^{tree}")
		if err != nil || tree != indexTree {
			return "", fmt.Errorf("bundle missing staged files")
		}
	}
	if err := verifySavedTree(worker, restored, false); err != nil {
		return "", err
	}
	if err := os.Rename(candidate, bundlePath); err != nil {
		return "", err
	}
	return strings.TrimSpace(where + " bundle " + bundlePath), nil
}
