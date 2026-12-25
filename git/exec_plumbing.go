package git

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/utils/merkletrie"
)

// nativeCatFile implements "git cat-file" plumbing command.
func nativeCatFile(_ context.Context, dir string, args []string) (*ExecResult, error) {
	if len(args) < 2 {
		return nil, ErrUnsupported
	}

	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	if len(args) != 2 {
		return nil, ErrUnsupported
	}
	flag := args[0]
	hashStr := args[1]
	if flag == "-e" {
		return catFileExists(repo, hashStr)
	}

	// A full object id is looked up directly; anything else (HEAD,
	// branch~2, abbreviated ids) resolves as a revision, and rev:path
	// natively. Index forms, cwd-relative paths and unresolvable names
	// are host git's to answer.
	var hash plumbing.Hash
	if len(hashStr) == 40 && plumbing.IsHash(hashStr) {
		hash = plumbing.NewHash(hashStr)
	} else if rev, p, ok := SplitRevPath(hashStr); ok {
		rp, rerr := ResolveRevPath(repo, rev, p)
		if errors.Is(rerr, ErrPathNotInRev) {
			return &ExecResult{Stderr: "fatal: " + strings.TrimPrefix(rerr.Error(), ErrPathNotInRev.Error()+": ") + "\n", ExitCode: 128}, nil
		}
		if rerr != nil {
			return nil, ErrUnsupported
		}
		hash = rp.Hash
	} else if h, rerr := repo.ResolveRevision(plumbing.Revision(hashStr)); rerr == nil {
		hash = *h
	} else {
		return nil, ErrUnsupported
	}

	obj, err := repo.Object(plumbing.AnyObject, hash)
	if err != nil {
		return &ExecResult{
			Stderr:   fmt.Sprintf("fatal: Not a valid object name %s\n", hashStr),
			ExitCode: 128,
		}, nil
	}

	switch flag {
	case "-t":
		return &ExecResult{Stdout: obj.Type().String() + "\n"}, nil

	case "-s":
		// Get encoded object to read size
		eo, err := repo.Storer.EncodedObject(plumbing.AnyObject, hash)
		if err != nil {
			return nil, ErrUnsupported
		}
		return &ExecResult{Stdout: fmt.Sprintf("%d\n", eo.Size())}, nil

	case "-p":
		switch o := obj.(type) {
		case *object.Commit, *object.Tag:
			eo, err := repo.Storer.EncodedObject(plumbing.AnyObject, hash)
			if err != nil {
				return nil, ErrUnsupported
			}
			r, err := eo.Reader()
			if err != nil {
				return nil, ErrUnsupported
			}
			defer r.Close()
			raw, err := io.ReadAll(r)
			if err != nil {
				return nil, ErrUnsupported
			}
			return &ExecResult{Stdout: string(raw)}, nil

		case *object.Tree:
			var b strings.Builder
			for _, entry := range o.Entries {
				mode := fmt.Sprintf("%06o", entry.Mode)
				entryType := "blob"
				switch entry.Mode {
				case 0o040000:
					entryType = "tree"
				case 0o160000:
					entryType = "commit"
				}
				b.WriteString(fmt.Sprintf("%s %s %s\t%s\n", mode, entryType, entry.Hash.String(), entry.Name))
			}
			return &ExecResult{Stdout: b.String()}, nil

		case *object.Blob:
			reader, err := o.Reader()
			if err != nil {
				return nil, ErrUnsupported
			}
			defer reader.Close()
			content, err := io.ReadAll(reader)
			if err != nil {
				return nil, ErrUnsupported
			}
			return &ExecResult{Stdout: string(content)}, nil

		default:
			return nil, ErrUnsupported
		}

	default:
		return nil, ErrUnsupported
	}
}

