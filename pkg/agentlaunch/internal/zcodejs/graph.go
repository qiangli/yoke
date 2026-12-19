// Package zcodejs stages the ZCode CLI workspace and its locked npm source
// archives without invoking install scripts or a package manager.
package zcodejs

import (
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/qiangli/yoke/pkg/binmgr"
	"gopkg.in/yaml.v3"
)

type pin struct {
	Version string
}
type snapshot struct {
	Dependencies map[string]string
	Optional     map[string]string `yaml:"optionalDependencies"`
}
type pkg struct {
	Resolution    struct{ Integrity string }
	CPU, OS, Libc []string
}
type lock struct {
	Version   string                                 `yaml:"lockfileVersion"`
	Patched   map[string]struct{ Hash, Path string } `yaml:"patchedDependencies"`
	Importers map[string]struct {
		Dependencies map[string]pin
		Dev          map[string]pin `yaml:"devDependencies"`
	}
	Packages  map[string]pkg
	Snapshots map[string]snapshot
}
type archive struct{ name, version, digest string }
type graph struct {
	patches  map[string][]byte
	links    map[string]map[string]string
	archives map[string]archive
}

var validName = regexp.MustCompile(`^(@[a-zA-Z0-9_~-][a-zA-Z0-9_.~-]*/)?[a-zA-Z0-9_~-][a-zA-Z0-9_.~-]*$`)
var validVersion = regexp.MustCompile(`^[0-9][a-zA-Z0-9.+~-]*$`)

func readGraph(root string) (*graph, error) {
	b, err := os.ReadFile(filepath.Join(root, "pnpm-lock.yaml"))
	if err != nil {
		return nil, err
	}
	var l lock
	if err := yaml.Unmarshal(b, &l); err != nil {
		return nil, err
	}
	if l.Version != "9.0" {
		return nil, fmt.Errorf("unsupported ZCode lock version %q", l.Version)
	}

	g := &graph{map[string][]byte{}, map[string]map[string]string{}, map[string]archive{}}
	var workspace func(string, []string) error
	var visit func(string, string, string, bool) error
	visit = func(parent, name, version string, optional bool) error {
		if !validName.MatchString(name) {
			return fmt.Errorf("invalid package: %s", name)
		}
		if target, ok := strings.CutPrefix(version, "link:"); ok {
			dir, ok := strings.CutPrefix(parent, "workspace:")
			if !ok || path.IsAbs(target) {
				return fmt.Errorf("invalid workspace link %s", version)
			}
			rel := path.Join(dir, target)
			if !fs.ValidPath(rel) || !filepath.IsLocal(rel) {
				return fmt.Errorf("invalid workspace path %s", rel)
			}
			g.links[parent][name] = "workspace:" + rel
			return workspace(rel, nil)
		}
		raw, _, _ := strings.Cut(version, "(")
		if !validVersion.MatchString(raw) {
			return fmt.Errorf("unsupported dependency %s@%s", name, version)
		}
		key := name + "@" + version
		p, ok := l.Packages[name+"@"+raw]
		if !ok {
			return fmt.Errorf("no pin for %s", key)
		}
		cpu := runtime.GOARCH
		if cpu == "amd64" {
			cpu = "x64"
		}
		platform := runtime.GOOS
		if platform == "windows" {
			platform = "win32"
		}
		if (len(p.Libc) > 0 && !slices.Contains(p.Libc, "glibc")) || (len(p.CPU) > 0 && !slices.Contains(p.CPU, cpu)) || (len(p.OS) > 0 && !slices.Contains(p.OS, platform)) {
			if optional {
				return nil
			}
			return fmt.Errorf("required %s not available on this platform", key)
		}
		g.links[parent][name] = key
		if _, ok := g.links[key]; ok {
			return nil
		}
		s, ok := l.Snapshots[key]
		if !ok {
			return fmt.Errorf("missing snapshot %s", key)
		}
		algo, integrity, _ := strings.Cut(p.Resolution.Integrity, "-")
		digest, err := base64.StdEncoding.DecodeString(integrity)
		if algo != "sha512" || err != nil || len(digest) != sha512.Size {
			return fmt.Errorf("invalid integrity for %s", key)
		}
		if _, declared := l.Patched[name+"@"+raw]; declared || strings.Contains(version, "(patch_hash=") {
			patch, ok := l.Patched[name+"@"+raw]
			if !ok || !fs.ValidPath(patch.Path) || !strings.HasPrefix(patch.Path, "patches/") {
				return fmt.Errorf("missing pinned patch for %s", key)
			}
			b, err := os.ReadFile(filepath.Join(root, patch.Path))
			if err != nil {
				return err
			}
			if id(string(b)) != patch.Hash || !strings.HasPrefix(version, raw+"(patch_hash="+patch.Hash+")") {
				return fmt.Errorf("patch digest mismatch: %s", key)
			}
			g.patches[key] = b
		}
		g.archives[key] = archive{name, raw, hex.EncodeToString(digest)}
		g.links[key] = map[string]string{}
		for n, v := range s.Dependencies {
			if err := visit(key, n, v, false); err != nil {
				return err
			}
		}
		for n, v := range s.Optional {
			if err := visit(key, n, v, true); err != nil {
				return err
			}
		}
		return nil
	}

	workspace = func(dir string, selected []string) error {
		parent := "workspace:" + dir
		if _, ok := g.links[parent]; ok {
			return nil
		}
		importer, ok := l.Importers[dir]
		if !ok {
			return fmt.Errorf("missing ZCode importer %s", dir)
		}
		g.links[parent] = map[string]string{}
		for _, pins := range []map[string]pin{importer.Dependencies, importer.Dev} {
			for n, v := range pins {
				if selected != nil && !slices.Contains(selected, n) {
					continue
				}
				if err := visit(parent, n, v.Version, false); err != nil {
					return err
				}
			}
		}
		for _, n := range selected {
			if g.links[parent][n] == "" {
				return fmt.Errorf("missing %s in %s", n, dir)
			}
		}
		return nil
	}
	if err := workspace("apps/zcode-cli/packages/cli", nil); err != nil {
		return nil, err
	}
	if err := workspace(".", []string{"@types/node", "typescript", "tsx", "zod", "dotenv", "@zcode/shared", "@zcode/zcode-cua"}); err != nil {
		return nil, err
	}
	if err := workspace("apps/zcode-cli", []string{"@types/node", "typescript", "esbuild", "tsx", "dotenv", "proxy-agent"}); err != nil {
		return nil, err
	}
	return g, nil
}
func (a archive) file(cache string) string { return filepath.Join(cache, a.digest+".tgz") }

