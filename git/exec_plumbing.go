package git

import (
	"context"
	"errors"
	"fmt"
	"github.com/go-git/go-git/v5/storage/filesystem"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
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

	if _, name, ok := SplitRevPath(hashStr); ok && (strings.HasPrefix(name, "./") || strings.HasPrefix(name, "../")) {
		return nil, ErrUnsupported
	}
	hash, err := resolveReadObject(repo, dir, hashStr)
	if errors.Is(err, ErrPathNotInRev) {
		return &ExecResult{Stderr: "fatal: " + strings.TrimPrefix(err.Error(), ErrPathNotInRev.Error()+": ") + "\n", ExitCode: 128}, nil
	}
	if errors.Is(err, ErrUnsupported) {
		return nil, err
	}
	if err != nil {
		return &ExecResult{Stderr: fmt.Sprintf("fatal: Not a valid object name %s\n", hashStr), ExitCode: 128}, nil
	}

	obj, err := repo.Object(plumbing.AnyObject, hash)
	if err != nil {
		return &ExecResult{
			Stderr:   fmt.Sprintf("fatal: Not a valid object name %s\n", hashStr),
			ExitCode: 128,
		}, nil
	}

	switch flag {
	case "blob":
		blob, ok := obj.(*object.Blob)
		if !ok {
			return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: git cat-file %s: bad file\n", hashStr)}, nil
		}
		reader, err := blob.Reader()
		if err != nil {
			return nil, err
		}
		defer reader.Close()
		data, err := io.ReadAll(reader)
		if err != nil {
			return nil, err
		}
		return &ExecResult{Stdout: string(data)}, nil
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
func nativeHashObject(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	if value, ok, e := ConfigGetWithContext(ctx, dir, "core.bigfilethreshold"); e != nil {
		return nil, e
	} else if ok && strings.HasPrefix(strings.TrimSpace(value), "-") {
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
			if useStdin {
				return nil, ErrUnsupported
			}
			useStdin = true
		default:
			if strings.HasPrefix(args[i], "-") {
				return nil, ErrUnsupported
			}
			if filePath != "" {
				return nil, ErrUnsupported
			}
			filePath = args[i]
		}
	}

	var content []byte
	if useStdin {
		if filePath != "" {
			return nil, ErrUnsupported
		}
		reader, ok := ctx.Value(commandInputKey{}).(io.Reader)
		if !ok {
			return nil, ErrUnsupported
		}
		content, err = io.ReadAll(reader)
		if err != nil {
			return nil, err
		}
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
					filter := newEOLFilter(repo, root)
					name = filepath.ToSlash(name)
					if err := filter.refuseConversion(name); err != nil {
						return &ExecResult{ExitCode: 128, Stderr: err.Error() + "\n"}, nil
					}
					content = filter.toGit(name, content, plumbing.ZeroHash)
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

	return &ExecResult{Stdout: eo.Hash().String() + "\n"}, nil
}

// nativeReadTree implements "git read-tree <tree-ish>".
func nativeReadTree(_ context.Context, dir string, args []string) (result *ExecResult, returnErr error) {
	merge, update, reset := false, false, false
	for len(args) > 0 && (args[0] == "--reset" || args[0] == "-m" || args[0] == "--merge" || args[0] == "-u") {
		if args[0] == "-u" {
			update = true
		} else {
			if merge {
				return nil, ErrUnsupported
			}
			merge = true
			reset = args[0] == "--reset"
		}
		args = args[1:]
	}
	if update && !merge {
		return nil, ErrUnsupported
	}
	base := ""
	if merge && !reset && len(args) == 2 && !strings.HasPrefix(args[0], "-") {
		base, args = args[0], args[1:]
	}
	if merge && (len(args) != 1 || strings.HasPrefix(args[0], "-")) {
		return nil, ErrUnsupported
	}
	var prefix string
	if len(args) == 2 && strings.HasPrefix(args[0], "--prefix=") {
		prefix = strings.TrimSuffix(strings.TrimPrefix(args[0], "--prefix="), "/")
		if prefix == "" || args[1] == "--empty" {
			return nil, ErrUnsupported
		}
		args = args[1:]
	}
	if len(args) != 1 || strings.HasPrefix(args[0], "-") && args[0] != "--empty" {
		return nil, ErrUnsupported
	}
	repo, err := openRepo(dir)
	if err != nil {
		return nil, err
	}
	wt, err := repo.Worktree()
	if err != nil {
		return nil, err
	}
	unlock, err := lockWriteIndex(repo, wt)
	if err != nil {
		return nil, err
	}
	defer func() { unlock(result != nil && result.ExitCode == 0, &returnErr) }()
	idx, err := repo.Storer.Index()
	if err != nil {
		return nil, err
	}
	if merge {
		hash, e := resolveReadObject(repo, dir, args[0])
		if e != nil {
			return nil, e
		}
		to, notTree, e := peelTreeObject(repo, hash)
		if e != nil || notTree {
			return nil, ErrUnsupported
		}
		if reset && update {
			return &ExecResult{}, hardResetTree(repo, wt, to)
		}
		current, e := indexTree(repo)
		if e != nil {
			return nil, e
		}
		if base != "" {
			hash, e := resolveReadObject(repo, dir, base)
			if e != nil {
				return nil, e
			}
			from, notTree, e := peelTreeObject(repo, hash)
			if e != nil || notTree || current.Hash != from.Hash {
				return nil, ErrUnsupported
			}
		}
		for _, entry := range idx.Entries {
			if entry.Stage != 0 || entry.SkipWorktree || entry.AssumeValid || entry.IntentToAdd {
				return nil, ErrUnsupported
			}
		}
		paths, e := safePaths(repo, wt.Filesystem.Root(), current, to, to.Hash)
		if e != nil {
			return nil, e
		}
		if update {
			return &ExecResult{}, applyFastForwardPaths(repo, wt, "", to.Hash, paths)
		}
		if !reset {
			status, e := worktreeStatus(wt)
			if e != nil {
				return nil, e
			}
			for _, path := range paths {
				if entry := status[path.name]; path.from != nil && entry != nil && entry.Worktree != gogit.Unmodified && entry.Worktree != gogit.Deleted {
					return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("error: Entry '%s' not uptodate. Cannot merge.\n", path.name)}, nil
				}
			}
		}
	}
	source := map[string]object.TreeEntry{}
	if args[0] != "--empty" {
		if args[0] == "HEAD" {
			if _, err := repo.Head(); err != nil {
				return nil, err
			}
		}
		source, err = writeSource(repo, args[0])
		if err != nil {
			return nil, err
		}
	}
	rules, err := newPathRules(repo)
	if err != nil {
		return nil, err
	}
	var names []string
	if prefix != "" {
		nested := make(map[string]object.TreeEntry, len(source))
		for name, e := range source {
			nested[prefix+"/"+name] = e
		}
		source = nested
	}
	for name, e := range source {
		if err := rules.check(name, e.Mode); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	for _, e := range idx.Entries {
		if prefix != "" {
			if _, exists := source[e.Name]; exists {
				return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("error: Entry '%s' overlaps.  Cannot bind.\n", e.Name)}, nil
			}
			continue
		}
		names = append(names, e.Name)
	}
	if prefix != "" {
		combined := slices.Clone(names)
		for _, e := range idx.Entries {
			combined = append(combined, e.Name)
		}
		if name, _ := fileAndDirectory(wt.Filesystem.Root(), combined); name != "" {
			return nil, ErrUnsupported
		}
	}
	replaceSelectedIndex(idx, source, names)
	return &ExecResult{}, repo.Storer.SetIndex(idx)
}

// nativeWriteTree implements "git write-tree".
// nativeCommitTree implements "git commit-tree <tree> -p <parent> -m <message>".
func nativeCommitTree(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	if len(args) == 0 {
		return nil, ErrUnsupported
	}

	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	var treeHash string
	var parents []plumbing.Hash
	var message strings.Builder
	hasMessage := false

	for i := 0; i < len(args); i++ {
		arg, value := args[i], ""
		switch {
		case arg == "-p" || arg == "-m":
			if i+1 >= len(args) {
				return nil, ErrUnsupported
			}
			i++
			value = args[i]
		case strings.HasPrefix(arg, "-p") || strings.HasPrefix(arg, "-m"):
			arg, value = arg[:2], arg[2:]
		}
		switch arg {
		case "-p":
			parent, err := writeCommitTarget(repo, value)
			if err != nil {
				return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: not a valid commit name %s\n", value)}, nil
			}
			if !slices.Contains(parents, parent.Hash) {
				parents = append(parents, parent.Hash)
			}
		case "-m":
			hasMessage = true
			if message.Len() != 0 {
				message.WriteByte('\n')
			}
			message.WriteString(value)
			if value != "" && !strings.HasSuffix(value, "\n") {
				message.WriteByte('\n')
			}
		default:
			if strings.HasPrefix(arg, "-") {
				return nil, ErrUnsupported
			}
			if treeHash != "" {
				return nil, ErrUnsupported
			}
			treeHash = arg
		}
	}
	if !hasMessage {
		reader, ok := ctx.Value(commandInputKey{}).(io.Reader)
		if !ok {
			return nil, ErrUnsupported
		}
		if _, err := io.Copy(&message, reader); err != nil {
			return nil, err
		}
	}
	if treeHash == "" {
		return nil, ErrUnsupported
	}
	hash, err := resolveReadObject(repo, dir, treeHash)
	if errors.Is(err, ErrUnsupported) {
		return nil, err
	}
	if err != nil {
		return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: not a valid object name %s\n", treeHash)}, nil
	}
	tree, notTree, err := peelTreeObject(repo, hash)
	if err != nil || notTree {
		return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: not a valid tree name %s\n", treeHash)}, nil
	}
	author, committer, err := identities(ctx, repo)
	if err != nil {
		return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: %v\n", err)}, nil
	}
	if author.Name == "" || author.Email == "" || committer.Name == "" || committer.Email == "" {
		return nil, fmt.Errorf("%w: commit-tree requires author and committer identities", ErrUnsupported)
	}
	for _, sig := range []object.Signature{author, committer} {
		if strings.ContainsAny(sig.Name+sig.Email, "<>\r\n") {
			return nil, fmt.Errorf("%w: commit-tree identity contains a header delimiter", ErrUnsupported)
		}
	}
	encoding, _ := configValue(repo, "i18n", "commitEncoding")
	if value, ok := ConfigOverridesFromContext(ctx)["i18n.commitencoding"]; ok {
		encoding = value
	}
	if strings.EqualFold(encoding, "UTF-8") || strings.EqualFold(encoding, "UTF8") {
		encoding = ""
	}
	if strings.ContainsAny(encoding, "\r\n") || encoding == "" && !utf8.ValidString(message.String()) {
		return nil, fmt.Errorf("%w: commit-tree message encoding", ErrUnsupported)
	}
	commit := &object.Commit{
		TreeHash:     tree.Hash,
		ParentHashes: parents,
		Author:       author,
		Committer:    committer,
		Message:      message.String(),
		Encoding:     object.MessageEncoding(encoding),
	}

	eo := repo.Storer.NewEncodedObject()
	if err := commit.Encode(eo); err != nil {
		return nil, ErrUnsupported
	}

	hash, err = repo.Storer.SetEncodedObject(eo)
	if err != nil {
		return nil, ErrUnsupported
	}

	return &ExecResult{Stdout: hash.String() + "\n"}, nil
}

// nativeSymbolicRef implements "git symbolic-ref".
func nativeSymbolicRef(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	if len(args) == 0 {
		return nil, ErrUnsupported
	}

	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	// Separate read flags from operands.
	var positional []string
	quiet, short := false, false
	message := ""
	hasMessage := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "-m" && i+1 < len(args) {
			i++
			message = args[i]
			hasMessage = true
			continue
		}
		if arg == "--short" {
			short = true
			continue
		}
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
		if hasMessage {
			return nil, ErrUnsupported
		}
		// Read mode: print what the symbolic ref points to
		ref, err := repo.Storer.Reference(plumbing.ReferenceName(refName))
		if err != nil {
			return notSymbolicRef(refName, quiet), nil
		}
		if ref.Type() != plumbing.SymbolicReference {
			return notSymbolicRef(refName, quiet), nil
		}
		target := ref.Target()
		for depth := 0; ; depth++ {
			if depth == 16 {
				return nil, ErrUnsupported
			}
			next, err := repo.Storer.Reference(target)
			if errors.Is(err, plumbing.ErrReferenceNotFound) || (err == nil && next.Type() != plumbing.SymbolicReference) {
				break
			}
			if err != nil {
				return nil, ErrUnsupported
			}
			target = next.Target()
		}
		name := string(target)
		if short {
			name = shortenSymbolicRef(repo, target)
		}
		return &ExecResult{Stdout: name + "\n"}, nil
	}

	if len(positional) == 2 && !short {
		target := positional[1]
		name, dest := plumbing.ReferenceName(refName), plumbing.ReferenceName(target)
		if (!strings.HasPrefix(refName, "refs/") && name != plumbing.HEAD) ||
			!strings.HasPrefix(target, "refs/") || name.Validate() != nil || dest.Validate() != nil {
			return &ExecResult{Stderr: "fatal: invalid symbolic reference\n", ExitCode: 128}, nil
		}
		// A symbolic ref may name an unborn branch. Check the chain for loops.
		if _, _, err := refDestination(repo, dest, name); err != nil {
			return nil, err
		}
		var publish, cleanup func() error
		{
			root, common, err := mainGitDir(dir)
			if err != nil {
				return nil, err
			}
			admin, err := resolveGitDir(root)
			if err != nil {
				return nil, err
			}
			old, next := plumbing.ZeroHash, plumbing.ZeroHash
			if current, err := repo.ResolveRevision(plumbing.Revision(refName)); err == nil {
				old = *current
			}
			if current, err := repo.ResolveRevision(plumbing.Revision(target)); err == nil {
				next = *current
			}
			if name != plumbing.HEAD {
				admin = common
			}
			if next != plumbing.ZeroHash {
				publish, cleanup, err = lockRefLog(ctx, repo, admin, name, old, next, message)
				if err != nil {
					return nil, err
				}
				defer cleanup()
			}
		}
		ref := plumbing.NewSymbolicReference(
			plumbing.ReferenceName(refName),
			plumbing.ReferenceName(target),
		)
		if err := repo.Storer.SetReference(ref); err != nil {
			return nil, ErrUnsupported
		}
		if publish != nil {
			if err := publish(); err != nil {
				return nil, err
			}
		}
		return &ExecResult{Stdout: ""}, nil
	}

	return nil, ErrUnsupported
}