// nativeHashObject implements "git hash-object".
func nativeHashObject(_ context.Context, dir string, args []string) (*ExecResult, error) {
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	write := false
	useStdin := false
	var filePath string

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-w":
			write = true
		case "--stdin":
			useStdin = true
		default:
			if strings.HasPrefix(args[i], "-") {
				return nil, ErrUnsupported
			}
			filePath = args[i]
		}
	}

	var content []byte
	if useStdin {
		// Read from stdin — in our context, we can't actually read stdin
		// Return ErrUnsupported for stdin mode
		return nil, ErrUnsupported
	} else if filePath != "" {
		if !filepath.IsAbs(filePath) {
			filePath = filepath.Join(dir, filePath)
		}
		var err error
		content, err = os.ReadFile(filePath)
		if err != nil {
			return &ExecResult{
				Stderr:   fmt.Sprintf("fatal: could not read '%s'\n", filePath),
				ExitCode: 128,
			}, nil
		}
		if wt, err := repo.Worktree(); err == nil {
			root := wt.Filesystem.Root()
			if rel, err := filepath.Rel(dir, filePath); err == nil {
				if name := relToRepoRoot(root, dir, rel); filepath.IsLocal(name) {
					content = newEOLFilter(repo, root).toGit(filepath.ToSlash(name), content, plumbing.ZeroHash)
				}
			}
		}
	} else {
		return nil, ErrUnsupported
	}

	// Create blob object
	eo := repo.Storer.NewEncodedObject()
	eo.SetType(plumbing.BlobObject)
	eo.SetSize(int64(len(content)))

	writer, err := eo.Writer()
	if err != nil {
		return nil, ErrUnsupported
	}
	if _, err := writer.Write(content); err != nil {
		writer.Close()
		return nil, ErrUnsupported
	}
	writer.Close()

	if write {
		hash, err := repo.Storer.SetEncodedObject(eo)
		if err != nil {
			return nil, ErrUnsupported
		}
		return &ExecResult{Stdout: hash.String() + "\n"}, nil
	}

	// Just compute hash without storing
	hash, err := repo.Storer.SetEncodedObject(eo)
	if err != nil {
		return nil, ErrUnsupported
	}
	return &ExecResult{Stdout: hash.String() + "\n"}, nil
}

// nativeReadTree implements "git read-tree <tree-ish>".
func nativeReadTree(_ context.Context, dir string, args []string) (*ExecResult, error) {
	if len(args) == 0 {
		return nil, ErrUnsupported
	}

	// Reject merge modes and complex flags
	for _, arg := range args {
		if arg == "-m" || arg == "--merge" || arg == "-u" || strings.HasPrefix(arg, "--prefix") {
			return nil, ErrUnsupported
		}
	}

	treeish := args[len(args)-1]
	if strings.HasPrefix(treeish, "-") {
		return nil, ErrUnsupported
	}

	// go-git doesn't expose a direct read-tree index manipulation.
	// Fall through for now.
	_ = treeish
	return nil, ErrUnsupported
}

// nativeWriteTree implements "git write-tree".
func nativeWriteTree(_ context.Context, dir string, args []string) (*ExecResult, error) {
	// Reject flags
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
			return nil, ErrUnsupported
		}
	}

	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	// Get the current index
	idx, err := repo.Storer.Index()
	if err != nil {
		return nil, ErrUnsupported
	}

	// Build tree from index entries
	entries := make([]object.TreeEntry, 0, len(idx.Entries))
	for _, entry := range idx.Entries {
		// Only include top-level entries (simple case)
		if strings.Contains(entry.Name, "/") {
			// Nested paths require building subtrees — complex
			return nil, ErrUnsupported
		}
		entries = append(entries, object.TreeEntry{
			Name: entry.Name,
			Mode: entry.Mode,
			Hash: entry.Hash,
		})
	}

	tree := &object.Tree{Entries: entries}
	eo := repo.Storer.NewEncodedObject()
	if err := tree.Encode(eo); err != nil {
		return nil, ErrUnsupported
	}

	hash, err := repo.Storer.SetEncodedObject(eo)
	if err != nil {
		return nil, ErrUnsupported
	}

	return &ExecResult{Stdout: hash.String() + "\n"}, nil
}

