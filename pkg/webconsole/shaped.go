// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/qiangli/yoke/pkg/shape/selfbin"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	_ "github.com/qiangli/yoke/git" // pure-Go file transport for local clones
	"github.com/qiangli/yoke/pkg/fleet"
	shapecore "github.com/qiangli/yoke/pkg/shape"
	"github.com/qiangli/yoke/pkg/shape/appserver"
	"github.com/qiangli/yoke/pkg/shape/boundary"
	"github.com/qiangli/yoke/pkg/shape/contain"
	"github.com/qiangli/yoke/pkg/shape/nodebuild"
	shape "github.com/qiangli/yoke/pkg/shape/state"
	shapeverify "github.com/qiangli/yoke/pkg/shape/verify"
	"github.com/qiangli/yoke/pkg/src"
	"github.com/qiangli/yoke/pkg/unit"
	"github.com/qiangli/yoke/pkg/unit/frontmatter"
)

// A shaped app is a versioned source tree the console serves itself: its
// public/ assets come from the requesting principal's active revision (the
// base revision when the principal has none, or there is no principal at
// all), and each api/<name>.md is a Bash# unit run once per request under
// bashy's guards with that principal's private data directory. A revision
// is just a commit; an app that declares a server in shaped.json gets one
// built and started per active revision instead (shaped_server.go).

// ShapeOptions configures shaped apps and the Shape panel. The zero value is
// the production configuration minus the shaping seams: without a Delegator
// the panel refuses to start a candidate, without a Verifier nothing can be
// approved.
type ShapeOptions struct {
	ProgramRunner  shapeverify.ProgramRunner
	ServiceRuntime shapecore.ServiceRuntime
	Track          func(context.Context, *shapecore.Candidate) error
	Notify         func(context.Context, shapecore.Notice) error
	Effects        func(ctx context.Context, workDir, rev string) ([]string, error)
	// Actor fields are supplied only by trusted local adapters, never request bodies.
	Actor           string
	RepresentedUser string
	Owner           string
	Scopes          *appserver.Scopes
	Tier            string
	Circle          string
	Groups          []string
	Email           string
	TrackingRoot    string
	// Client is the calling client of a gateway call, supplied only by the
	// trusted local adapter; the decision log attributes each line to it.
	Client string
	// Home is the Bashy home holding per-principal state. Empty = shape.Home().
	Home string
	// WorkRoot holds candidate workspaces. Empty = <Home>/shape-work. It is
	// deliberately outside every principal's private directory: the shaping
	// agent works there and must not find user data beside its checkout.
	WorkRoot string
	// Runner is the argv prefix that runs a Bash# body given as `-c BODY`.
	// Empty = {"bashy"}.
	Runner []string
	// Level is the containment for api units and previews. Empty = process:
	// bashy's guards (scrubbed env, effect cap, timeout, limits), which
	// every OS provides — shaping never requires a sandbox. A unit that
	// declares @sandbox() or a bare @sandbox line runs at
	// contain.LevelSandbox through bashy oci whatever Level says, and
	// setting LevelSandbox here routes every unit there. A sandbox bashy
	// oci cannot provide refuses (never downgrades).
	Level contain.Level
	// OCI routes sandbox runs; nil = contain.BashyOCI{} (`bashy oci run`).
	OCI contain.OCIRunner
	// APITimeout bounds one api unit run. Zero = 30s.
	APITimeout time.Duration
	// GoTool builds the server a shaped app declares in shaped.json
	// (shaped_server.go). Empty = "go" on PATH.
	GoTool string
	// NodeBuildRunner overrides the contained Node/Vite builder runner seam
	// (shaped_vite.go). Nil = nodebuild.DefaultRunner() (bashy oci).
	NodeBuildRunner nodebuild.Runner
	// NodeBuildImage overrides the digest-pinned Node build image.
	NodeBuildImage string
	// ServerIdle stops a shaped app server no request has used for this
	// long. Zero = 10m.
	ServerIdle time.Duration
	// UpstreamInterval controls polling for member copies (default 5m).
	// BASHY_SHAPE_UPSTREAM_INTERVAL_SECONDS overrides it.
	UpstreamInterval time.Duration
	// RepairMaxAttempts is the host bound on self-repair attempts per
	// incident. The app's shaped.json repair.max_attempts may only lower
	// it. Nil means DefaultMaxRepairAttempts (2); 0 records and reports the
	// incident without repairing; negative (RepairUnlimited) leaves the
	// count to the app and, where the app sets none, keeps trying until a
	// repair activates, is refused, or the incident closes.
	RepairMaxAttempts *int
	// RepairMaxWallTime bounds one incident's whole repair, on top of the
	// window each attempt has. Zero = DefaultRepairWallTime (60m).
	RepairMaxWallTime time.Duration
	Delegate          Delegator
	Verifier          Verifier
	Activator         Activator
}