// Choose the shortest unambiguous ref spelling from Git's ref lookup rules.
func shortenSymbolicRef(repo *gogit.Repository, target plumbing.ReferenceName) string {
	name := target.String()
	for i := len(plumbing.RefRevParseRules) - 1; i > 0; i-- {
		prefix, suffix, _ := strings.Cut(plumbing.RefRevParseRules[i], "%s")
		short, ok := strings.CutPrefix(name, prefix)
		if !ok {
			continue
		}
		short, ok = strings.CutSuffix(short, suffix)
		if !ok || short == "" {
			continue
		}
		ambiguous := false
		for _, rule := range plumbing.RefRevParseRules {
			candidate := plumbing.ReferenceName(fmt.Sprintf(rule, short))
			if candidate == target {
				continue
			}
			if _, err := repo.Reference(candidate, false); err == nil {
				ambiguous = true
				break
			}
		}
		if !ambiguous {
			return short
		}
	}
	return name
}

// nativeUpdateRef implements "git update-ref".
func nativeUpdateRef(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	if len(args) == 0 {
		return nil, ErrUnsupported
	}

	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	var deleteMode, end bool
	var message string
	var positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case end || !strings.HasPrefix(arg, "-"):
			positional = append(positional, arg)
		case arg == "--":
			end = true
		case arg == "-d":
			deleteMode = true
		case arg == "-m" && i+1 < len(args):
			i++
			message = args[i]
		default:
			return nil, ErrUnsupported
		}
	}

	want := 2
	if deleteMode {
		want = 1
	}
	if len(positional) < want || len(positional) > want+1 {
		return nil, ErrUnsupported
	}
	name := plumbing.ReferenceName(positional[0])
	fail := func(message string) (*ExecResult, error) {
		code := 128
		if deleteMode {
			code = 1
		}
		return &ExecResult{Stderr: fmt.Sprintf("fatal: cannot update ref '%s': %s\n", name, message), ExitCode: code}, nil
	}
	if !validWritableRef(name) {
		return fail("invalid reference name")
	}
	dest, priorRef, err := refDestination(repo, name, "")
	if err != nil || name != dest && name != plumbing.HEAD {
		return nil, err
	}
	resolve := func(spec string) (plumbing.Hash, error) {
		if spec == plumbing.ZeroHash.String() {
			return plumbing.ZeroHash, nil
		}
		h, err := resolveReadObject(repo, dir, spec)
		if err != nil {
			return h, err
		}
		return h, objectPresent(repo, h)
	}
	var newHash, oldHash plumbing.Hash
	if !deleteMode {
		if positional[1] == "" {
			return fail("invalid new object name")
		}
		newHash, err = resolve(positional[1])
		if err != nil {
			return fail("invalid new object name")
		}
		if dest.IsBranch() && !newHash.IsZero() {
			if _, err := repo.CommitObject(newHash); err != nil {
				return fail("trying to write a non-commit object to a branch")
			}
		}
	}
	checkOld := len(positional) == want+1
	if checkOld && positional[want] != "" {
		oldHash, err = resolve(positional[want])
		if err != nil {
			return fail("invalid old object name")
		}
	}
	matchesOld := func(ref *plumbing.Reference) bool {
		if !checkOld {
			return true
		}
		if ref == nil {
			return oldHash.IsZero()
		}
		return ref.Hash() == oldHash
	}
	if !matchesOld(priorRef) {
		return fail("reference does not match expected old value")
	}

	root, commonGit, err := mainGitDir(dir)
	if err != nil {
		return nil, ErrUnsupported
	}
	privateGit, err := resolveGitDir(root)
	if err != nil {
		return nil, err
	}
	base := commonGit
	if dest == plumbing.HEAD {
		base = privateGit
	}
	refPath := filepath.Join(base, filepath.FromSlash(dest.String()))
	if link := symlinkedParent(base, dest.String()); link != "" {
		return fail("symlink in reference path")
	}
	if info, err := os.Lstat(refPath); err == nil && !info.Mode().IsRegular() {
		return fail("reference is not a regular file")
	}
	if err := os.MkdirAll(filepath.Dir(refPath), 0o777); err != nil {
		return fail(err.Error())
	}
	lock, releaseFile, err := filesystem.CreateOwnedFile(refPath+".lock", 0o666)
	if err != nil {
		return fail(err.Error())
	}
	defer releaseFile()

	defer lock.Close()
	lockedDest, current, err := refDestination(repo, name, "")
	if err != nil || lockedDest != dest {
		return fail("reference changed while locking")
	}
	if !matchesOld(current) {
		return fail("reference does not match expected old value")
	}
	var prior plumbing.Hash
	if current != nil {
		prior = current.Hash()
	}
	if prior == newHash {
		return &ExecResult{}, nil
	}
	var logs []func() error
	if !newHash.IsZero() {
		write, cleanup, err := lockRefLog(ctx, repo, base, dest, prior, newHash, message)
		if err != nil {
			return nil, err
		}
		defer cleanup()
		logs = append(logs, write)
	}
	if head, _, err := refDestination(repo, plumbing.HEAD, ""); err == nil && head == dest && dest != plumbing.HEAD {
		write, cleanup, err := lockRefLog(ctx, repo, privateGit, plumbing.HEAD, prior, newHash, message)
		if err != nil {
			return nil, err
		}
		defer cleanup()
		logs = append(logs, write)
	}
	if newHash.IsZero() {
		log := filepath.Join(base, "logs", dest.String())
		if symlinkedParent(base, "logs/"+dest.String()) != "" {
			return nil, ErrUnsupported
		}
		if info, err := os.Lstat(log); err == nil && !info.Mode().IsRegular() {
			return nil, ErrUnsupported
		}
		if err := repo.Storer.RemoveReference(dest); err != nil {
			return fail(err.Error())
		}
		if err := os.Remove(log); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		for _, write := range logs {
			if err := write(); err != nil {
				return nil, err
			}
		}
		return &ExecResult{}, nil
	}
	if _, err := fmt.Fprintln(lock, newHash); err != nil {
		return fail(err.Error())
	}
	if err := lock.Close(); err != nil {
		return fail(err.Error())
	}
	if err := os.Rename(lock.Name(), refPath); err != nil {
		return fail(err.Error())
	}
	for _, write := range logs {
		if err := write(); err != nil {
			return nil, err
		}
	}
	return &ExecResult{}, nil
}

