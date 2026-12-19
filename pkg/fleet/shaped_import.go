// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package fleet

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/mod/modfile"

	ygit "github.com/qiangli/yoke/git"
	"github.com/qiangli/yoke/pkg/shape/appserver"
	"github.com/qiangli/yoke/pkg/shape/closure"
	"github.com/qiangli/yoke/pkg/src/home"
	"github.com/qiangli/yoke/pkg/src/starter"
)

const (
	shapedBaseBranch = "pristine"
	shapedAuthorName = "bashy"
	shapedAuthorMail = "bashy@localhost"
)

// importShapedApp turns an operator-supplied directory or git URL into the
// managed checkout every shaping path consumes. The registry never points at
// the supplied path: moving or deleting it after registration cannot strand
// the app.
func importShapedApp(a *App, lookup directoryKeyLookup) (err error) {
	if !a.IsShaped() {
		return nil
	}
	if err := validName(a.Name); err != nil {
		return err
	}
	source := strings.TrimSpace(a.Source)
	if source == "" {
		return fmt.Errorf("fleet: app %q: a %s app needs --source", a.Name, AppTypeShaped)
	}
	_, directory := directoryRoute(source)
	owner, ownerErr := ParseOwnerAppBase(source)
	if ownerErr == nil {
		defer func() {
			if err != nil && !errors.Is(err, ErrOwnerAppDenied) {
				err = fmt.Errorf("%w. Fix: check the checkout and member access, then run `bashy app add %s --type shaped --source %s`", err, shellArg(a.Name), shellArg(owner.URL))
			}
		}()
	}
	dest := shapedManagedDir(a.Name)
	sourceInfo, sourceErr := os.Stat(source)
	if !directory && ownerErr != nil && os.IsNotExist(sourceErr) && a.Name != "local" {
		if _, err := os.Lstat(dest); os.IsNotExist(err) {
			// Leave the clone under its app name until src can read its Git
			// remote, relocate it and record the app's checkout alias.
			dest = filepath.Join(home.Home(), "src", a.Name)
		}
	}
	absDest, err := filepath.Abs(dest)
	if err != nil {
		return fmt.Errorf("fleet: app %q: managed source: %w", a.Name, err)
	}
	dest = absDest

	// A previous successful import is already the authority. Re-registering is
	// a no-op apart from revalidating the base/pristine invariants.
	if st, statErr := os.Stat(dest); statErr == nil && st.IsDir() {
		if directory {
			return fmt.Errorf("fleet: %q already has a checkout; use a new name for a signed install", a.Name)
		}
		if err := ensureShapedBase(dest); err != nil {
			return fmt.Errorf("fleet: app %q: managed checkout: %w", a.Name, err)
		}
		if ownerErr == nil {
			if _, err := ygit.ResolveCommit(dest, string(ShapedUpstreamBranch)); err != nil || (a.Upstream != "" && a.Upstream != owner.URL) {
				return fmt.Errorf("fleet: app %q already has a different checkout; use a new name with `bashy app add %s --type shaped --source %s`", a.Name, shellArg(a.Name+"-copy"), shellArg(owner.URL))
			}
			a.Upstream = owner.URL
		}
		if err := closure.Record(dest, shapedBaseBranch); err != nil {
			return fmt.Errorf("fleet: app %q: record starter closure: %w", a.Name, err)
		}
		a.Source = dest
		return nil
	} else if statErr != nil && !os.IsNotExist(statErr) {
		return fmt.Errorf("fleet: app %q: managed checkout: %w", a.Name, statErr)
	}

	root := filepath.Dir(dest)
	if err := os.MkdirAll(root, 0o755); err != nil {
		return fmt.Errorf("fleet: app %q: create managed source root: %w", a.Name, err)
	}
	tmp, err := os.MkdirTemp(root, "."+a.Name+"-import-*")
	if err != nil {
		return fmt.Errorf("fleet: app %q: create import workspace: %w", a.Name, err)
	}
	defer os.RemoveAll(tmp)

	var starterRoot, starterPath string
	if directory {
		if a.ShapingKind() != "web" || (a.Shaping != nil && a.Shaping.ProfilePage != nil) {
			return errors.New("signed releases require a shaped web app without a profile-page binding")
		}
		base, _, paired := ResolveSocialAccount("", "")
		if !paired {
			return errors.New("pair with the publishing directory before installing")
		}
		snapshot, err := fetchDirectorySnapshot(context.Background(), source, base, lookup)
		if err != nil {
			return fmt.Errorf("fleet: verify signed app: %w", err)
		}
		if err := checkoutSnapshot(tmp, snapshot); err != nil {
			return err
		}
		a.Upstream, a.SignatureVerified, a.VerifiedRevision = source, true, snapshot.Revision
	} else if ownerErr == nil {
		if a.ShapingKind() != "web" || (a.Shaping != nil && a.Shaping.ProfilePage != nil) {
			return fmt.Errorf("fleet: owner snapshots require a web app without a profile-page binding")
		}
		if err := importOwnerSnapshot(context.Background(), tmp, owner.URL); err != nil {
			return fmt.Errorf("fleet: import owner snapshot: %w", err)
		}
		a.Upstream = owner.URL
	} else if sourceErr == nil {
		if !sourceInfo.IsDir() {
			return fmt.Errorf("fleet: app %q: source %s is not a directory", a.Name, source)
		}
		absSource, absErr := filepath.Abs(source)
		if absErr != nil {
			return fmt.Errorf("fleet: app %q: source: %w", a.Name, absErr)
		}
		if samePath(absSource, dest) {
			if err := ensureShapedBase(dest); err != nil {
				return fmt.Errorf("fleet: app %q: managed checkout: %w", a.Name, err)
			}
			a.Source = dest
			return nil
		}
		starterRoot, starterPath = starter.Source(home.Home(), absSource)
		if err := copyShapedTree(absSource, tmp); err != nil {
			return fmt.Errorf("fleet: app %q: import %s: %w", a.Name, source, err)
		}
		init := ygit.InitOptions{Path: tmp}
		if starterPath != "" {
			init.InitialBranch = "local"
		}
		if _, err := ygit.Init(init); err != nil {
			return fmt.Errorf("fleet: app %q: initialize managed checkout: %w", a.Name, err)
		}
	} else if !os.IsNotExist(sourceErr) {
		return fmt.Errorf("fleet: app %q: source %s: %w", a.Name, source, sourceErr)
	} else {
		// A non-filesystem source is a git URL. Clone through go-git; there is
		// deliberately no host-git fallback in this path.
		_ = os.Remove(tmp)
		if _, err := ygit.Clone(ygit.CloneOptions{URL: source, Path: tmp}); err != nil {
			return fmt.Errorf("fleet: app %q: clone source: %w", a.Name, err)
		}
	}
	if err := checkShapedManifest(tmp); err != nil {
		return fmt.Errorf("fleet: app %q: %w", a.Name, err)
	}
	if err := checkOutOfTreeReplaces(tmp); err != nil {
		return fmt.Errorf("fleet: app %q: %w", a.Name, err)
	}
	if err := ensureShapedBase(tmp); err != nil {
		return fmt.Errorf("fleet: app %q: prepare managed checkout: %w", a.Name, err)
	}
	if starterPath != "" {
		if err := starter.RecordImport(tmp, starterRoot, starterPath); err != nil {
			return fmt.Errorf("fleet: app %q: record starter lineage: %w. Fix: use the release checkout and retry with `BASHY_SRC_COMMIT=<release-sha> bashy app add %s --type shaped --source %s`",
				a.Name, err, shellArg(a.Name), shellArg(source))
		}
	}
	if err := closure.Record(tmp, shapedBaseBranch); err != nil {
		return fmt.Errorf("fleet: app %q: record starter closure: %w", a.Name, err)
	}
	if err := os.Rename(tmp, dest); err != nil {
		return fmt.Errorf("fleet: app %q: install managed checkout: %w", a.Name, err)
	}
	a.Source = dest
	return nil
}