func (o ShapeOptions) home() (string, error) {
	if o.Home != "" {
		return filepath.Abs(o.Home)
	}
	return shape.Home()
}

func (o ShapeOptions) workRoot() (string, error) {
	if o.WorkRoot != "" {
		return filepath.Abs(o.WorkRoot)
	}
	h, err := o.home()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, "shape-work"), nil
}

func (o ShapeOptions) runner() []string {
	if len(o.Runner) > 0 {
		return o.Runner
	}
	return []string{selfbin.Resolve("")}
}

// shapedApp is one shaped panel bound to its checkout.
type shapedApp struct {
	upstream                     string
	shaping                      *fleet.AppShaping
	scopes                       *appserver.Scopes
	owner                        string
	releasePath, releaseRevision string
	name                         string
	repo                         string
	opts                         ShapeOptions
	calls                        *callBroker
	servers                      *shapedServers
	// seed, when set, makes the checkout exist before it is opened: the
	// seam for an app whose base tree the host embeds (console_shaped.go).
	seed func() error
	// protected are tree-relative paths a revision may not override, drop
	// or add relative to its base (guardProtected). Nil for registered apps:
	// nothing inside an app's own tree is protected from its owner.
	protected []string
	// replay marks a repair probe (replayRepair): its serving errors are the
	// candidate failing the replay, not new incidents, so nothing is recorded.
	replay bool
	// mount is where the app's live pages sit, relative to the launcher's
	// base and with a trailing slash ("notes/"); "" for the launcher itself.
	// The common Genie button pairs a previewed page with its live one by it.
	mount string
	// label is what the launcher tile shows; Genie is told it beside the
	// name when it generates example wishes (shaped_suggest.go).
	label string
}

func (s *server) shapedApp(p Panel) *shapedApp {
	a := &shapedApp{releaseRevision: p.ReleaseRevision, name: p.Name, repo: p.ShapedSource, upstream: p.ShapedUpstream, shaping: p.Shaping, scopes: s.opts.Shape.Scopes, owner: s.opts.Shape.Owner, opts: s.opts.Shape, calls: &s.calls, servers: &s.servers, mount: panelMount(p.Path), label: p.Label}
	if home, err := a.srcHome(); err == nil {
		dir, err := src.ResolveLegacySource(home, a.name, a.repo)
		if err != nil {
			a.seed = func() error { return err }
		} else {
			a.repo = dir
		}
	}
	if p.Name == "bashy" && p.Shaping != nil && p.Shaping.Kind == "cli" {
		a.releasePath = selfbin.Resolve("")
		a.releaseRevision = src.ReleaseCommit()
	}
	return a
}

// panelMount is a panel's mount path as the Genie tag carries it: relative,
// trailing slash, "" for the root.
func panelMount(path string) string {
	m := strings.Trim(path, "/")
	if m == "" {
		return ""
	}
	return m + "/"
}

// store opens the principal's private state. principal must be non-empty.
func (a *shapedApp) store(principal string) (*shape.Store, error) {
	home, err := a.opts.home()
	if err != nil {
		return nil, err
	}
	svc := a.candidateService()
	return shape.OpenAt(home, a.name, svc.QueuePrincipal(svc.ActivationPrincipal(principal)))
}