// nativeCommitTree implements "git commit-tree <tree> -p <parent> -m <message>".
func nativeCommitTree(_ context.Context, dir string, args []string) (*ExecResult, error) {
	if len(args) == 0 {
		return nil, ErrUnsupported
	}

	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	var treeHash string
	var parents []plumbing.Hash
	var message string

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-p":
			if i+1 >= len(args) {
				return nil, ErrUnsupported
			}
			i++
			parents = append(parents, plumbing.NewHash(args[i]))
		case "-m":
			if i+1 >= len(args) {
				return nil, ErrUnsupported
			}
			i++
			message = args[i]
		default:
			if strings.HasPrefix(args[i], "-") {
				return nil, ErrUnsupported
			}
			if treeHash == "" {
				treeHash = args[i]
			} else {
				return nil, ErrUnsupported
			}
		}
	}

	if treeHash == "" || message == "" {
		return nil, ErrUnsupported
	}

	// Get author info from config
	cfg, err := repo.ConfigScoped(0) // SystemScope
	if err != nil {
		cfg, _ = repo.Config()
	}
	authorName := "Unknown"
	authorEmail := "unknown@example.com"
	if cfg != nil && cfg.User.Name != "" {
		authorName = cfg.User.Name
		authorEmail = cfg.User.Email
	}

	now := time.Now()
	commit := &object.Commit{
		TreeHash:     plumbing.NewHash(treeHash),
		ParentHashes: parents,
		Author: object.Signature{
			Name:  authorName,
			Email: authorEmail,
			When:  now,
		},
		Committer: object.Signature{
			Name:  authorName,
			Email: authorEmail,
			When:  now,
		},
		Message: message,
	}

	eo := repo.Storer.NewEncodedObject()
	if err := commit.Encode(eo); err != nil {
		return nil, ErrUnsupported
	}

	hash, err := repo.Storer.SetEncodedObject(eo)
	if err != nil {
		return nil, ErrUnsupported
	}

	return &ExecResult{Stdout: hash.String() + "\n"}, nil
}

// nativeSymbolicRef implements "git symbolic-ref".
func nativeSymbolicRef(_ context.Context, dir string, args []string) (*ExecResult, error) {
	if len(args) == 0 {
		return nil, ErrUnsupported
	}

	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	// Filter out -q/--quiet
	var positional []string
	quiet := false
	for _, arg := range args {
		if arg == "-q" || arg == "--quiet" {
			quiet = true
			continue
		}
		if strings.HasPrefix(arg, "-") {
			return nil, ErrUnsupported
		}
		positional = append(positional, arg)
	}

	if len(positional) == 0 {
		return nil, ErrUnsupported
	}

	refName := positional[0]

	if len(positional) == 1 {
		// Read mode: print what the symbolic ref points to
		ref, err := repo.Storer.Reference(plumbing.ReferenceName(refName))
		if err != nil {
			return notSymbolicRef(refName, quiet), nil
		}
		if ref.Type() != plumbing.SymbolicReference {
			return notSymbolicRef(refName, quiet), nil
		}
		return &ExecResult{Stdout: string(ref.Target()) + "\n"}, nil
	}

	if len(positional) == 2 {
		// Write mode: set symbolic ref
		target := positional[1]
		ref := plumbing.NewSymbolicReference(
			plumbing.ReferenceName(refName),
			plumbing.ReferenceName(target),
		)
		if err := repo.Storer.SetReference(ref); err != nil {
			return nil, ErrUnsupported
		}
		return &ExecResult{Stdout: ""}, nil
	}

	return nil, ErrUnsupported
}

// nativeUpdateRef implements "git update-ref".
func nativeUpdateRef(_ context.Context, dir string, args []string) (*ExecResult, error) {
	if len(args) == 0 {
		return nil, ErrUnsupported
	}

	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	deleteMode := false
	var positional []string
	for _, arg := range args {
		if arg == "-d" {
			deleteMode = true
		} else if strings.HasPrefix(arg, "-") {
			return nil, ErrUnsupported
		} else {
			positional = append(positional, arg)
		}
	}

	if deleteMode {
		if len(positional) < 1 {
			return nil, ErrUnsupported
		}
		refName := plumbing.ReferenceName(positional[0])
		if err := repo.Storer.RemoveReference(refName); err != nil {
			return &ExecResult{
				Stderr:   fmt.Sprintf("error: could not delete reference %s\n", refName),
				ExitCode: 1,
			}, nil
		}
		return &ExecResult{Stdout: ""}, nil
	}

	if len(positional) < 2 {
		return nil, ErrUnsupported
	}

	refName := plumbing.ReferenceName(positional[0])
	hash := plumbing.NewHash(positional[1])

	ref := plumbing.NewHashReference(refName, hash)
	if err := repo.Storer.SetReference(ref); err != nil {
		return nil, ErrUnsupported
	}

	return &ExecResult{Stdout: ""}, nil
}

