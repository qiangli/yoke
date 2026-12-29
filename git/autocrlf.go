package git

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
)

// go-git implements no core.autocrlf. Git for Windows ships
// core.autocrlf=true system-wide, so without this a CRLF checkout reads
// as modified whenever go-git's stat shortcut misses, and a native add
// stores CRLF blobs host git would have stored as LF. This file
// reads that setting and stages what it asks for; eol.go decides per path,
// together with the .gitattributes rules.

// coreAutoCRLF resolves core.autocrlf with git's precedence — local,
// then global ($XDG_CONFIG_HOME/git/config, ~/.gitconfig), then system
// (unless GIT_CONFIG_NOSYSTEM) — normalized to "true", "input" or "false".
func coreAutoCRLF(repo *gogit.Repository) string {
	if v, ok := configValue(repo, "core", "autocrlf"); ok {
		return autocrlfValue(v)
	}
	return "false"
}

// configValue resolves section.name with git's precedence — local, then
// global, then system (gitConfigFiles). A key present with an empty
// value reports ok with "".
func configValue(repo *gogit.Repository, section, name string) (string, bool) {
	if wt, e := repo.Worktree(); e == nil {
		v, ok, _ := ConfigGet(wt.Filesystem.Root(), section+"."+name)
		return v, ok
	}
	lookup := func(c *config.Config) (string, bool) {
		sec := c.Raw.Section(section)
		if !sec.HasOption(name) {
			return "", false
		}
		return sec.Option(name), true
	}
	if cfg, err := repo.Config(); err == nil {
		if v, ok := lookup(cfg); ok {
			return v, true
		}
	}
	for _, p := range gitConfigFiles() {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		c := config.NewConfig()
		if c.Unmarshal(data) != nil {
			continue
		}
		if v, ok := lookup(c); ok {
			return v, true
		}
	}
	return "", false
}

func autocrlfValue(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "yes", "on", "1":
		return "true"
	case "input":
		return "input"
	}
	return "false"
}

// gitConfigFiles lists the global then system config files, highest
// precedence first.
func gitConfigFiles() []string {
	var out []string
	for _, scope := range []config.Scope{config.GlobalScope, config.SystemScope} {
		paths, err := config.ReadPaths(scope)
		if err != nil {
			continue
		}
		for i := len(paths) - 1; i >= 0; i-- {
			out = append(out, paths[i])
		}
	}
	return out
}

// crlfStats mirrors git's gather_stats / convert_is_binary.
type crlfStats struct {
	nul, loneCR, crlf, printable, nonprintable int
}

func gatherCRLFStats(b []byte) crlfStats {
	var s crlfStats
	for i := 0; i < len(b); i++ {
		c := b[i]
		if c == '\r' {
			if i+1 < len(b) && b[i+1] == '\n' {
				s.crlf++
				i++
			} else {
				s.loneCR++
			}
			continue
		}
		switch {
		case c == '\n':
		case c == 127:
			s.nonprintable++
		case c < 32:
			switch c {
			case '\b', '\t', '\033', '\014':
				s.printable++
			case 0:
				s.nul++
			default:
				s.nonprintable++
			}
		default:
			s.printable++
		}
	}
	if len(b) > 0 && b[len(b)-1] == '\032' {
		s.nonprintable-- // DOS EOF marker
	}
	return s
}

func (s crlfStats) binary() bool {
	return s.loneCR > 0 || s.nul > 0 || (s.printable>>7) < s.nonprintable
}

func blobHasCR(repo *gogit.Repository, h plumbing.Hash) bool {
	if h.IsZero() {
		return false
	}
	b, err := repo.BlobObject(h)
	if err != nil {
		return false
	}
	r, err := b.Reader()
	if err != nil {
		return false
	}
	defer r.Close()
	data, err := io.ReadAll(r)
	return err == nil && bytes.IndexByte(data, '\r') >= 0
}

