package git

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
)

func porcelainV2(repo *gogit.Repository, wt *gogit.Worktree, ps *porcelainState, others, ignored []string, prefix string, branch, nul bool) (*ExecResult, error) {
	base, err := headEntries(repo)
	if err != nil {
		return nil, err
	}
	var out strings.Builder
	end := "\n"
	if nul {
		end = "\x00"
	}
	if branch {
		ref, err := repo.Reference(plumbing.HEAD, false)
		if err != nil {
			return nil, err
		}
		label := "(detached)"
		if ref.Type() == plumbing.SymbolicReference {
			label = ref.Target().Short()
		}
		oid := "(initial)"
		if tip, err := repo.Head(); err == nil {
			oid = tip.Hash().String()
		}
		fmt.Fprintf(&out, "# branch.oid %s%s# branch.head %s%s", oid, end, label, end)
		cfg, err := repo.Config()
		if err != nil {
			return nil, err
		}
		if bc := cfg.Branches[label]; bc != nil && bc.Merge != "" {
			return nil, ErrUnsupported
		}
	}
	display := func(name string) string {
		if nul {
			return name
		}
		if prefix != "." {
			if rel, err := filepath.Rel(filepath.FromSlash(prefix), filepath.FromSlash(name)); err == nil {
				if strings.HasSuffix(name, "/") {
					rel += "/"
				}
				name = filepath.ToSlash(rel)
			}
		}
		return quotePath(name, false)
	}
	entries := map[string][4]*index.Entry{}
	for _, e := range ps.idx.Entries {
		stages := entries[e.Name]
		if e.Stage > 3 || e.Mode == filemode.Submodule && ps.tracked[e.Name] != [2]byte{} {
			return nil, ErrUnsupported
		}
		stages[e.Stage] = e
		entries[e.Name] = stages
	}
	root := wt.Filesystem.Root()
	fileMode := coreFileMode(repo)
	var conflicts strings.Builder
	for _, name := range ps.sortedTracked() {
		xy := ps.tracked[name]
		for i, flag := range xy {
			if flag == ' ' {
				xy[i] = '.'
			}
		}
		stages := entries[name]
		entry := stages[0]
		var mode filemode.FileMode
		if (entry != nil || stages != [4]*index.Entry{}) && xy[1] != 'D' && symlinkedParent(root, name) == "" {
			if fi, err := os.Lstat(filepath.Join(root, name)); err == nil {
				switch {
				case fi.Mode()&os.ModeSymlink != 0:
					mode = filemode.Symlink
				case fi.Mode().IsRegular():
					mode = filemode.Regular
					if fileMode && fi.Mode().Perm()&0o100 != 0 || !fileMode && entry != nil && entry.Mode == filemode.Executable {
						mode = filemode.Executable
					}
				}
			} else if !os.IsNotExist(err) {
				return nil, err
			}
		}
		if stages[1] != nil || stages[2] != nil || stages[3] != nil {
			var modes [3]filemode.FileMode
			var hashes [3]plumbing.Hash
			for i, stage := range stages[1:] {
				if stage != nil {
					modes[i], hashes[i] = canonicalEntryMode(stage.Mode), stage.Hash
				}
			}
			fmt.Fprintf(&conflicts, "u %c%c N... %06o %06o %06o %06o %s %s %s %s%s", xy[0], xy[1], modes[0], modes[1], modes[2], mode, hashes[0], hashes[1], hashes[2], display(name), end)
			continue
		}
		old := base[name]
		var indexed filemode.FileMode
		var hash plumbing.Hash
		if entry != nil && !entry.IntentToAdd {
			indexed, hash = canonicalEntryMode(entry.Mode), entry.Hash
		}
		fmt.Fprintf(&out, "1 %c%c N... %06o %06o %06o %s %s %s%s", xy[0], xy[1], canonicalEntryMode(old.Mode), indexed, mode, old.Hash, hash, display(name), end)
	}
	out.WriteString(conflicts.String())
	for _, name := range others {
		fmt.Fprintf(&out, "? %s%s", display(name), end)
	}
	for _, name := range ignored {
		fmt.Fprintf(&out, "! %s%s", display(name), end)
	}
	return &ExecResult{Stdout: out.String()}, nil
}