// nativeDiffTree implements "git diff-tree <tree1> <tree2>".
func nativeDiffTree(_ context.Context, dir string, args []string) (*ExecResult, error) {
	if len(args) < 2 {
		return nil, ErrUnsupported
	}

	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	// Filter out flags
	var hashes []string
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
			// Accept -r (recursive, default behavior) but reject others
			if arg != "-r" {
				return nil, ErrUnsupported
			}
			continue
		}
		hashes = append(hashes, arg)
	}

	if len(hashes) < 2 {
		return nil, ErrUnsupported
	}

	// Resolve tree-ish references
	hash1, err := repo.ResolveRevision(plumbing.Revision(hashes[0]))
	if err != nil {
		return nil, ErrUnsupported
	}
	hash2, err := repo.ResolveRevision(plumbing.Revision(hashes[1]))
	if err != nil {
		return nil, ErrUnsupported
	}

	// Get trees — could be commit (get tree from commit) or tree directly
	tree1, err := resolveTree(repo, *hash1)
	if err != nil {
		return nil, ErrUnsupported
	}
	tree2, err := resolveTree(repo, *hash2)
	if err != nil {
		return nil, ErrUnsupported
	}

	changes, err := tree1.Diff(tree2)
	if err != nil {
		return nil, ErrUnsupported
	}

	var b strings.Builder
	for _, change := range changes {
		action, err := change.Action()
		if err != nil {
			continue
		}
		var status string
		switch action {
		case merkletrie.Insert:
			status = "A"
		case merkletrie.Delete:
			status = "D"
		case merkletrie.Modify:
			status = "M"
		default:
			status = "?"
		}
		name := change.To.Name
		if name == "" {
			name = change.From.Name
		}
		b.WriteString(fmt.Sprintf("%s\t%s\n", status, name))
	}

	return &ExecResult{Stdout: b.String()}, nil
}