// dropConfigClean clears the worktree-modified mark of files host git
// calls clean: equal to their index blob once their line ends are converted
// (see eolFilter), with an executable-bit difference ignored under
// core.filemode=false.
func dropConfigClean(repo *gogit.Repository, root string, st gogit.Status) {
	idx, err := repo.Storer.Index()
	if err != nil {
		return
	}
	filter, fileMode, linksOff := newEOLFilter(repo, root), coreFileMode(repo), linksDisabled(repo)
	for _, e := range idx.Entries {
		if e.Mode == filemode.Symlink && linksOff {
			fs := st[e.Name]
			if fs == nil || fs.Worktree != gogit.Modified {
				continue
			}
			full := filepath.Join(root, filepath.FromSlash(e.Name))
			fi, err := os.Lstat(full)
			if err != nil {
				continue
			}
			var data []byte
			if fi.Mode()&os.ModeSymlink != 0 && runtime.GOOS == "windows" {
				var target string
				target, err = os.Readlink(full)
				data = []byte(filepath.ToSlash(target))
			} else if fi.Mode().IsRegular() {
				data, err = os.ReadFile(full)
			} else {
				continue
			}
			if err == nil && plumbing.ComputeHash(plumbing.BlobObject, data) == e.Hash {
				fs.Worktree = gogit.Unmodified
				if fs.Staging == gogit.Unmodified {
					delete(st, e.Name)
				}
			}
			continue
		}
		cm := canonicalEntryMode(e.Mode)
		if cm != filemode.Regular && cm != filemode.Executable {
			continue
		}
		fs, ok := st[e.Name]
		if !ok || fs.Worktree != gogit.Modified {
			continue
		}
		if fileMode && e.Mode != filemode.Deprecated && !filter.action(e.Name).clean {
			continue
		}
		full := filepath.Join(root, filepath.FromSlash(e.Name))
		if fi, err := os.Lstat(full); err != nil || !fi.Mode().IsRegular() {
			continue
		}
		if fileMode && !diskModeMatches(full, cm) {
			continue
		}
		content, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		if plumbing.ComputeHash(plumbing.BlobObject, filter.toGit(e.Name, content, e.Hash)) != e.Hash {
			continue
		}
		fs.Worktree = gogit.Unmodified
		if fs.Staging == gogit.Unmodified {
			delete(st, e.Name)
		}
	}
}

// indexSnapshot records each index path's blob before an add.
func indexSnapshot(repo *gogit.Repository) map[string]plumbing.Hash {
	snap := map[string]plumbing.Hash{}
	if idx, err := repo.Storer.Index(); err == nil {
		for _, e := range idx.Entries {
			snap[e.Name] = e.Hash
		}
	}
	return snap
}

// applyEOLToAdded rewrites the blobs a go-git add just staged (entries whose
// hash differs from before) with their line ends converted, as host git's add
// would have stored them.
func (filter *stageConversion) applyEOLToAdded(before map[string]plumbing.Hash) error {
	repo := filter.repo
	idx, err := repo.Storer.Index()
	if err != nil {
		return err
	}
	changed := false
	for _, e := range idx.Entries {
		prev, existed := before[e.Name]
		if (existed && prev == e.Hash) || (e.Mode != filemode.Regular && e.Mode != filemode.Executable) {
			continue
		}
		if !filter.action(e.Name).clean {
			continue
		}
		content, err := blobBytes(repo, e.Hash)
		if err != nil {
			return err
		}
		conv, err := filter.convert(e.Name, content, prev)
		if err != nil {
			return err
		}
		if len(conv) == len(content) {
			continue
		}
		obj := repo.Storer.NewEncodedObject()
		obj.SetType(plumbing.BlobObject)
		obj.SetSize(int64(len(conv)))
		w, err := obj.Writer()
		if err != nil {
			return err
		}
		if _, err := w.Write(conv); err != nil {
			w.Close()
			return err
		}
		if err := w.Close(); err != nil {
			return err
		}
		h, err := repo.Storer.SetEncodedObject(obj)
		if err != nil {
			return err
		}
		e.Hash = h // Size stays the worktree file's stat size, as git records it
		changed = true
	}
	if !changed {
		return nil
	}
	return repo.Storer.SetIndex(idx)
}