// checkShapedManifest refuses an import whose server manifest (shaped.json)
// the console would refuse to serve, so the mistake surfaces at `app add`
// rather than as a 5xx on first use. No manifest is the common case.
func checkShapedManifest(dir string) error {
	b, err := os.ReadFile(filepath.Join(dir, appserver.File))
	if os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	_, err = appserver.Parse(b)
	return err
}

// checkOutOfTreeReplaces refuses a source whose go.mod replaces a module
// with a directory outside the source (`replace desk-kit => ../kit`, the
// desk tools' former shape). A revision is built from that commit's tree
// alone, so such a build cannot work; copying or vendoring the outside module
// in would fork it silently. The fix is to publish the module to the local
// module proxy and require the published version.
func checkOutOfTreeReplaces(dir string) error {
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != dir && (d.Name() == ".git" || d.Name() == "vendor" || d.Name() == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() != "go.mod" {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		mf, err := modfile.Parse(p, data, nil)
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		for _, r := range mf.Replace {
			if r.New.Version != "" || !modfile.IsDirectoryPath(r.New.Path) {
				continue
			}
			target := filepath.FromSlash(r.New.Path)
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(p), target)
			}
			if in, err := filepath.Rel(dir, target); err == nil && in != ".." && !strings.HasPrefix(in, ".."+string(filepath.Separator)) && !filepath.IsAbs(in) {
				continue
			}
			return fmt.Errorf("%s: replace %s => %s points outside the app source; a shaped app builds from its own tree alone. "+
				"Fix: publish that module to the local Go module proxy (bashy mod proxy publish %s --version vX.Y.Z), "+
				"require the published version in go.mod and drop the replace (GOPROXY=file://<proxy>,direct GONOSUMDB=<module> go mod tidy)",
				filepath.ToSlash(rel), r.Old.Path, r.New.Path, r.New.Path)
		}
		return nil
	})
}