// nativeLsTree implements "git ls-tree [options] <tree-ish> [--] [<path>...]".
func nativeLsTree(_ context.Context, dir string, args []string) (*ExecResult, error) {
	if len(args) == 0 {
		return nil, ErrUnsupported
	}

	recursive, onlyTrees, showTrees := false, false, false
	nameOnly, objectOnly, longFmt, nulTerm := false, false, false, false
	fullName, fullTree := false, false
	dashDash := false
	var treeish string
	hasTreeish := false
	var rawPaths []string

	for _, arg := range args {
		if !dashDash {
			switch arg {
			case "--":
				dashDash = true
				continue
			case "-r":
				recursive = true
				continue
			case "-d":
				onlyTrees = true
				continue
			case "-t":
				showTrees = true
				continue
			case "-l", "--long":
				longFmt = true
				continue
			case "-z":
				nulTerm = true
				continue
			case "--name-only", "--name-status":
				nameOnly = true
				continue
			case "--object-only":
				objectOnly = true
				continue
			case "--full-name":
				fullName = true
				continue
			case "--full-tree":
				fullTree = true
				fullName = true
				continue
			}
			if strings.HasPrefix(arg, "--") {
				return nil, ErrUnsupported
			}
			if strings.HasPrefix(arg, "-") {
				if len(arg) == 1 {
					return nil, ErrUnsupported
				}
				for i := 1; i < len(arg); i++ {
					switch arg[i] {
					case 'r':
						recursive = true
					case 'd':
						onlyTrees = true
					case 't':
						showTrees = true
					case 'l':
						longFmt = true
					case 'z':
						nulTerm = true
					default:
						return nil, ErrUnsupported
					}
				}
				continue
			}
		}
		if !hasTreeish {
			if arg == "" {
				return nil, ErrUnsupported
			}
			treeish = arg
			hasTreeish = true
			continue
		}
		if arg == "" || strings.ContainsAny(arg, "*?[:") {
			return nil, ErrUnsupported
		}
		rawPaths = append(rawPaths, arg)
	}

	if !hasTreeish {
		return nil, ErrUnsupported
	}
	fmtModes := 0
	for _, on := range []bool{nameOnly, objectOnly, longFmt} {
		if on {
			fmtModes++
		}
	}
	if fmtModes > 1 {
		return nil, ErrUnsupported
	}
	if onlyTrees {
		showTrees = true
	}

	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	cwdPrefix := ""
	var worktreeRoot, absDir string
	if wt, wtErr := repo.Worktree(); wtErr == nil && wt != nil && wt.Filesystem != nil {
		worktreeRoot = evalSymlinksPartial(wt.Filesystem.Root())
		absDir = evalSymlinksPartial(dir)
		if !fullTree {
			relDir, relErr := filepath.Rel(worktreeRoot, absDir)
			if relErr != nil || relDir == ".." || strings.HasPrefix(relDir, ".."+string(filepath.Separator)) {
				return nil, ErrUnsupported
			}
			if relDir != "." && relDir != "" {
				cwdPrefix = filepath.ToSlash(relDir)
			}
		}
	}

	type treePathSpec struct {
		prefix        string
		trailingSlash bool
	}
	var specs []treePathSpec
	if len(rawPaths) > 0 {
		specs = make([]treePathSpec, 0, len(rawPaths))
		for _, raw := range rawPaths {
			if worktreeRoot != "" && !fullTree {
				prefix, dirOnly, ok := resolveWorktreePathSpec(worktreeRoot, absDir, raw)
				if !ok {
					return nil, ErrUnsupported
				}
				specs = append(specs, treePathSpec{prefix: prefix, trailingSlash: dirOnly})
			} else {
				slashed := filepath.ToSlash(raw)
				trailing := slashed == "." || slashed == ".." ||
					strings.HasSuffix(slashed, "/") ||
					strings.HasSuffix(slashed, "/.") ||
					strings.HasSuffix(slashed, "/..")
				clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(raw)))
				if clean == ".." || strings.HasPrefix(clean, "../") || filepath.IsAbs(raw) {
					return nil, ErrUnsupported
				}
				if clean == "." {
					clean = ""
				}
				specs = append(specs, treePathSpec{prefix: clean, trailingSlash: trailing})
			}
		}
	} else if cwdPrefix != "" {
		specs = []treePathSpec{{prefix: cwdPrefix, trailingSlash: true}}
	}

	hash, res, err := resolveLsTreeObject(repo, treeish)
	if err != nil {
		return nil, err
	}
	if res != nil {
		return res, nil
	}

	tree, notTree, err := peelTreeObject(repo, hash)
	if err != nil {
		return &ExecResult{
			Stderr:   fmt.Sprintf("fatal: Not a valid object name %s\n", treeish),
			ExitCode: 128,
		}, nil
	}
	if notTree {
		return &ExecResult{
			Stderr:   "fatal: not a tree object\n",
			ExitCode: 128,
		}, nil
	}

	var b strings.Builder
	emit := func(fullPath string, entry object.TreeEntry) error {
		isTree := entry.Mode == 0o040000
		entryType := "blob"
		switch entry.Mode {
		case 0o040000:
			entryType = "tree"
		case 0o160000:
			entryType = "commit"
		}
		disp := fullPath
		if !fullName && cwdPrefix != "" {
			if rel, rerr := filepath.Rel(filepath.FromSlash(cwdPrefix), filepath.FromSlash(fullPath)); rerr == nil {
				disp = filepath.ToSlash(rel)
				if isTree && (disp == "." || disp == ".." || strings.HasSuffix(disp, "/..")) {
					disp += "/"
				}
			}
		}
		term := "\n"
		formattedName := disp
		if nulTerm {
			term = "\x00"
		} else {
			formattedName = quotePath(disp, false)
		}
		switch {
		case nameOnly:
			b.WriteString(formattedName)
			b.WriteString(term)
		case objectOnly:
			b.WriteString(entry.Hash.String())
			b.WriteString(term)
		case longFmt:
			sizeStr := "-"
			if entryType == "blob" {
				eo, eoErr := repo.Storer.EncodedObject(plumbing.BlobObject, entry.Hash)
				if eoErr != nil {
					return ErrUnsupported
				}
				sizeStr = fmt.Sprintf("%d", eo.Size())
			}
			fmt.Fprintf(&b, "%06o %s %s %7s\t%s%s", entry.Mode, entryType, entry.Hash.String(), sizeStr, formattedName, term)
		default:
			fmt.Fprintf(&b, "%06o %s %s\t%s%s", entry.Mode, entryType, entry.Hash.String(), formattedName, term)
		}
		return nil
	}

	// evaluate decides whether to emit fullPath and whether to descend into it
	// (when fullPath is a 040000 tree) across all pathspecs, deduplicating
	// naturally. Host git treats 160000 gitlink commits as directory-like for
	// -d and trailing-slash matching, without descending into them.
	evaluate := func(fullPath string, isTree, isGitlink bool) (shouldEmit, shouldDescend bool) {
		keepLeaf := !onlyTrees || isGitlink
		if len(specs) == 0 {
			if recursive {
				if isTree {
					return showTrees, true
				}
				return keepLeaf, false
			}
			if isTree {
				return true, false
			}
			return keepLeaf, false
		}
		for _, s := range specs {
			if s.prefix == "" {
				if recursive {
					if isTree {
						shouldEmit = shouldEmit || showTrees
						shouldDescend = true
					} else if keepLeaf {
						shouldEmit = true
					}
				} else if pathDir(fullPath) == "" {
					if isTree || keepLeaf {
						shouldEmit = true
					}
				}
				continue
			}
			switch {
			case isTree && strings.HasPrefix(s.prefix, fullPath+"/"):
				// Strict ancestor directory of the requested path: descend to reach it.
				shouldDescend = true
			case fullPath == s.prefix:
				if !isTree {
					if (!s.trailingSlash || isGitlink) && keepLeaf {
						shouldEmit = true
					}
				} else if recursive {
					if showTrees {
						shouldEmit = true
					}
					shouldDescend = true
				} else if s.trailingSlash {
					// e.g. `ls-tree HEAD sub/` lists direct children of sub, not sub itself.
					shouldDescend = true
				} else {
					shouldEmit = true
				}
			case strings.HasPrefix(fullPath, s.prefix+"/"):
				if recursive {
					if isTree {
						if showTrees {
							shouldEmit = true
						}
						shouldDescend = true
					} else if keepLeaf {
						shouldEmit = true
					}
				} else if s.trailingSlash && pathDir(fullPath) == s.prefix {
					if isTree || keepLeaf {
						shouldEmit = true
					}
				}
			}
		}
		return shouldEmit, shouldDescend
	}

	var walk func(t *object.Tree, prefix string) error
	walk = func(t *object.Tree, prefix string) error {
		for _, entry := range t.Entries {
			fullPath := entry.Name
			if prefix != "" {
				fullPath = prefix + "/" + entry.Name
			}
			isTree := entry.Mode == 0o040000
			isGitlink := entry.Mode == 0o160000
			shouldEmit, shouldDescend := evaluate(fullPath, isTree, isGitlink)
			if shouldEmit {
				if err := emit(fullPath, entry); err != nil {
					return err
				}
			}
			if isTree && shouldDescend {
				subTree, subErr := repo.TreeObject(entry.Hash)
				if subErr != nil {
					return ErrUnsupported
				}
				if err := walk(subTree, fullPath); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(tree, ""); err != nil {
		return nil, err
	}

	return &ExecResult{Stdout: b.String()}, nil
}

func resolveLsTreeObject(repo *gogit.Repository, treeish string) (plumbing.Hash, *ExecResult, error) {
	if strings.Contains(treeish, "@{") || strings.Contains(treeish, "^{") {
		return plumbing.ZeroHash, nil, ErrUnsupported
	}
	if len(treeish) == 40 && plumbing.IsHash(treeish) {
		return plumbing.NewHash(treeish), nil, nil
	}
	if rev, p, ok := SplitRevPath(treeish); ok {
		if strings.Contains(rev, "@{") || strings.Contains(rev, "^{") {
			return plumbing.ZeroHash, nil, ErrUnsupported
		}
		rp, err := ResolveRevPath(repo, rev, p)
		if errors.Is(err, ErrRevPathForm) {
			return plumbing.ZeroHash, nil, ErrUnsupported
		}
		if err != nil {
			return plumbing.ZeroHash, &ExecResult{
				Stderr:   fmt.Sprintf("fatal: Not a valid object name %s\n", treeish),
				ExitCode: 128,
			}, nil
		}
		return rp.Hash, nil, nil
	}
	if h, err := repo.ResolveRevision(plumbing.Revision(treeish)); err == nil {
		return *h, nil, nil
	}
	if len(treeish) >= 4 && len(treeish) < 40 && isLowerHex(treeish) {
		if abbr, err := newAbbreviator(repo); err == nil {
			var match plumbing.Hash
			matches := 0
			for _, id := range abbr.ids {
				if strings.HasPrefix(id.String(), treeish) {
					match = id
					matches++
					if matches > 1 {
						break
					}
				}
			}
			if matches == 1 {
				return match, nil, nil
			}
			if matches > 1 {
				return plumbing.ZeroHash, nil, ErrUnsupported
			}
		}
	}
	return plumbing.ZeroHash, &ExecResult{
		Stderr:   fmt.Sprintf("fatal: Not a valid object name %s\n", treeish),
		ExitCode: 128,
	}, nil
}

func isLowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return len(s) > 0
}

func peelTreeObject(repo *gogit.Repository, hash plumbing.Hash) (tree *object.Tree, notTree bool, err error) {
	h := hash
	for i := 0; i < 16; i++ {
		obj, oerr := repo.Object(plumbing.AnyObject, h)
		if oerr != nil {
			return nil, false, oerr
		}
		switch o := obj.(type) {
		case *object.Tag:
			h = o.Target
		case *object.Commit:
			t, terr := o.Tree()
			return t, false, terr
		case *object.Tree:
			return o, false, nil
		default:
			return nil, true, nil
		}
	}
	return nil, false, fmt.Errorf("tag chain too deep")
}

// nativeShowRef implements "git show-ref".
func nativeShowRef(_ context.Context, dir string, args []string) (*ExecResult, error) {
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	headsOnly := false
	tagsOnly := false
	verify, quiet := false, false
	var names []string
	for i, arg := range args {
		switch {
		case arg == "--":
			names = append(names, args[i+1:]...)
		case arg == "--heads":
			headsOnly = true
		case arg == "--tags":
			tagsOnly = true
		case arg == "--verify":
			verify = true
		case arg == "-q" || arg == "--quiet":
			quiet = true
		case strings.HasPrefix(arg, "-"):
			return nil, ErrUnsupported
		default:
			names = append(names, arg)
		}
		if arg == "--" {
			break
		}
	}
	if verify {
		if headsOnly || tagsOnly {
			return nil, ErrUnsupported
		}
		return showRefVerify(repo, names, quiet)
	}
	// Pattern matching (show-ref PATTERN...) and a quiet listing are not
	// modelled; they stay host git's.
	if len(names) > 0 || quiet {
		return nil, ErrUnsupported
	}

	refs, err := repo.References()
	if err != nil {
		return nil, ErrUnsupported
	}

	var b strings.Builder
	err = refs.ForEach(func(ref *plumbing.Reference) error {
		if ref.Type() == plumbing.SymbolicReference {
			return nil
		}
		name := ref.Name()

		if headsOnly && !name.IsBranch() {
			return nil
		}
		if tagsOnly && !name.IsTag() {
			return nil
		}
		// Skip HEAD
		if name == plumbing.HEAD {
			return nil
		}

		b.WriteString(fmt.Sprintf("%s %s\n", ref.Hash().String(), string(name)))
		return nil
	})
	if err != nil {
		return nil, ErrUnsupported
	}

	return &ExecResult{Stdout: b.String()}, nil
}

// catFileExists is `cat-file -e OBJECT`: exit 0 when the object exists,
// 1 (silent) when a well-formed object id names no object, and 128 with a
// diagnostic when the name does not resolve. OBJECT may be a full id, a
// revision, REV:PATH, or one of those peeled with ^{commit}, ^{tree} or ^{}.
func catFileExists(repo *gogit.Repository, spec string) (*ExecResult, error) {
	base, peel := spec, ""
	if i := strings.LastIndex(spec, "^{"); i > 0 && strings.HasSuffix(spec, "}") && !strings.Contains(spec[i:], ":") {
		base, peel = spec[:i], spec[i+2:len(spec)-1]
	}
	switch peel {
	case "", "commit", "tree":
	default:
		return nil, ErrUnsupported
	}
	var hash plumbing.Hash
	if len(base) == 40 && plumbing.IsHash(base) {
		hash = plumbing.NewHash(base)
		if _, err := repo.Storer.EncodedObject(plumbing.AnyObject, hash); err != nil {
			if errors.Is(err, plumbing.ErrObjectNotFound) {
				if peel != "" { // peeling needs the object: a name error
					return &ExecResult{Stderr: fmt.Sprintf("fatal: Not a valid object name %s\n", spec), ExitCode: 128}, nil
				}
				return &ExecResult{ExitCode: 1}, nil
			}
			return nil, ErrUnsupported
		}
	} else if rev, p, ok := SplitRevPath(base); ok {
		if peel != "" {
			return nil, ErrUnsupported
		}
		rp, err := ResolveRevPath(repo, rev, p)
		if errors.Is(err, ErrPathNotInRev) {
			return &ExecResult{Stderr: "fatal: " + strings.TrimPrefix(err.Error(), ErrPathNotInRev.Error()+": ") + "\n", ExitCode: 128}, nil
		}
		if err != nil {
			return nil, ErrUnsupported
		}
		hash = rp.Hash
	} else if h, err := repo.ResolveRevision(plumbing.Revision(base)); err == nil {
		hash = *h
	} else {
		return nil, ErrUnsupported
	}
	if peel == "" {
		return &ExecResult{}, nil
	}
	// Peel tags (bounded), then a commit to its tree when ^{tree} is asked.
	for i := 0; i < 16; i++ {
		obj, err := repo.Object(plumbing.AnyObject, hash)
		if err != nil {
			return nil, ErrUnsupported
		}
		switch o := obj.(type) {
		case *object.Tag:
			hash = o.Target
			continue
		case *object.Commit:
			return &ExecResult{}, nil // a commit is both ^{commit} and has a ^{tree}
		case *object.Tree:
			if peel == "tree" {
				return &ExecResult{}, nil
			}
		}
		// A tree or blob asked as ^{commit}, or a blob as ^{tree}.
		return nil, ErrUnsupported
	}
	return nil, ErrUnsupported
}

// showRefVerify is `show-ref --verify [--quiet] REF...`: each REF must be
// HEAD or a full refname that exists. Host git prints "<oid> <ref>" per
// ref, stops at the first one that is not valid with
// "fatal: '<ref>' - not a valid ref" (128), and under --quiet prints
// nothing and exits 1 instead.
func showRefVerify(repo *gogit.Repository, names []string, quiet bool) (*ExecResult, error) {
	if len(names) == 0 {
		return &ExecResult{Stderr: "fatal: --verify requires a reference\n", ExitCode: 128}, nil
	}
	var b strings.Builder
	for _, name := range names {
		var ref *plumbing.Reference
		var err error
		if name == "HEAD" || strings.HasPrefix(name, "refs/") {
			ref, err = repo.Reference(plumbing.ReferenceName(name), true)
		} else {
			err = plumbing.ErrReferenceNotFound
		}
		if errors.Is(err, plumbing.ErrReferenceNotFound) {
			if quiet {
				return &ExecResult{ExitCode: 1}, nil
			}
			return &ExecResult{Stdout: b.String(), Stderr: fmt.Sprintf("fatal: '%s' - not a valid ref\n", name), ExitCode: 128}, nil
		}
		if err != nil {
			return nil, ErrUnsupported
		}
		if !quiet {
			fmt.Fprintf(&b, "%s %s\n", ref.Hash(), name)
		}
	}
	return &ExecResult{Stdout: b.String()}, nil
}

// resolveTree resolves a hash to a tree object. If the hash points to a commit,
// it returns the commit's tree.
func resolveTree(repo *gogit.Repository, hash plumbing.Hash) (*object.Tree, error) {
	obj, err := repo.Object(plumbing.AnyObject, hash)
	if err != nil {
		return nil, err
	}

	switch o := obj.(type) {
	case *object.Tree:
		return o, nil
	case *object.Commit:
		return o.Tree()
	default:
		return nil, fmt.Errorf("object %s is not a tree or commit", hash)
	}
}

// notSymbolicRef is host git's answer for a ref that is not symbolic:
// fatal (128), or a silent 1 under -q.
func notSymbolicRef(refName string, quiet bool) *ExecResult {
	if quiet {
		return &ExecResult{ExitCode: 1}
	}
	return &ExecResult{Stderr: fmt.Sprintf("fatal: ref %s is not a symbolic ref\n", refName), ExitCode: 128}
}