// coreFileMode resolves core.filemode (default true). Git for Windows'
// init writes core.filemode=false: the executable bit is then never read
// from disk — an existing index entry keeps its mode, a new file is 100644.
func coreFileMode(repo *gogit.Repository) bool {
	// Before submodule update wrote core.filemode, Windows modules had
	// core.worktree but no mode setting. Parent status runs before update
	// (including self refresh-src), so use the checkout default on reads
	// too, without rewriting config or overriding an explicit setting.
	defaultMode := true
	v := ""
	if cfg, err := repo.Config(); err == nil {
		v = cfg.Raw.Section("core").Option("filemode")
		defaultMode = runtime.GOOS != "windows" || cfg.Core.Worktree == ""
	}
	if v == "" {
		v, _ = configValue(repo, "core", "filemode")
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "":
		return defaultMode
	case "false", "no", "off", "0":
		return false
	}
	return true
}

// linksDisabled reports whether Git is configured to represent links as files.
func linksDisabled(repo *gogit.Repository) bool {
	value, ok := configValue(repo, "core", "symlinks")
	if !ok {
		return runtime.GOOS == "windows"
	}
	return disabledStatusBool(strings.ToLower(strings.TrimSpace(value)))
}

// finishAdd brings what a go-git add just staged to what host git's add
// stores: Windows link targets use slashes, core.symlinks=false keeps
// indexed symlink modes, line ends are converted, and core.filemode=false
// retains the existing regular file mode.
func finishAdd(repo *gogit.Repository, root string, before map[string]plumbing.Hash, beforeMode map[string]filemode.FileMode) error {
	return newStageConversion(nil, repo, root, root).finishAdd(before, beforeMode)
}
func (filter *stageConversion) finishAdd(before map[string]plumbing.Hash, beforeMode map[string]filemode.FileMode) error {
	repo, root := filter.repo, filter.root
	idx, err := repo.Storer.Index()
	if err != nil {
		return err
	}
	changedLinks := false
	for _, e := range idx.Entries {
		if e.Stage != 0 {
			continue
		}
		if (e.Mode == filemode.Regular || e.Mode == filemode.Executable) && beforeMode[e.Name] == filemode.Symlink && linksDisabled(repo) {
			if fi, err := os.Lstat(filepath.Join(root, filepath.FromSlash(e.Name))); err == nil && fi.Mode().IsRegular() {
				e.Mode = filemode.Symlink
				changedLinks = true
			}
		} else if runtime.GOOS == "windows" && e.Mode == filemode.Symlink && before[e.Name] != e.Hash {
			full := filepath.Join(root, filepath.FromSlash(e.Name))
			if fi, statErr := os.Lstat(full); statErr == nil && fi.Mode()&os.ModeSymlink != 0 {
				target, readErr := os.Readlink(full)
				if readErr != nil {
					return readErr
				}
				hash, writeErr := stashBlob(repo, []byte(strings.ReplaceAll(target, `\`, `/`)))
				if writeErr != nil {
					return writeErr
				}
				e.Hash = hash
				changedLinks = true
			}
		}
	}
	if changedLinks {
		if err := repo.Storer.SetIndex(idx); err != nil {
			return err
		}
	}
	if err := filter.applyEOLToAdded(before); err != nil {
		return err
	}
	if coreFileMode(repo) {
		return nil
	}
	idx, err = repo.Storer.Index()
	if err != nil {
		return err
	}
	changed := false
	for _, e := range idx.Entries {
		if e.Mode != filemode.Regular && e.Mode != filemode.Executable {
			continue
		}
		want := filemode.Regular
		if m, ok := beforeMode[e.Name]; ok && (m == filemode.Regular || m == filemode.Executable) {
			want = m
		}
		if e.Mode != want {
			e.Mode = want
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return repo.Storer.SetIndex(idx)
}

// indexModes records each index path's mode before an add.
func indexModes(repo *gogit.Repository) map[string]filemode.FileMode {
	out := map[string]filemode.FileMode{}
	if idx, err := repo.Storer.Index(); err == nil {
		for _, e := range idx.Entries {
			// Of a conflicted path our side counts, as in git.
			if _, ok := out[e.Name]; !ok || e.Stage == 0 || e.Stage == index.OurMode {
				out[e.Name] = e.Mode
			}
		}
	}
	return out
}

func diskModeMatches(path string, m filemode.FileMode) bool {
	fi, err := os.Stat(path)
	if err != nil {
		return false
	}
	return (fi.Mode()&0o111 != 0) == (m == filemode.Executable)
}