func shapedManagedDir(name string) string {
	root := home.Home()
	flat := filepath.Join(root, "src", name)
	if moved := home.RelocatedCheckout(flat); moved != flat {
		return moved
	}
	if _, err := os.Lstat(filepath.Join(flat, ".git")); !os.IsNotExist(err) {
		return flat
	}
	return home.LocalCheckout(root, name)
}

func ensureShapedBase(dir string) error {
	if _, err := os.Stat(filepath.Join(dir, ".git")); os.IsNotExist(err) {
		if _, err := ygit.Init(ygit.InitOptions{Path: dir}); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if _, err := ygit.ResolveCommit(dir, "HEAD"); err != nil {
		if err := commitShapedBase(dir, "Import shaped app"); err != nil {
			return err
		}
	}
	if _, err := ygit.ResolveCommit(dir, shapedBaseBranch); err == nil {
		return nil
	}
	if _, _, err := ygit.Branch(ygit.BranchOptions{RepoPath: dir, Name: shapedBaseBranch}); err != nil {
		return err
	}
	return nil
}

func copyShapedTree(source, dest string) error {
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		if rel == ".git" || strings.HasPrefix(rel, ".git"+string(filepath.Separator)) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(dest, rel)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		switch {
		case entry.IsDir():
			return os.MkdirAll(target, info.Mode().Perm())
		case info.Mode()&os.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		case info.Mode().IsRegular():
			return copyShapedFile(path, target, info.Mode().Perm())
		default:
			return fmt.Errorf("unsupported file type at %s", rel)
		}
	})
}

func copyShapedFile(source, dest string, mode fs.FileMode) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func samePath(a, b string) bool {
	if aa, err := filepath.EvalSymlinks(a); err == nil {
		a = aa
	}
	if bb, err := filepath.EvalSymlinks(b); err == nil {
		b = bb
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

func shellArg(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
