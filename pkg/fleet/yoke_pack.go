package fleet

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/qiangli/yoke/pkg/gomod"
	"github.com/qiangli/yoke/pkg/src/home"
	"golang.org/x/mod/semver"
)

const (
	PackInterface = 1
	PackFloor     = "v0.1.0"
	PackHashes    = "github.com/dhnt/yoke-hashes"
	manifestName  = "manifest.json"
)

var packName = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

func packProgram() string {
	if runtime.GOOS == "windows" {
		return "yoke.exe"
	}
	return "yoke"
}

type packManifest struct {
	Version   string `json:"version"`
	Interface int    `json:"interface"`
	Commands  []struct {
		Name string `json:"name"`
	} `json:"commands"`
}

// PackStore uses the catalog's lock, staging, version directories and choice.
// Only local payloads and already cached checksum modules are read.
type PackStore struct {
	// Reserved is asked at install only. A name that is taken later belongs to
	// its new holder, and the caller decides that per name at each start.
	Reserved func(string) bool
	Run      gomod.Runner
}

func (p PackStore) downloads() catalogDownloads {
	return catalogDownloads{dir: filepath.Join(home.Home(), "yoke"), run: p.Run}
}

func packVersion(v string) error {
	if v == "" || semver.Canonical(v) != v {
		return fmt.Errorf("expected an exact pack version, got %q", v)
	}
	if semver.Compare(v, PackFloor) < 0 {
		return fmt.Errorf("pack %s is older than shipped %s", v, PackFloor)
	}
	return nil
}

func parsePack(b []byte, v string) (packManifest, error) {
	var m packManifest
	if err := json.Unmarshal(b, &m); err != nil {
		return m, err
	}
	if m.Version != v || m.Interface < 1 || m.Commands == nil {
		return m, errors.New("invalid pack manifest or wrong version")
	}
	if m.Interface > PackInterface {
		return m, fmt.Errorf("pack requires interface %d; run bashy self update", m.Interface)
	}
	seen := map[string]bool{}
	for _, command := range m.Commands {
		name := command.Name
		if !packName.MatchString(name) || seen[name] {
			return m, fmt.Errorf("invalid or duplicate pack command %q", name)
		}
		seen[name] = true
	}
	return m, nil
}

// Retain ownership even if the entire version directory disappears.
type packReceipt struct {
	Names             []string
	Manifest, Program string
	Size, Modified    int64
}