func validWritableRef(name plumbing.ReferenceName) bool {
	s := name.String()
	return (name == plumbing.HEAD || strings.HasPrefix(s, "refs/")) &&
		!strings.HasPrefix(s, "refs/worktree/") && !strings.HasPrefix(s, "refs/bisect/") &&
		!strings.HasPrefix(s, "refs/rewritten/") && name.Validate() == nil
}

func refDestination(repo *gogit.Repository, name, forbidden plumbing.ReferenceName) (plumbing.ReferenceName, *plumbing.Reference, error) {
	for range 16 {
		if name == forbidden || !validWritableRef(name) {
			break
		}
		ref, err := repo.Reference(name, false)
		if errors.Is(err, plumbing.ErrReferenceNotFound) {
			return name, nil, nil
		}
		if err != nil {
			return "", nil, err
		}
		if ref.Type() != plumbing.SymbolicReference {
			return name, ref, nil
		}
		name = ref.Target()
	}
	return "", nil, ErrUnsupported
}

// nativeDiffTree implements "git diff-tree <tree1> <tree2>".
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
	explicitTrees := showTrees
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
				if explicitTrees {
					shouldEmit = true
				}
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
				} else if isTree || keepLeaf {
					shouldEmit = true
				}
			}
		}
		// A more specific path forces traversal even when another
		// pathspec selects the directory itself. Only -t also prints it.
		if isTree && shouldDescend && !recursive {
			shouldEmit = explicitTrees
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

type commandInputKey struct{}

// WithCommandInput supplies the command's stdin for plumbing commands that consume it.
func WithCommandInput(ctx context.Context, r io.Reader) context.Context {
	return context.WithValue(ctx, commandInputKey{}, r)
}
