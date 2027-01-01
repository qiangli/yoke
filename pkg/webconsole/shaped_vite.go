// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/qiangli/yoke/pkg/artifact"
	"github.com/qiangli/yoke/pkg/hostguard"
	"github.com/qiangli/yoke/pkg/shape/contain"
	"github.com/qiangli/yoke/pkg/shape/nodebuild"
)

// A brought-in Vite shaped app has package.json (declaring vite) and root
// index.html, with no public/ folder and no Go server manifest. Its active
// revision is built through the shared contained builder (pkg/shape/nodebuild
// over bashy oci) into <home>/shape-cache/<app>/<tree>/dist and served with
// SPA index.html fallback and Cache-Control: no-store. After `shape undo`,
// ActiveRevision flips back and serveTree serves the prior revision's cached
// dist/ keyed by c.TreeHash with no manual rebuild.

type viteBuild struct {
	done chan struct{}
	dir  string
	err  error
	at   time.Time
}

// isViteTree reports whether tree is a Vite web app that needs a contained
// Node build instead of serving public/ directly: it has package.json declaring
// vite and a root index.html, and no public/ asset tree.
func isViteTree(tree *object.Tree) bool {
	if tree == nil {
		return false
	}
	if _, err := tree.Tree("public"); err == nil {
		return false
	}
	if _, err := tree.File("index.html"); err != nil {
		return false
	}
	f, err := tree.File("package.json")
	if err != nil {
		return false
	}
	body, err := f.Contents()
	if err != nil {
		return false
	}
	var pkg struct {
		Scripts         map[string]string `json:"scripts"`
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if err := json.Unmarshal([]byte(body), &pkg); err != nil {
		return false
	}
	if pkg.Dependencies["vite"] != "" || pkg.DevDependencies["vite"] != "" {
		return true
	}
	return strings.Contains(pkg.Scripts["build"], "vite")
}

func viteCacheKey(c *object.Commit) string {
	if artifact.IsSealed("") {
		return c.TreeHash.String() + "-sealed"
	}
	return c.TreeHash.String()
}

func (a *shapedApp) viteDistDir(c *object.Commit) (string, error) {
	home, err := a.opts.home()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "shape-cache", a.name, viteCacheKey(c), "dist"), nil
}

func viteDistCached(distDir string) bool {
	st, err := os.Lstat(filepath.Join(distDir, "index.html"))
	return err == nil && st.Mode().IsRegular()
}

