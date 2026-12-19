package closure

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/mod/module"
	"golang.org/x/mod/sumdb/dirhash"

	"github.com/qiangli/yoke/pkg/artifact"
	"github.com/qiangli/yoke/pkg/gomod"
	"github.com/qiangli/yoke/pkg/src/home"
)

// Key by the exact lockfile, so personal versions can share retained modules
// without publishing anything into the user's general module proxy.
func moduleDir(lock []byte) string {
	return filepath.Join(home.Home(), "shape-cache", "modules", fmt.Sprintf("%x", sha256.Sum256(lock)))
}

func downloadCache() string {
	root := os.Getenv("GOMODCACHE")
	if root == "" {
		paths := filepath.SplitList(os.Getenv("GOPATH"))
		if len(paths) == 0 {
			user, err := os.UserHomeDir()
			if err != nil {
				return ""
			}
			paths = []string{filepath.Join(user, "go")}
		}
		root = filepath.Join(paths[0], "pkg", "mod")
	}
	if !filepath.IsAbs(root) {
		return ""
	}
	return filepath.Join(root, "cache", "download")
}

// Retain only pinned local inputs. Importing somebody else's app must never
// execute a resolver or fetch from an origin chosen by that app. Older sums
// may refer to unused versions, so leave missing entries to the actual build.
func retainModules(lock []byte) error {
	cache := downloadCache()
	root := moduleDir(lock)
	for _, line := range strings.Split(string(lock), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 || !strings.HasPrefix(fields[2], "h1:") {
			continue
		}
		version, isMod := strings.CutSuffix(fields[1], "/go.mod")
		if module.Check(fields[0], version) != nil {
			continue
		}
		mod, err := module.EscapePath(fields[0])
		if err != nil {
			return err
		}
		ver, err := module.EscapeVersion(version)
		if err != nil {
			return err
		}
		base := filepath.Join(filepath.FromSlash(mod), "@v", ver)
		ext := ".zip"
		if isMod {
			ext = ".mod"
		}
		for _, source := range []string{gomod.ProxyDir(), cache} {
			if source == "" {
				continue
			}
			err := retainFile(source, root, base+ext, fields[2])
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return fmt.Errorf("closure: %s %s: %w", fields[0], fields[1], err)
			}
			if err := retainFile(source, root, base+".info", ""); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			break
		}
	}
	return nil
}

func retainFile(source, dest, rel, sum string) error {
	target := filepath.Join(dest, rel)
	if fi, err := os.Lstat(target); err == nil && fi.Mode().IsRegular() {
		return nil
	}
	src, err := os.OpenRoot(source)
	if err != nil {
		return err
	}
	defer src.Close()
	info, err := src.Stat(rel)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("module input must be a regular file")
	}
	if !strings.HasSuffix(rel, ".zip") && info.Size() > 16<<20 {
		return errors.New("module metadata exceeds 16 MiB")
	}
	reserve := artifact.DefaultProfileV1(artifact.CurrentPlatform()).Capacity.RebuildReserveBytes
	if _, err := artifact.CheckCapacityReserve(dest, uint64(info.Size()), reserve, nil); err != nil {
		return err
	}
	in, err := src.Open(rel)
	if err != nil {
		return err
	}
	defer in.Close()
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".capture-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = io.Copy(tmp, in)
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if sum != "" {
		var got string
		if strings.HasSuffix(rel, ".mod") {
			data, err := os.ReadFile(tmp.Name())
			if err != nil {
				return err
			}
			got, err = gomod.HashGoModBytes(data)
			if err != nil {
				return err
			}
		} else {
			got, err = dirhash.HashZip(tmp.Name(), dirhash.DefaultHash)
			if err != nil {
				return err
			}
		}
		if got != sum {
			return errors.New("module checksum mismatch")
		}
	}
	return os.Rename(tmp.Name(), target)
}

// ForApp augments sealed builds with the retained, lock-specific file proxy.
func ForApp(dir string) []string {
	env := BuildEnv()
	if dir == "" || !slices.Contains(env, "BASHY_OFFLINE=1") {
		return env
	}
	file := filepath.Join(dir, "go.sum")
	st, err := os.Lstat(file)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 16<<20 {
		return env
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return env
	}
	local := gomod.FileURL(moduleDir(data))
	if strings.ContainsAny(local, ",|") {
		return env
	}
	for i, v := range env {
		if strings.HasPrefix(v, "GOPROXY=") {
			env[i] = "GOPROXY=" + local + "," + strings.TrimPrefix(v, "GOPROXY=")
		}
	}
	return env
}