func (a archive) read(cache string) ([]byte, error) {
	f, err := os.Open(a.file(cache))
	if err != nil {
		return nil, fmt.Errorf("%s@%s: run ZCode preload: %w", a.name, a.version, err)
	}
	defer f.Close()
	return a.verify(f)
}

func (a archive) verify(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, 64<<20))
	if err != nil {
		return nil, err
	}
	if fmt.Sprintf("%x", sha512.Sum512(b)) != a.digest {
		return nil, fmt.Errorf("%s@%s failed lock integrity", a.name, a.version)
	}
	return b, nil
}

func (a archive) fetch(ctx context.Context, cache string) error {
	if _, err := os.Stat(a.file(cache)); err == nil {
		_, err := a.read(cache)
		return err
	}
	url := "https://registry.npmjs.org/" + a.name + "/-/" + path.Base(a.name) + "-" + a.version + ".tgz"
	client := http.Client{Timeout: time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("%s: %s", url, resp.Status)
	}
	b, err := a.verify(resp.Body)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(cache, ".preload-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	ce := f.Close()
	if err != nil {
		return err
	}
	if ce != nil {
		return ce
	}
	return os.Rename(f.Name(), a.file(cache))
}

func (g *graph) preload(ctx context.Context, cache string) error {
	if binmgr.Offline() {
		return fmt.Errorf("ZCode preload requires online mode")
	}
	if err := os.MkdirAll(cache, 0700); err != nil {
		return err
	}
	seen := map[string]bool{}
	var all []archive
	for _, a := range g.archives {
		if !seen[a.digest] {
			all = append(all, a)
			seen[a.digest] = true
		}
	}
	var wg sync.WaitGroup
	jobs := make(chan archive, len(all))
	for _, a := range all {
		jobs <- a
	}
	close(jobs)
	errs := make(chan error, len(all))
	for range 5 {
		wg.Go(func() {
			for a := range jobs {
				if err := a.fetch(ctx, cache); err != nil {
					errs <- err
					return
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	return <-errs
}

func id(key string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(key))) }