func (a *shapedApp) open() (*gogit.Repository, error) {
	if a.seed != nil {
		if err := a.seed(); err != nil {
			return nil, fmt.Errorf("shaped app %s: seed source: %w", a.name, err)
		}
	}
	r, err := gogit.PlainOpen(a.repo)
	if err != nil {
		return nil, fmt.Errorf("shaped app %s: open source: %w", a.name, err)
	}
	return r, nil
}

// base is the app's shared revision: the checkout's HEAD.
func base(r *gogit.Repository) (*object.Commit, error) {
	ref, err := r.Head()
	if err != nil {
		return nil, err
	}
	return r.CommitObject(ref.Hash())
}

func resolveCommit(r *gogit.Repository, rev string) (*object.Commit, error) {
	h, err := r.ResolveRevision(plumbing.Revision(rev))
	if err != nil {
		return nil, err
	}
	return r.CommitObject(*h)
}

// active resolves the revision a request is served from. No principal means
// the base app, full stop. A recorded revision the checkout cannot resolve,
// or that the protected-path guard refuses, falls back to last-known-good,
// then to base — never to another principal's.
func (a *shapedApp) active(r *gogit.Repository, principal string) (*object.Commit, error) {
	b, err := base(r)
	if err != nil || principal == "" {
		return b, err
	}
	st, err := a.store(principal)
	if err != nil {
		return b, nil
	}
	state, err := st.Read()
	if err != nil {
		slog.Warn("shaped app: unreadable state, serving base", "app", a.name, "err", err)
		return b, nil
	}
	for _, rev := range []string{state.ActiveRevision, state.LastKnownGood} {
		if rev == "" {
			continue
		}
		c, err := resolveCommit(r, rev)
		if err != nil {
			continue
		}
		if err := a.guardProtected(r, c); err != nil {
			continue
		}
		return c, nil
	}
	return b, nil
}

// handler serves the app at its mount for the request's principal.
func (a *shapedApp) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		repo, err := a.open()
		if err != nil {
			http.Error(w, "shaped app source unavailable", http.StatusServiceUnavailable)
			return
		}
		principal, _ := PrincipalFromRequest(r)
		if c, dir, ok, err := a.appData(repo); err != nil {
			http.Error(w, "shaped app "+a.name+": "+err.Error(), http.StatusServiceUnavailable)
			return
		} else if ok {
			// One app-wide data directory: one process for every caller,
			// told who each caller is by the facet headers.
			a.serveTree(w, withFacet(r, a.facetFor(r, principal)), c, mountRel(r), "", dir)
			return
		}
		c, err := a.active(repo, principal)
		if err != nil {
			http.Error(w, "shaped app has no base revision", http.StatusServiceUnavailable)
			return
		}
		if principal == "" {
			// A declared server outlives the request, so an anonymous
			// caller's scratch directory belongs to the server (removed
			// when it stops), not to this request.
			if tree, terr := c.Tree(); terr == nil {
				if _, ok, _ := serverManifest(tree); ok {
					a.serveTree(w, r, c, mountRel(r), "", "")
					return
				}
			}
		}
		dataDir, cleanup, err := a.dataDir(principal)
		if err != nil {
			http.Error(w, "shaped app data unavailable", http.StatusServiceUnavailable)
			return
		}
		defer cleanup()
		if principal == osPrincipal(currentOSUser()) && principal != "" {
			if local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
				publicURL := (&url.URL{Scheme: "http", Host: local.String(), Path: "/" + a.mount}).String()
				r = r.WithContext(context.WithValue(r.Context(), appRuntimeURLKey{}, publicURL))
			}
		}
		a.serveTree(w, r, c, mountRel(r), principal, dataDir)
	})
}

// appData reports an app whose server declares "data": "app": it is served
// from the owner's active revision with the owner's data directory, whoever
// calls. ok is false for every other app.
func (a *shapedApp) appData(r *gogit.Repository) (*object.Commit, string, bool, error) {
	owner := a.ownerPrincipal()
	c, err := a.active(r, owner)
	if err != nil {
		return nil, "", false, nil
	}
	tree, err := c.Tree()
	if err != nil {
		return nil, "", false, nil
	}
	srv, ok, err := serverManifest(tree)
	if err != nil || !ok || srv.Data != appserver.DataApp {
		return nil, "", false, nil
	}
	if owner == "" {
		return nil, "", false, fmt.Errorf("server.data is %q but the console has no owner principal to keep the data", appserver.DataApp)
	}
	st, err := a.store(owner)
	if err != nil {
		return nil, "", false, err
	}
	dir, err := st.DataDir()
	return c, dir, err == nil, err
}

