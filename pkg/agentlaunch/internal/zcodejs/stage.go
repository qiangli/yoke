package zcodejs

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/qiangli/yoke/pkg/binmgr"
)

func extract(data []byte, dir string) error {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var total int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if h.Typeflag == tar.TypeDir {
			continue
		}
		prefix, name, ok := strings.Cut(h.Name, "/")
		if !ok || prefix == "" || prefix == ".." || !fs.ValidPath(name) || strings.ContainsAny(name, "\\:") || !filepath.IsLocal(name) || h.Typeflag != tar.TypeReg {
			return fmt.Errorf("invalid source entry %q", h.Name)
		}
		total += h.Size
		if total > 256<<20 {
			return fmt.Errorf("oversize archive")
		}
		dst := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
			return err
		}
		f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644|fs.FileMode(h.Mode&0111))
		if err != nil {
			return err
		}
		_, err = io.Copy(f, tr)
		ce := f.Close()
		if err != nil {
			return err
		}
		if ce != nil {
			return ce
		}
	}
}

// Install populates an empty ZCode checkout. In offline mode the input
// directory may be read-only. Do not overwrite an existing dependency tree.
func Install(ctx context.Context, root, cache string) error {
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	g, err := readGraph(root)
	if err != nil {
		return err
	}
	if !binmgr.Offline() {
		if err := g.preload(ctx, cache); err != nil {
			return err
		}
	}
	return g.stage(ctx, root, cache)
}

func link(from, to string) error {
	if err := os.MkdirAll(filepath.Dir(from), 0755); err != nil {
		return err
	}
	rel, err := filepath.Rel(filepath.Dir(from), to)
	if err != nil {
		return err
	}
	return os.Symlink(rel, from)
}

func (g *graph) stage(ctx context.Context, root, cache string) error {
	dir, err := os.MkdirTemp(root, ".zcode-stage-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	modules := func(key string) string {
		if rel, ok := strings.CutPrefix(key, "workspace:"); ok {
			return filepath.Join(dir, rel, "node_modules")
		}
		return filepath.Join(dir, "node_modules", ".sources", id(key), "node_modules")
	}
	pkgdir := func(key string) string {
		if rel, ok := strings.CutPrefix(key, "workspace:"); ok {
			return filepath.Join(dir, rel)
		}
		return filepath.Join(modules(key), g.archives[key].name)
	}
	var moves [][2]string
	for key := range g.links {
		rel, ok := strings.CutPrefix(key, "workspace:")
		if !ok {
			continue
		}
		workspace := filepath.Join(root, rel)
		physical, err := filepath.EvalSymlinks(workspace)
		if err != nil {
			return err
		}
		if physical != workspace {
			return fmt.Errorf("workspace is not canonical: %s", workspace)
		}
		dest := filepath.Join(workspace, "node_modules")
		if _, err := os.Lstat(dest); !os.IsNotExist(err) {
			return fmt.Errorf("need a clean ZCode checkout without %s", dest)
		}
		if err := os.MkdirAll(modules(key), 0755); err != nil {
			return err
		}
		moves = append(moves, [2]string{modules(key), dest})
	}
	for key, a := range g.archives {
		if err := ctx.Err(); err != nil {
			return err
		}
		data, err := a.read(cache)
		if err != nil {
			return err
		}
		if err := extract(data, pkgdir(key)); err != nil {
			return fmt.Errorf("extract %s: %w", key, err)
		}
		if b, ok := g.patches[key]; ok {
			if err := applyPatch(pkgdir(key), b); err != nil {
				return fmt.Errorf("patch %s: %w", key, err)
			}
		}
	}
	for parent, links := range g.links {
		for name, key := range links {
			if err := link(filepath.Join(modules(parent), name), pkgdir(key)); err != nil {
				return err
			}
			if strings.HasPrefix(parent, "workspace:") {
				switch name {
				case "typescript":
					if err := link(filepath.Join(modules(parent), ".bin/tsc"), filepath.Join(pkgdir(key), "bin/tsc")); err != nil {
						return err
					}
				case "vite":
					if err := link(filepath.Join(modules(parent), ".bin/vite"), filepath.Join(pkgdir(key), "bin/vite.js")); err != nil {
						return err
					}
				}
			}
		}
	}
	for i, m := range moves {
		if err := os.Rename(m[0], m[1]); err != nil {
			for _, prior := range moves[:i] {
				_ = os.Rename(prior[1], prior[0])
			}
			return err
		}
	}
	return nil
}