// buildVite returns the cached dist/ directory for c's tree, building it once
// through the shared contained nodebuild builder. A cached tree is reused
// without rebuilding (so `shape undo` immediately serves the earlier version).
func (s *shapedServers) buildVite(ctx context.Context, a *shapedApp, c *object.Commit) (string, error) {
	distDir, err := a.viteDistDir(c)
	if err != nil {
		return "", err
	}
	if viteDistCached(distDir) {
		return distDir, nil
	}
	key := a.name + "\x00" + viteCacheKey(c)
	s.mu.Lock()
	if s.viteBuilds == nil {
		s.viteBuilds = map[string]*viteBuild{}
	}
	b, ok := s.viteBuilds[key]
	if ok {
		select {
		case <-b.done:
			if b.err != nil && (errors.Is(b.err, contain.ErrUnavailable) || time.Since(b.at) > serverBuildRetry) {
				ok = false
			} else if b.err == nil && !viteDistCached(b.dir) {
				ok = false
			}
		default:
		}
	}
	if !ok {
		b = &viteBuild{done: make(chan struct{})}
		s.viteBuilds[key] = b
		s.mu.Unlock()
		b.dir, b.err = a.runViteBuild(ctx, c, distDir)
		b.at = time.Now()
		close(b.done)
	} else {
		s.mu.Unlock()
	}
	select {
	case <-b.done:
		return b.dir, b.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (a *shapedApp) runViteBuild(ctx context.Context, c *object.Commit, distDir string) (string, error) {
	if viteDistCached(distDir) {
		return distDir, nil
	}
	tree, err := c.Tree()
	if err != nil {
		return "", err
	}
	home, err := a.opts.home()
	if err != nil {
		return "", err
	}
	work, err := os.MkdirTemp("", "shape-vite-src-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(work)
	if err := extractViteTree(tree, work); err != nil {
		return "", fmt.Errorf("extract revision: %w", err)
	}
	viteBase := "./"
	if a.mount != "" {
		viteBase = "/" + a.mount
	}
	_, err = nodebuild.Build(ctx, nodebuild.Spec{
		SrcDir:       work,
		CacheRoot:    filepath.Join(home, "shape-cache", "npm-deps"),
		OutDir:       distDir,
		ViteBase:     viteBase,
		AllowInstall: true,
		AppName:      a.name,
		Image:        a.opts.NodeBuildImage,
		Runner:       a.opts.NodeBuildRunner,
	})
	if err != nil {
		return "", err
	}
	return distDir, nil
}

// extractViteTree writes a revision's regular files under dst, skipping
// symlinks, submodules, node_modules, and .env* secret files.
func extractViteTree(tree *object.Tree, dst string) error {
	return tree.Files().ForEach(func(f *object.File) error {
		if f.Mode != filemode.Regular && f.Mode != filemode.Executable && f.Mode != filemode.Deprecated {
			return nil
		}
		rel := path.Clean(f.Name)
		if path.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, "../") {
			return fmt.Errorf("unsafe path %q", f.Name)
		}
		if rel == "node_modules" || strings.HasPrefix(rel, "node_modules/") {
			return nil
		}
		if nodebuild.IsSecretEnvFile(rel) {
			return nil
		}
		p := filepath.Join(dst, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		rd, err := f.Reader()
		if err != nil {
			return err
		}
		defer rd.Close()
		mode := os.FileMode(0o644)
		if f.Mode == filemode.Executable {
			mode = 0o755
		}
		out, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err != nil {
			return err
		}
		_, cerr := io.Copy(out, rd)
		if err := out.Close(); cerr == nil {
			cerr = err
		}
		return cerr
	})
}

// serveVite builds (or reuses cached) dist/ for commit c and serves assets with
// SPA index.html fallback and genie.js injection.
func (a *shapedApp) serveVite(w http.ResponseWriter, r *http.Request, c *object.Commit, tree *object.Tree, rel string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if a.servers == nil {
		http.Error(w, "shaped app Vite builds are not available on this console", http.StatusServiceUnavailable)
		return
	}
	distDir, err := a.servers.buildVite(r.Context(), a, c)
	if err != nil {
		if errors.Is(err, contain.ErrUnavailable) {
			http.Error(w, "shaped app "+a.name+": "+err.Error(), http.StatusServiceUnavailable)
			return
		}
		http.Error(w, "shaped app "+a.name+": Vite build failed for revision "+short(c.Hash.String())+":\n"+err.Error(), http.StatusInternalServerError)
		return
	}
	root, err := os.OpenRoot(distDir)
	if err != nil {
		http.Error(w, "built assets unavailable", http.StatusInternalServerError)
		return
	}
	defer root.Close()

	served := rel
	if served == "" || strings.HasSuffix(r.URL.Path, "/") {
		served = path.Join(served, "index.html")
	}
	served = strings.TrimPrefix(path.Clean("/"+served), "/")
	body, err := readRootRegularFile(root, served)
	if err != nil {
		// SPA fallback: serve index.html for client-side routes.
		served = "index.html"
		body, err = readRootRegularFile(root, served)
		if err != nil {
			http.NotFound(w, r)
			return
		}
	}
	ct := mime.TypeByExtension(path.Ext(served))
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	if r.Method == http.MethodHead {
		return
	}
	if strings.HasSuffix(served, ".html") {
		body = injectGenie(body, genieTagFor(r, a.name, a.mount, tree, geniePage(mountRel(r), r.URL.RawQuery), ""))
	}
	_, _ = w.Write(body)
}

func readRootRegularFile(root *os.Root, rel string) ([]byte, error) {
	if rel == "" || rel == "." || strings.Contains(rel, "..") {
		return nil, os.ErrNotExist
	}
	f, err := root.Open(filepath.FromSlash(rel))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return nil, os.ErrNotExist
	}
	return io.ReadAll(f)
}

// appRunOptions configures runApp (used by `bashy app run APP` and tests).
type appRunOptions struct {
	Options       Options
	Port          int
	Yes           bool
	In            io.Reader
	Out           io.Writer
	GOOS          string // empty = runtime.GOOS
	PrepareEngine func(ctx context.Context, image string, probe nodebuild.ProbeResult, out io.Writer) error
	OnReady       func(url string) // optional test hook called once listening
}

// runApp builds the active revision of a registered shaped app (asking once
// before any large container/image download unless Yes is set) and serves it on
// 127.0.0.1 only behind hostguard and the console's auth gate.
func runApp(ctx context.Context, appName string, cfg appRunOptions) error {
	if ctx == nil {
		ctx = context.Background()
	}
	out := cfg.Out
	if out == nil {
		out = io.Discard
	}
	in := cfg.In
	if in == nil {
		in = strings.NewReader("")
	}
	goos := cfg.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	if cfg.Port < 0 || cfg.Port > 65535 {
		return fmt.Errorf("app run: invalid --port %d (want 0-65535)", cfg.Port)
	}

	opts := cfg.Options
	opts.Ctx = ctx
	opts.WarmBoard = false
	panels := opts.Panels
	if panels == nil {
		panels = Discover()
		opts.Panels = panels
	}
	var target *Panel
	for i := range panels {
		if panels[i].Name == appName {
			target = &panels[i]
			break
		}
	}
	if target == nil {
		return fmt.Errorf("app run: app %q is not registered (register it with `bashy app add %s --type shaped --source DIR`)", appName, appName)
	}
	if target.ShapedSource == "" {
		return fmt.Errorf("app run: app %q is not a shaped app", appName)
	}

	console, raw, closer, err := newHandler(opts)
	if err != nil {
		return err
	}
	defer func() { _ = closer() }()

	app := console.shapedApp(*target)
	repo, err := app.open()
	if err != nil {
		return err
	}
	principal := osPrincipal(currentOSUser())
	activeCommit, err := app.active(repo, principal)
	if err != nil {
		return fmt.Errorf("app run: resolve active revision for %s: %w", appName, err)
	}
	tree, err := activeCommit.Tree()
	if err != nil {
		return fmt.Errorf("app run: read revision tree: %w", err)
	}
	if _, hasSrv, _ := serverManifest(tree); !hasSrv && isViteTree(tree) {
		distDir, err := app.viteDistDir(activeCommit)
		if err != nil {
			return err
		}
		if !viteDistCached(distDir) {
			image, _, err := nodebuild.ResolveImage(opts.Shape.NodeBuildImage)
			if err != nil {
				return err
			}
			runner := opts.Shape.NodeBuildRunner
			if runner == nil {
				runner = nodebuild.DefaultRunner()
			}
			probe, err := runner.Probe(ctx, image)
			if err != nil {
				return &contain.UnavailableError{
					Level:  contain.LevelSandbox,
					Reason: nodebuild.UnavailableFix(goos, err.Error()),
				}
			}
			if need := nodebuild.EstimatedDownloadBytes(goos, probe.EngineReady, probe.ImageCached); need > 0 {
				summary := nodebuild.DownloadSummary(goos, probe.EngineReady, probe.ImageCached)
				fmt.Fprintf(out, "bashy app run %s: container build requires %s.\n", appName, summary)
				if !cfg.Yes {
					fmt.Fprint(out, "Proceed with download? [y/N] ")
					line, _ := bufio.NewReader(in).ReadString('\n')
					ans := strings.ToLower(strings.TrimSpace(line))
					if ans != "y" && ans != "yes" {
						return fmt.Errorf("app run: download cancelled (%s); re-run with --yes to approve", summary)
					}
				}
				prepare := cfg.PrepareEngine
				if prepare == nil {
					prepare = func(ctx context.Context, img string, p nodebuild.ProbeResult, w io.Writer) error {
						return nodebuild.PrepareEngine(ctx, "", img, p, w)
					}
				}
				if err := prepare(ctx, image, probe, out); err != nil {
					return err
				}
			}
			if _, err := app.servers.buildVite(ctx, app, activeCommit); err != nil {
				return fmt.Errorf("app run: %w", err)
			}
		}
	}

	// Loopback only: never bind off-loopback.
	bindAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.Port))
	ln, err := net.Listen("tcp", bindAddr)
	if err != nil {
		return fmt.Errorf("app run: listen %s: %w", bindAddr, err)
	}
	defer ln.Close()

	h := hostguard.Wrap(guardOptions(append(opts.Names, "127.0.0.1")), raw)
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}

	appURL := "http://" + ln.Addr().String() + "/" + app.mount
	fmt.Fprintf(out, "bashy app run %s: %s\n", appName, appURL)
	if cfg.OnReady != nil {
		go cfg.OnReady(appURL)
	}

	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