// dataDir is the principal's BASHY_APP_DATA. Without a principal the unit gets
// a fresh scratch directory that is removed after the request: base behavior,
// no persistence, and no way to reach anyone's data.
func (a *shapedApp) dataDir(principal string) (string, func(), error) {
	if principal == "" {
		d, err := os.MkdirTemp("", "shape-anon-*")
		if err != nil {
			return "", nil, err
		}
		return d, func() { _ = os.RemoveAll(d) }, nil
	}
	st, err := a.store(principal)
	if err != nil {
		return "", nil, err
	}
	d, err := st.DataDir()
	return d, func() {}, err
}

// mountRel is the request path below the app's mount, set by coopauth.Mount
// (which strips the prefix) or left whole by an un-mounted caller.
func mountRel(r *http.Request) string {
	return strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
}

// serveTree answers one request from commit c: api/<name> runs a unit, every
// other path is a public/ asset.
func (a *shapedApp) serveTree(w http.ResponseWriter, r *http.Request, c *object.Commit, rel, principal, dataDir string) {
	// Per-principal content behind one URL: no shared cache may keep it.
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Vary", "Cookie")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	tree, err := c.Tree()
	if err != nil {
		http.Error(w, "revision unreadable", http.StatusInternalServerError)
		return
	}
	srv, ok, err := serverManifest(tree)
	if err != nil {
		http.Error(w, "shaped app "+a.name+": "+err.Error(), http.StatusInternalServerError)
		return
	}
	if ok {
		a.serveServer(w, r, c, srv, principal, dataDir)
		return
	}
	if name, ok := strings.CutPrefix(rel, "api/"); ok {
		a.serveAPI(w, r, tree, name, principal, dataDir, c.Hash.String())
		return
	}
	if isViteTree(tree) {
		a.serveVite(w, r, c, tree, rel)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if rel == "" || strings.HasSuffix(r.URL.Path, "/") {
		rel = path.Join(rel, "index.html")
	}
	f, err := tree.File("public/" + rel)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	body, err := f.Contents()
	if err != nil {
		http.Error(w, "asset unreadable", http.StatusInternalServerError)
		return
	}
	ct := mime.TypeByExtension(path.Ext(rel))
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	if r.Method == http.MethodHead {
		return
	}
	out := []byte(body)
	if strings.HasSuffix(rel, ".html") {
		// Every page of every shaped app carries the common Genie button,
		// placed as the app's shaped.json says (genie.go).
		out = injectGenie(out, genieTagFor(r, a.name, a.mount, tree, geniePage(mountRel(r), r.URL.RawQuery), ""))
	}
	_, _ = w.Write(out)
}

const (
	apiBodyLimit   = 64 << 10
	apiOutputLimit = 1 << 20
)

// serveAPI runs api/<name>.md — a Bash# unit — once, contained, with the
// request in CGI-style environment variables and the response on stdout.
// baseRev is the served revision and "" for non-serving callers (the tidy
// command, cross-app calls), which keep the bare errors and record nothing.
func (a *shapedApp) serveAPI(w http.ResponseWriter, r *http.Request, tree *object.Tree, name, principal, dataDir, baseRev string) {
	if name == "" || strings.ContainsAny(name, "/\\") || strings.HasPrefix(name, ".") {
		http.NotFound(w, r)
		return
	}
	f, err := tree.File("api/" + name + ".md")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	doc, err := f.Contents()
	if err != nil {
		a.writeAPIError(w, name, principal, http.StatusInternalServerError, "unit unreadable", err.Error(), baseRev)
		return
	}
	body := unit.BashSharpBody(doc)
	if body == "" {
		http.NotFound(w, r)
		return
	}
	// The cap is the shaped-app ceiling; the effects are what the unit's
	// contract declares (an uncontracted unit defaults to read-only for
	// type: shapeware apps, and read+write for other apps). A unit
	// declaring more — network, exec, credentials — is refused before
	// it starts. Isolation is the unit's own request: @sandbox() — or a
	// bare @sandbox line — routes it to bashy oci; the app never sees how
	// the host provides it.
	effects := []string{"read", "write"}
	shapeware := a.isShapeware(tree)
	if shapeware {
		effects = []string{"read"}
	}
	level := a.opts.Level
	var declared boundary.Grants
	if c, cerr := unit.ReadContract(body); cerr != nil {
		// Fail closed: an unreadable contract whose text names @sandbox
		// may be asking for isolation we cannot see; never run it
		// unsandboxed.
		if mentionsSandboxRequest(body) {
			msg := "unit " + name + " may ask for a sandbox but its contract is unreadable: " + cerr.Error()
			a.writeAPIError(w, name, principal, http.StatusServiceUnavailable, msg, cerr.Error(), baseRev)
			return
		}
	} else {
		if len(c.EffectCap()) > 0 {
			effects = c.EffectCap()
		}
		if c.Sandbox {
			level = contain.LevelSandbox
		}
		declared = boundary.Grants{Read: c.Reads, Write: c.Writes, Programs: c.Runs}
	}
	// Outside its own data a unit has only what its Bash# declares AND the
	// principal granted at adoption; declaring more is the candidate
	// widening its own grants, refused before it starts.
	grants, err := a.admit(principal, declared)
	if err != nil {
		http.Error(w, "unit "+name+": "+err.Error(), http.StatusForbidden)
		return
	}
	reqBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, apiBodyLimit))
	if err != nil {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return
	}
	out, stderrTail, res, err := a.runUnit(r.Context(), dataDir, body, name, level, effects, shapeware, principal, grants, map[string]string{
		"REQUEST_METHOD":     r.Method,
		"QUERY_STRING":       r.URL.RawQuery,
		"CONTENT_TYPE":       r.Header.Get("Content-Type"),
		"BASHY_REQUEST_BODY": string(reqBody),
		"BASHY_APP":          a.name,
		"BASHY_PRINCIPAL":    principal,
	})
	if err != nil {
		var ee *contain.EffectError
		if errors.As(err, &ee) {
			http.Error(w, "unit "+name+" declares effects this app may not have: "+strings.Join(ee.Exceeded, ","), http.StatusForbidden)
			return
		}
		if errors.Is(err, contain.ErrUnavailable) {
			msg := "unit " + name + " could not run as it asked (a requested sandbox comes from bashy oci): " + err.Error()
			a.writeAPIError(w, name, principal, http.StatusServiceUnavailable, msg, stderrOr(stderrTail, err), baseRev)
			return
		}
		slog.Error("shaped app unit", "app", a.name, "unit", name, "err", err)
		a.writeAPIError(w, name, principal, http.StatusInternalServerError, "unit failed to run", stderrOr(stderrTail, err), baseRev)
		return
	}
	if res.ExitCode != 0 {
		a.writeAPIError(w, name, principal, http.StatusInternalServerError,
			fmt.Sprintf("unit %s failed (exit %d)", name, res.ExitCode), stderrTail, baseRev)
		return
	}
	if json.Valid(out) {
		w.Header().Set("Content-Type", "application/json")
	} else {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	}
	_, _ = w.Write(out)
}