func digestFile(path string, dst io.Writer) (string, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() || st.Size() == 0 {
		return "", fmt.Errorf("%s needs a nonempty regular file", filepath.Base(path))
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(io.MultiWriter(h, dst), f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

//go:embed empty-pack.json
var emptyPack []byte

// InstallFirst carries the empty release inside the offline product. The
// caller pins its digest from PackHashes at product build time. This path
// can never install a program or replace a choice, including an undo.
func (p PackStore) InstallFirst(digest string) error {
	s := p.downloads()
	l, err := s.lock("first yoke pack")
	if err != nil {
		return err
	}
	defer l.Release()
	return s.switchVersion(PackFloor, func(old catalogChoice, stage string) (bool, error) {
		if old.Active != "" || old.Previous != "" || len(old.extra) != 0 {
			return false, nil
		}
		if fmt.Sprintf("%x", sha256.Sum256(emptyPack)) != digest {
			return false, errors.New("missing or mismatched first pack digest")
		}
		m, err := parsePack(emptyPack, PackFloor)
		if err != nil || len(m.Commands) != 0 {
			return false, errors.New("expected empty first pack")
		}
		if err := os.WriteFile(filepath.Join(stage, manifestName), emptyPack, 0600); err != nil {
			return false, err
		}
		old.extra["pack@"+PackFloor], err = json.Marshal(packReceipt{Manifest: digest})
		return true, err
	})
}

func (p PackStore) Update(ctx context.Context, v string) error {
	if err := packVersion(v); err != nil {
		return err
	}
	s := p.downloads()
	info, err := gomod.ModuleDir(ctx, PackHashes+"@"+v, true, s.run)
	if err != nil {
		return err
	}
	if info.Path != PackHashes || info.Version != v || info.Sum == "" || info.Dir == "" {
		return errors.New("unverified pack checksum module")
	}
	return p.installPack(v, func(stage, name string, mode os.FileMode) (string, error) {
		want, err := os.ReadFile(filepath.Join(info.Dir, runtime.GOOS+"-"+runtime.GOARCH, name+".sha256"))
		if err != nil {
			return "", err
		}
		f, err := os.OpenFile(filepath.Join(stage, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			return "", err
		}
		got, err := digestFile(filepath.Join(s.dir, "incoming", v, name), f)
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return "", err
		}
		if got != strings.TrimSpace(string(want)) {
			return "", fmt.Errorf("%s SHA-256 mismatch", name)
		}
		return got, nil
	})
}

func (p PackStore) installPack(v string, stageFile func(string, string, os.FileMode) (string, error)) error {
	s := p.downloads()
	l, err := s.lock("yoke update")
	if err != nil {
		return err
	}
	defer l.Release()
	return s.switchVersion(v, func(old catalogChoice, stage string) (bool, error) {
		var r packReceipt
		var err error
		r.Manifest, err = stageFile(stage, manifestName, 0600)
		if err != nil {
			return false, err
		}
		b, err := os.ReadFile(filepath.Join(stage, manifestName))
		if err != nil {
			return false, err
		}
		m, err := parsePack(b, v)
		if err != nil {
			return false, err
		}
		for _, command := range m.Commands {
			if p.Reserved == nil || p.Reserved(command.Name) {
				return false, fmt.Errorf("reserved pack command %q", command.Name)
			}
			r.Names = append(r.Names, command.Name)
		}
		if len(m.Commands) > 0 {
			r.Program, err = stageFile(stage, packProgram(), 0700)
			if err != nil {
				return false, err
			}
			st, err := os.Stat(filepath.Join(stage, packProgram()))
			if err != nil {
				return false, err
			}
			r.Size, r.Modified = st.Size(), st.ModTime().UnixNano()
		}
		if v == old.Active && p.inspect(old, v, true).Problem == "" {
			return false, nil
		}
		old.extra["pack@"+v], err = json.Marshal(r)
		return true, err
	})
}

// PackStatus.Names remains available for a damaged pack. Never launch a
// program unless Problem is empty and Program is set.
type PackStatus struct {
	Version          string
	Names            []string
	Program, Problem string
}

func (p PackStore) inspect(c catalogChoice, v string, verify bool) PackStatus {
	st := PackStatus{Version: v}
	if v == "" {
		return st
	}
	var r packReceipt
	err := json.Unmarshal(c.extra["pack@"+v], &r)
	st.Names = r.Names
	if e := packVersion(v); e != nil {
		err = e
	}
	dir := p.downloads().versionDir(v)
	if err == nil {
		err = checkManifest(dir, v, r)
	}
	if err == nil && len(r.Names) > 0 {
		path := filepath.Join(dir, packProgram())
		err = checkProgram(path, r, verify)
		if err == nil {
			st.Program = path
		}
	}
	if err != nil {
		st.Problem = err.Error()
	}
	return st
}

func checkManifest(dir, v string, r packReceipt) error {
	b, err := os.ReadFile(filepath.Join(dir, manifestName))
	if err != nil {
		return err
	}
	if fmt.Sprintf("%x", sha256.Sum256(b)) != r.Manifest {
		return errors.New("damaged manifest")
	}
	m, err := parsePack(b, v)
	if err != nil {
		return err
	}
	if len(m.Commands) != len(r.Names) {
		return errors.New("damaged command list")
	}
	for i, command := range m.Commands {
		if command.Name != r.Names[i] {
			return errors.New("damaged command name")
		}
	}
	return nil
}

func checkProgram(path string, r packReceipt, verify bool) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() || fi.Size() != r.Size || fi.ModTime().UnixNano() != r.Modified || runtime.GOOS != "windows" && fi.Mode()&0100 == 0 {
		return errors.New("pack program changed")
	}
	if verify {
		sum, err := digestFile(path, io.Discard)
		if err != nil {
			return err
		}
		if sum != r.Program {
			return errors.New("damaged pack program")
		}
	}
	return nil
}

// Packs reads the active and previous selection. Empty asks for full
// verification, "*" for discovery, a command name for launch checks.
func (p PackStore) Packs(name string) [2]PackStatus {
	c, err := p.downloads().choice()
	var out [2]PackStatus
	if err != nil {
		out[0].Problem = "unreadable pack selection; run bashy yoke update --undo"
		return out
	}
	for i, v := range []string{c.Active, c.Previous} {
		if v == "" {
			continue
		}
		var r packReceipt
		if name != "" && name != "*" && json.Unmarshal(c.extra["pack@"+v], &r) == nil && !slices.Contains(r.Names, name) {
			continue
		}
		out[i] = p.inspect(c, v, name == "")
	}
	return out
}

func (p PackStore) Undo() error { return p.undoPack("") }

func (p PackStore) undoPack(expected string) error {
	s := p.downloads()
	l, err := s.lock("yoke undo")
	if err != nil {
		return err
	}
	defer l.Release()
	old, err := s.choice()
	if err != nil {
		return err
	}
	if expected != "" && expected != old.Active {
		return nil
	}
	if old.Active == "" {
		return errors.New("no active pack to undo")
	}
	next := old.undoChoice()
	if st := p.inspect(next, next.Active, true); st.Problem != "" {
		return fmt.Errorf("previous pack %s: %s; run bashy yoke update %s", st.Version, st.Problem, st.Version)
	}
	return s.activate(next)
}

// CommandVersion reads only the selection record. Prefer the active receipt,
// then the highest retained version for a recovery hint after removal.
// A receipt alone never authorizes execution. Call Packs before launch.
func (p PackStore) CommandVersion(name string) (version string, active bool) {
	if !packName.MatchString(name) {
		return "", false
	}
	c, err := p.downloads().choice()
	if err != nil {
		return "", false
	}
	for key, data := range c.extra {
		v, ok := strings.CutPrefix(key, "pack@")
		if !ok || packVersion(v) != nil {
			continue
		}
		var r packReceipt
		if json.Unmarshal(data, &r) != nil || !slices.Contains(r.Names, name) {
			continue
		}
		if v == c.Active {
			return v, true
		}
		if version == "" || semver.Compare(v, version) > 0 {
			version = v
		}
	}
	return version, false
}