// mentionsSandboxRequest reports whether body has a decorator-position
// @sandbox line: the first non-blank characters name @sandbox, followed by
// end of line, parens or whitespace. Quoted prose (echo '@sandbox') never
// matches; a heredoc line could, but that only matters for a body whose
// contract already failed to parse — refusing a broken unit is safe.
func mentionsSandboxRequest(body string) bool {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimLeft(line, " \t")
		if !strings.HasPrefix(line, "@sandbox") {
			continue
		}
		rest := line[len("@sandbox"):]
		if rest == "" || rest[0] == '(' || rest[0] == ' ' || rest[0] == '\t' || rest[0] == '\r' {
			return true
		}
	}
	return false
}

// stderrOr is the evidence for a failed run: the unit's stderr tail when it
// says anything, else the Go error.
func stderrOr(tail string, err error) string {
	if strings.TrimSpace(tail) != "" {
		return tail
	}
	return err.Error()
}

// runUnit runs one Bash# body under pkg/shape/contain with dataDir as its
// cwd and its BASHY_APP_DATA (and, in a sandbox, its only mount). Outside a
// sandbox the interpreter enforces the app data boundary (pkg/shape/boundary)
// it receives in $BASHY_APP_BOUNDARY, including the cross-app call endpoint.
//
// Besides stdout it returns the bounded tail of the unit's stderr, kept for
// incident evidence: it is drained fully so a chatty unit never blocks on a
// full pipe, and kept only as a tail so a runaway one cannot grow the server.
func (a *shapedApp) runUnit(ctx context.Context, dataDir, body, name string, level contain.Level, effects []string, shapeware bool, principal string, grants boundary.Grants, env map[string]string) ([]byte, string, contain.Result, error) {
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, "", contain.Result{}, err
	}
	defer pr.Close()
	er, ew, err := os.Pipe()
	if err != nil {
		return nil, "", contain.Result{}, err
	}
	defer er.Close()
	got := make(chan []byte, 1)
	go func() {
		b, _ := io.ReadAll(io.LimitReader(pr, apiOutputLimit))
		_, _ = io.Copy(io.Discard, pr)
		got <- b
	}()
	tail := &tailBuffer{max: incidentEvidenceLimit * 2}
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		_, _ = io.Copy(tail, er)
	}()
	finish := func() ([]byte, string) {
		_ = pw.Close()
		_ = ew.Close()
		out := <-got
		<-drained
		return out, tail.String()
	}
	set := map[string]string{shape.AppDataEnv: dataDir}
	for k, v := range env {
		set[k] = v
	}
	// Read-only applies to shapeware apps only; other apps keep their
	// existing read+write data access until reviewed (story bda57930).
	readOnly := shapeware && !slices.Contains(effects, "write")
	if level != contain.LevelSandbox {
		pol, revoke, err := a.policy(ctx, principal, dataDir, grants)
		if err != nil {
			out, serr := finish()
			return out, serr, contain.Result{}, err
		}
		defer revoke()
		pol.ReadOnly = readOnly
		v, err := boundary.Env(pol)
		if err != nil {
			out, serr := finish()
			return out, serr, contain.Result{}, err
		}
		set[boundary.EnvVar] = v
	}
	timeout := a.opts.APITimeout
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	capSpec := "read,write"
	if readOnly {
		capSpec = "read"
	}
	argv := append(append([]string(nil), a.opts.runner()...), "-c", body, "api/"+name)
	res, runErr := contain.Run(ctx, contain.Spec{
		Dir: dataDir, Argv: argv, Level: level, OCI: a.opts.OCI, Cap: capSpec, Effects: effects,
		EnvSet: set, Timeout: timeout, Stdout: pw, Stderr: ew,
	})
	out, serr := finish()
	return out, serr, res, runErr
}

// isShapeware reports whether the served revision or the app's base revision
// declares `type: shapeware` in SKILL.md frontmatter (checking base prevents a
// candidate from dropping SKILL.md to gain default write).
func (a *shapedApp) isShapeware(tree *object.Tree) bool {
	if isShapewareTree(tree) {
		return true
	}
	if a == nil || a.repo == "" {
		return false
	}
	r, err := gogit.PlainOpen(a.repo)
	if err != nil {
		return false
	}
	b, err := base(r)
	if err != nil {
		return false
	}
	bt, err := b.Tree()
	if err != nil {
		return false
	}
	return isShapewareTree(bt)
}

func isShapewareTree(tree *object.Tree) bool {
	if tree == nil {
		return false
	}
	f, err := tree.File("SKILL.md")
	if err != nil {
		return false
	}
	doc, err := f.Contents()
	if err != nil {
		return false
	}
	fm, err := frontmatter.Parse([]byte(doc))
	if err != nil || fm.YAMLErr != "" {
		return false
	}
	return fm.Type == "shapeware"
}
