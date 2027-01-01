// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/qiangli/yoke/pkg/coopauth"
	shapecore "github.com/qiangli/yoke/pkg/shape"
	"github.com/qiangli/yoke/pkg/shape/appserver"
	shapeverify "github.com/qiangli/yoke/pkg/shape/verify"
)

// The Shape panel: a principal types a request, a candidate workspace is
// prepared from THEIR current revision, the shaping agent works there, the
// result becomes one candidate commit, the principal previews it in isolation,
// a verifier judges it, and the principal approves (activation) or rejects
// (the workspace is removed). Every step addresses one principal's candidates
// only; another principal's candidate is simply not found.

type Delegator = shapecore.Delegator
type DelegateRequest = shapecore.DelegateRequest
type DelegateResult = shapecore.DelegateResult
type Verifier = shapecore.Verifier
type VerifyRequest = shapecore.VerifyRequest
type Verdict = shapecore.Verdict

// productionVerifier is the console's trusted verifier. Tests may supply a
// runner, but production leaves it nil so verify.Run uses TrustedRunner.
type productionVerifier struct {
	home   string
	runner shapeverify.Runner
}

// VerifyRunner exposes the check runner approvals verify through, so
// history restores seal through the same runner as approvals.
func (v productionVerifier) VerifyRunner() shapeverify.Runner { return v.runner }

func (v productionVerifier) Verify(ctx context.Context, req VerifyRequest) (Verdict, error) {
	return (shapecore.ProductionVerifier{Home: v.home, Runner: v.runner}).Verify(ctx, req)
}

type Activator = shapecore.Activator
type ActivateRequest = shapecore.ActivateRequest

// productionActivator imports the verified candidate into the canonical src
// checkout, then delegates the per-principal switch to pkg/src. The src gate
// reads the sealed verifier evidence again; the Verdict received over HTTP is
// never itself authority to activate.
type productionActivator struct {
	home string
	mu   sync.Mutex
}

func (a *productionActivator) Activate(ctx context.Context, req ActivateRequest) error {
	return (&shapecore.ProductionActivator{Home: a.home}).Activate(ctx, req)
}

func productionShapeOptions() ShapeOptions {
	return ShapeOptions{Verifier: productionVerifier{}, Activator: &productionActivator{}}
}

// Candidate statuses.
const (
	candRunning  = "running"
	candReady    = "ready"
	candVerified = "verified"
	candRejected = "rejected"
	candFailed   = "failed"
	candApproved = "approved"
	// candRequested is a wish filed from a protected page: recorded for the
	// maintainers, never built — there is no workspace and no revision.
	candRequested = "requested"
)

// candKindRequest marks a filed request (Candidate.Kind).
const candKindRequest = shapecore.KindRequest
const candKindRepair = shapecore.KindRepair

// Candidate is the metadata record of one shaping attempt.
type Candidate struct {
	SupersededBy        string                    `json:"superseded_by,omitempty"`
	Publication         *shapecore.Publication    `json:"publication,omitempty"`
	Why                 string                    `json:"why,omitempty"`
	Expect              string                    `json:"expect,omitempty"`
	Source              shapecore.Source          `json:"source,omitempty,omitzero"`
	ActivationPrincipal string                    `json:"activation_principal,omitempty"`
	ArtifactPath        string                    `json:"artifact_path,omitempty"`
	ProgramPolicy       string                    `json:"program_policy,omitempty"`
	ProgramPreview      *shapecore.ProgramPreview `json:"program_preview,omitempty"`
	Actor               string                    `json:"actor,omitempty"`
	RepresentedUser     string                    `json:"represented_user,omitempty"`
	Scope               string                    `json:"scope,omitempty"`
	AppKind             string                    `json:"app_kind,omitempty"`
	Story               string                    `json:"story,omitempty"`
	Todo                string                    `json:"todo,omitempty"`
	TrackingItem        string                    `json:"tracking_item,omitempty"`
	TrackingRoot        string                    `json:"tracking_root,omitempty"`
	Workspace           string                    `json:"workspace,omitempty"`
	Artifact            string                    `json:"artifact,omitempty"`

	ID        string `json:"id"`
	App       string `json:"app"`
	Principal string `json:"principal"`
	Request   string `json:"request"`
	// Page and Element are where the wish was made: the page/route within
	// the app and, when the person pointed at one, a short description of
	// the element. Context for the agent and the reviewer; the wish still
	// targets the whole app.
	Page    string `json:"page,omitempty"`
	Element string `json:"element,omitempty"`
	// Kind is "request" for a wish filed from a protected page.
	Kind     string           `json:"kind,omitempty"`
	Status   string           `json:"status"`
	Error    string           `json:"error,omitempty"`
	BaseRev  string           `json:"base_rev,omitempty"`
	Rev      string           `json:"rev,omitempty"`
	Agent    string           `json:"agent,omitempty"`
	Identity string           `json:"agent_identity,omitempty"`
	Receipt  string           `json:"agent_receipt,omitempty"`
	Coverage *CoverageSummary `json:"coverage,omitempty"`
	// Next is Genie's two or three likely follow-up wishes (the NEXT: lines
	// of its answer, shaped_suggest.go): stored with the version as
	// Shape-Next trailers of its commit and shown as the wish form's
	// placeholder on the next panel open — no model call then.
	Next               []string                      `json:"next,omitempty"`
	Verdict            *Verdict                      `json:"verdict,omitempty"`
	DatabaseChange     *shapecore.DatabaseChange     `json:"database_change,omitempty"`
	DatabaseAcceptance *shapecore.DatabaseAcceptance `json:"database_acceptance,omitempty"`
	DatabaseScope      string                        `json:"database_scope,omitempty"`
	// NewApp is set, with Status "new_app", when Genie read the wish as
	// "make a separate new app" and the server made it (shaped_newapp.go).
	NewApp *NewApp `json:"new_app,omitempty"`
	// Deciding is true on a filed request while Genie reads it for that
	// intent; it ends with NewApp set or with the request simply filed.
	Deciding bool      `json:"deciding,omitempty"`
	Created  time.Time `json:"created"`
	// BuildLine and ApproveBlocked are shape.Service.BuildApproval's answer,
	// filled on the way out to the page.
	BuildLine      string `json:"build_line,omitempty"`
	ApproveBlocked string `json:"approve_blocked,omitempty"`
}

func (a *shapedApp) withBuildApproval(c Candidate) Candidate {
	c.BuildLine, c.ApproveBlocked = a.candidateService().BuildApproval(coreCandidate(c))
	return c
}

// CoverageSummary is the agent's account of the request, not a verifier verdict.
type CoverageSummary struct {
	Covered    []string `json:"covered"`
	NotCovered []string `json:"not_covered"`
}

// parseCoverageSummary keeps only the final, explicitly labeled coverage list.
// Missing sections leave older or nonconforming delegate output without a summary.
func parseCoverageSummary(output string) *CoverageSummary {
	v := shapecore.ParseCoverage(output)
	if v == nil {
		return nil
	}
	return &CoverageSummary{Covered: v.Covered, NotCovered: v.NotCovered}
}

// shapeHub serializes candidate metadata writes and tracks running agents.
type shapeHub struct {
	mu sync.Mutex
	wg sync.WaitGroup
	// saving marks the draft directories a Save is verifying (shaped_draft.go):
	// no wish, undo, redo or cancel lands on a draft while the verifier
	// judges it. In-memory on purpose: a crash mid-save leaves no stuck flag.
	saving map[string]bool
	// suggestions is the cached copy of the last example wishes shown
	// (shaped_suggest.go), keyed per (app, principal, page); its own lock.
	suggestMu   sync.Mutex
	suggestions map[suggestKey][]string
}

// principalKey is a filesystem-safe, non-reversible directory name: workspace
// paths do not reveal who the principal is.
func principalKey(principal string) string {
	sum := sha256.Sum256([]byte(principal))
	return hex.EncodeToString(sum[:12])
}

func (a *shapedApp) candidatesDir(principal string) (string, error) {
	root, err := a.opts.workRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, a.name, principalKey(a.candidateService().QueuePrincipal(principal))), nil
}

func validCandidateID(id string) bool {
	if len(id) != 16 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func (a *shapedApp) candidateDir(principal, id string) (string, error) {
	if !validCandidateID(id) {
		return "", fs.ErrNotExist
	}
	d, err := a.candidatesDir(principal)
	if err != nil {
		return "", err
	}
	return filepath.Join(d, id), nil
}

func (a *shapedApp) loadCandidate(principal, id string) (Candidate, string, error) {
	return a.loadCandidateFor(a.caller(principal), id)
}

func (a *shapedApp) loadCandidateFor(caller shapecore.Caller, id string) (Candidate, string, error) {
	dir, err := a.candidateDir(caller.Principal, id)
	if err != nil {
		return Candidate{}, "", err
	}
	b, err := os.ReadFile(filepath.Join(dir, "candidate.json"))
	if err != nil {
		return Candidate{}, "", err
	}
	var c Candidate
	if err := json.Unmarshal(b, &c); err != nil {
		return Candidate{}, "", err
	}
	ok, err := a.candidateService().CanAccessCandidate(caller, coreCandidate(c))
	if err != nil {
		return Candidate{}, "", err
	}
	if !ok {
		return Candidate{}, "", fs.ErrNotExist
	}
	if c.Rev != "" && c.BaseRev != "" {
		if c.DatabaseScope == "" {
			c.DatabaseScope = shapeverify.MigrationDetectionLimitation
		}
		if c.DatabaseChange == nil {
			work := filepath.Join(dir, "work")
			if _, err := os.Stat(filepath.Join(work, ".git")); err != nil {
				work = a.repo
			}
			if dc, err := shapecore.InspectDatabaseChange(work, c.BaseRev, c.Rev); err == nil && dc != nil {
				c.DatabaseChange = dc
			}
		}
	}
	return c, dir, nil
}

func saveCandidate(dir string, c Candidate) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, ".candidate.json.tmp")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "candidate.json"))
}

func (a *shapedApp) listCandidates(caller shapecore.Caller) []Candidate {
	d, err := a.candidatesDir(caller.Principal)
	if err != nil {
		return nil
	}
	ents, _ := os.ReadDir(d)
	out := []Candidate{}
	for _, e := range ents {
		if c, _, err := a.loadCandidateFor(caller, e.Name()); err == nil {
			out = append(out, a.withBuildApproval(c))
		}
	}
	return out
}

// wish is what a person asks for: the request and where they asked it.
type wish struct {
	source  shapecore.Source // Set by the trigger, never read from the request body.
	Story   string           `json:"story,omitempty"`
	Todo    string           `json:"todo,omitempty"`
	Request string           `json:"request"`
	Page    string           `json:"page"`
	Element string           `json:"element"`
	// Protected is set by the common Genie button on a protected page: the
	// wish is filed as a request instead of building a candidate.
	Protected bool `json:"protected"`
	// operator is the admission the wish arrived with: an operator session
	// (not a paired device) may have a new app made from a wish, exactly
	// as it alone could post to the New-app API. Never read from the body.
	operator bool
	// first marks the wish re-run on a new app as its first step: the
	// brief says so, and a NEW-APP answer is not acted on there.
	first bool
}

const (
	wishRequestLimit = 16 << 10
	wishContextLimit = 512
)

// readWish decodes the wish a shaping request carries. The request text is
// required; the context is bounded and unknown fields are refused.
func readWish(w http.ResponseWriter, r *http.Request) (wish, bool) {
	var in wish
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, wishRequestLimit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || strings.TrimSpace(in.Request) == "" {
		http.Error(w, "send {\"request\": \"what should change\"} (optionally page, element, protected)", http.StatusBadRequest)
		return wish{}, false
	}
	if in.Story != "" && in.Todo != "" {
		http.Error(w, "choose story or todo", http.StatusBadRequest)
		return wish{}, false
	}
	in.Request = strings.TrimSpace(in.Request)
	in.Page = clipContext(in.Page)
	in.Element = clipContext(in.Element)
	return in, true
}

func clipContext(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > wishContextLimit {
		s = s[:wishContextLimit]
	}
	return s
}

// shapingTask is the agent's instruction. The request is quoted as data and
// the app content is declared untrusted: the files the agent will read may
// contain text that looks like instructions, and none of it is.
func shapingTask(app, request string) string {
	return shapingTaskFor(app, wish{Request: request})
}

// shapingTaskFor is shapingTask with the wish's context.
func shapingTaskFor(app string, w wish) string {
	return shapingTaskWithLedger(app, w, "")
}

func shapingTaskWithLedger(app string, w wish, ledger string) string {
	return shapecore.BriefWithExtra(app, shapecore.Wish{Request: w.Request, Page: w.Page, Element: w.Element}, newAppBrief(w.first)+ledger)
}

// ShapingBrief returns the instruction brief built for the shaping agent.
func ShapingBrief(app, request string) string {
	return shapingTask(app, request)
}

// startCandidate records a candidate and runs the agent in the background.
func (s *server) startCandidate(a *shapedApp, principal string, w wish) (Candidate, error) {
	return s.startCandidateFor(a, a.caller(principal), w)
}

func (s *server) startCandidateFor(a *shapedApp, caller shapecore.Caller, w wish) (Candidate, error) {
	if a.opts.Delegate == nil {
		return Candidate{}, errors.New("no shaping agent is configured on this console")
	}
	v, e := a.candidateService().Begin(s.opts.Ctx, caller, shapecore.Wish{Request: w.Request, Page: w.Page, Element: w.Element, Story: w.Story, Todo: w.Todo, Source: w.source, TrackingRoot: a.opts.TrackingRoot})
	if e != nil {
		return Candidate{}, e
	}
	c := webCandidate(v)
	dir, e := a.candidateDir(caller.Principal, c.ID)
	if e != nil {
		return c, e
	}
	s.shapes.wg.Add(1)
	go func() { defer s.shapes.wg.Done(); s.runCandidate(a, dir, c, w.operator) }()
	return c, nil
}

// fileRequest records a wish made from a protected page as a request: the
// Shape page lists it for the maintainers and nothing is built on this app.
// The page and element say what it is about. Genie still reads the wish
// once, in the background, for one thing only — whether it asks for a
// separate new app (shaped_newapp.go) — because a new app is not the
// protected page; the record says so (Deciding) until it has answered.
func (s *server) fileRequest(a *shapedApp, principal string, w wish) (Candidate, error) {
	c, dir, err := a.recordWish(principal, w, candRequested, candKindRequest)
	if err != nil {
		return c, err
	}
	if a.opts.Delegate == nil || !w.operator {
		return c, nil
	}
	c.Deciding = true
	if err := saveCandidate(dir, c); err != nil {
		return c, err
	}
	s.shapes.wg.Add(1)
	go func() {
		defer s.shapes.wg.Done()
		s.readIntent(a, dir, c)
	}()
	return c, nil
}

// readIntent is the background half of a filed request: Genie reads the
// wish in a scratch clone of the principal's version — never a workspace
// of the request, which has none — under a brief that permits no change,
// and a NEW-APP answer makes the app as it would from a live page. Any
// other answer leaves the request filed as it was; an agent that could
// not be asked is logged, not held against the request.
func (s *server) readIntent(a *shapedApp, dir string, c Candidate) {
	ctx := s.opts.Ctx
	settle := func(na *NewApp, err error) {
		_, _ = a.candidateService().Update(ctx, a.caller(c.Principal), c.ID, func(record *shapecore.Candidate, _ string) error {
			c.Deciding = false
			if err != nil {
				c.Error = err.Error()
			}
			if na != nil {
				c.NewApp, c.Status = na, candNewApp
			}
			*record = coreCandidate(c)
			return nil
		})
	}
	skip := func(err error) {
		slog.Warn("shape: filed request not read for intent", "app", a.name, "err", err)
		settle(nil, nil)
	}
	repo, err := a.open()
	if err != nil {
		skip(err)
		return
	}
	from, err := a.active(repo, c.Principal)
	if err != nil {
		skip(err)
		return
	}
	scratch, err := os.MkdirTemp(filepath.Dir(dir), "intent-*")
	if err != nil {
		skip(err)
		return
	}
	defer os.RemoveAll(scratch)
	work := filepath.Join(scratch, "work")
	wr, err := cloneAt(ctx, a.repo, work, from.Hash.String())
	if err != nil {
		skip(fmt.Errorf("prepare scratch clone: %w", err))
		return
	}
	w := wish{Request: c.Request, Page: c.Page, Element: c.Element, operator: true}
	res, err := a.opts.Delegate.Delegate(ctx, DelegateRequest{Dir: work, Task: intentTaskFor(a.name, w)})
	if err != nil {
		skip(fmt.Errorf("shaping agent: %w", err))
		return
	}
	c.Agent, c.Identity, c.Receipt = res.Agent, res.Identity, res.Receipt
	_, _ = a.candidateService().Update(ctx, a.caller(c.Principal), c.ID, func(record *shapecore.Candidate, _ string) error {
		na, e := s.newAppIntent(ctx, wr, from.Hash.String(), c.Principal, c.Request, res.Output, true, false)
		c.Deciding = false
		if e != nil {
			c.Error = e.Error()
		}
		if na != nil {
			c.NewApp, c.Status = na, candNewApp
		}
		*record = coreCandidate(c)
		return nil
	})
}

// recordWish allocates a candidate id and directory and writes the record.
func (a *shapedApp) recordWish(principal string, w wish, status, kind string) (Candidate, string, error) {
	if err := w.source.Validate(); err != nil {
		return Candidate{}, "", err
	}
	var idb [8]byte
	if _, err := rand.Read(idb[:]); err != nil {
		return Candidate{}, "", err
	}
	svc := a.candidateService()
	c := Candidate{
		ID: hex.EncodeToString(idb[:]), App: a.name, Principal: principal, Actor: a.caller(principal).Actor, RepresentedUser: a.caller(principal).RepresentedUser, ActivationPrincipal: svc.QueuePrincipal(principal), Story: w.Story, Todo: w.Todo, Source: w.source, TrackingRoot: a.opts.TrackingRoot, AppKind: "web", Scope: "principal", Request: w.Request,
		Page: w.Page, Element: w.Element, Kind: kind, Status: status, Created: time.Now().UTC(),
	}
	if track := shapeTracking(a.opts); track != nil {
		v := coreCandidate(c)
		if e := track(context.Background(), &v); e != nil {
			return c, "", e
		}
		c = webCandidate(v)
	}
	dir, err := a.candidateDir(principal, c.ID)
	if err != nil {
		return Candidate{}, "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Candidate{}, "", err
	}
	if err := saveCandidate(dir, c); err != nil {
		return Candidate{}, "", err
	}
	if kind == candKindRequest {
		svc.LogDecision(coreCandidate(c), "trigger", "request", c.Request)
	}
	return c, dir, nil
}

func (s *server) runCandidate(a *shapedApp, dir string, c Candidate, operator bool) {
	ctx := s.opts.Ctx
	fail := func(err error) {
		s.shapes.mu.Lock()
		defer s.shapes.mu.Unlock()
		if _, statErr := os.Stat(dir); statErr != nil {
			return // rejected while running
		}
		_, _ = a.candidateService().Complete(ctx, a.caller(c.Principal), coreCandidate(c), err)
	}
	work := filepath.Join(dir, "work")
	wr, err := cloneAt(ctx, a.repo, work, c.BaseRev)
	if err != nil {
		fail(fmt.Errorf("prepare workspace: %w", err))
		return
	}
	ledger := a.workLedger(work, c.BaseRev, c.Principal, c.ID)
	task := shapingTaskWithLedger(a.name, wish{Request: c.Request, Page: c.Page, Element: c.Element}, ledger)
	svc := a.candidateService()
	if svc.ProfilePage() != nil {
		brief, err := svc.ProfileBrief(coreCandidate(c))
		if err != nil {
			fail(err)
			return
		}
		task += brief
	}
	res, err := a.opts.Delegate.Delegate(ctx, DelegateRequest{Dir: work, Task: task})
	c.Agent, c.Identity, c.Receipt = res.Agent, res.Identity, res.Receipt
	if err != nil {
		fail(fmt.Errorf("shaping agent: %w", err))
		return
	}

	c.Coverage = parseCoverageSummary(res.Output)
	c.Why, c.Expect = shapecore.ParseReasons(res.Output)
	c.Next = parseNextSteps(res.Output)
	// Genie may have answered that the wish is for a new app: then nothing
	// changed here, the app is made, and this record points at it.
	var made bool
	_, err = a.candidateService().Update(ctx, a.caller(c.Principal), c.ID, func(record *shapecore.Candidate, dir string) error {
		if record.Status != candRunning {
			return shapecore.ErrConflict
		}
		if svc.ProfilePage() != nil {
			return nil
		}
		na, e := s.newAppIntent(ctx, wr, c.BaseRev, c.Principal, c.Request, res.Output, operator, false)
		if e != nil {
			return e
		}
		if na == nil {
			return nil
		}
		made = true
		c.NewApp, c.Status = na, candNewApp
		*record = coreCandidate(c)
		return os.RemoveAll(work)
	})
	if err != nil {
		fail(err)
		return
	}
	if made {
		return
	}
	rev, err := commitCandidate(wr, c)
	if err != nil {
		fail(err)
		return
	}
	c.Rev = rev
	_, _ = a.candidateService().Complete(ctx, a.caller(c.Principal), coreCandidate(c), nil)
}

// cloneAt makes an isolated clone of src detached at rev. Branches and the
// shaping refs are fetched so a principal's revision is reachable.
func cloneAt(ctx context.Context, src, dst, rev string) (*gogit.Repository, error) {
	return shapecore.CloneAt(ctx, src, dst, rev)
}

// commitCandidate turns the agent's working-tree result into one commit on
// top of the base revision.
func commitCandidate(r *gogit.Repository, c Candidate) (string, error) {
	return shapecore.CommitCandidate(r, coreCandidate(c))
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// renderDiff renders base..rev of the candidate clone as an HTML fragment.
// Server-side, escaped line by line: the diff is app content and untrusted.
func renderDiff(work, baseRev, rev string) (string, error) {
	r, err := gogit.PlainOpen(work)
	if err != nil {
		return "", err
	}
	from, err := r.CommitObject(plumbing.NewHash(baseRev))
	if err != nil {
		return "", err
	}
	to, err := r.CommitObject(plumbing.NewHash(rev))
	if err != nil {
		return "", err
	}
	patch, err := from.Patch(to)
	if err != nil {
		return "", err
	}
	text := patch.String()
	const limit = 256 << 10
	truncated := len(text) > limit
	if truncated {
		text = text[:limit]
	}
	var b strings.Builder
	b.WriteString(`<pre class="shape-diff">`)
	for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		cls := ""
		switch {
		case strings.HasPrefix(line, "+++"), strings.HasPrefix(line, "---"), strings.HasPrefix(line, "diff "):
			cls = "file"
		case strings.HasPrefix(line, "@@"):
			cls = "hunk"
		case strings.HasPrefix(line, "+"):
			cls = "add"
		case strings.HasPrefix(line, "-"):
			cls = "del"
		}
		if cls != "" {
			b.WriteString(`<span class="` + cls + `">` + html.EscapeString(line) + "</span>\n")
		} else {
			b.WriteString(html.EscapeString(line) + "\n")
		}
	}
	if truncated {
		b.WriteString(`<span class="hunk">… diff truncated</span>` + "\n")
	}
	b.WriteString("</pre>")
	return b.String(), nil
}

// --- HTTP ---------------------------------------------------------------

// shapedPanel finds the shaped app a /shape/{app} route names.
func (s *server) shapedPanel(r *http.Request) (*shapedApp, bool) {
	name := r.PathValue("app")
	for _, p := range s.requestPanels(r) {
		if p.Name == name && p.ShapedSource != "" && p.Available {
			return s.shapedApp(p), true
		}
	}
	if name == consoleApp {
		// The launcher's own presentation: shaped by name, never a Panel
		// (console_shaped.go).
		return s.consoleShaped(), true
	}
	return nil, false
}

// shapeCaller is the guard every Shape route starts with: a shaped app, and
// exactly one authenticated principal. Absent principal = no shaping verbs.
func (s *server) shapeCaller(w http.ResponseWriter, r *http.Request) (*shapedApp, string, bool) {
	a, ok := s.shapedPanel(r)
	if !ok {
		http.NotFound(w, r)
		return nil, "", false
	}
	principal, ok := PrincipalFromRequest(r)
	if !ok {
		http.Error(w, "shaping needs a signed-in person; this session has no principal", http.StatusForbidden)
		return nil, "", false
	}
	svc := a.candidateService()
	if binding := svc.ProfilePage(); binding != nil {
		w.Header().Set("Cache-Control", "private, no-store")
		signed, _ := r.Context().Value(profilePrincipalKey{}).(string)
		if !binding.OwnsPrincipal(principal) ||
			(strings.HasPrefix(principal, "cloud:") && "cloud:"+signed != principal) ||
			strings.Contains(r.URL.Path, "/draft") || strings.Contains(r.URL.Path, "/incidents") {
			http.NotFound(w, r)
			return nil, "", false
		}
		principal = binding.Owner
	}
	if svc.Kind() != "web" && (strings.Contains(r.URL.Path, "/draft") || strings.Contains(r.URL.Path, "/incidents")) {
		http.Error(w, "native draft editing and incident repair are outside the MVP", http.StatusConflict)
		return nil, "", false
	}
	if a.candidateService().Kind() != "web" && (r.Method != "GET" || strings.Contains(r.URL.Path, "/preview/")) && !s.operatorSession(r) {
		http.Error(w, "host-scoped shaping requires an operator session", http.StatusForbidden)
		return nil, "", false
	}
	return a, principal, true
}

func (s *server) handleShapePage(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.shapeCaller(w, r); !ok {
		return
	}
	s.servePageFile(w, r, "shape.html")
}

func (s *server) handleShapeState(w http.ResponseWriter, r *http.Request) {
	a, principal, ok := s.shapeCaller(w, r)
	if !ok {
		return
	}
	if a.candidateService().Kind() != "web" {
		status, e := a.candidateService().Status(r.Context(), a.caller(principal))
		if e != nil {
			http.Error(w, e.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusOK, status)
		return
	}
	active := ""
	if repo, err := a.open(); err == nil {
		if c, err := a.active(repo, principal); err == nil {
			active = c.Hash.String()
		}
	}
	var draft any
	if d, _, err := a.loadDraft(principal); err == nil {
		// The open edit session, so the Shape page can lead back into it.
		draft = viewDraft(d)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"app": a.name, "principal": principal, "active": active,
		"candidates": a.listCandidates(s.requestShapeCaller(a, r, principal)), "draft": draft,
	})
}

func (s *server) requestShapeCaller(a *shapedApp, r *http.Request, principal string) shapecore.Caller {
	c := a.caller(principal)
	if r == nil || !coopauth.ArrivedViaCloud(r) {
		return c
	}
	rel, ok := cloudRelationshipFrom(r)
	if !ok {
		rel, ok = s.verifyRelationship(r)
	}
	if ok {
		c.Tier = rel.Kind
		c.Circle = rel.Circle
		c.Groups = rel.Groups
		return c
	}
	if c.Tier == "" && !strings.EqualFold(strings.TrimSpace(principal), strings.TrimSpace(a.candidateService().Owner())) {
		c.Tier = "signed-in"
	}
	return c
}

// shapeReadCaller checks access before opening history, incident or ledger data.
func (s *server) shapeReadCaller(w http.ResponseWriter, r *http.Request) (*shapedApp, string, bool) {
	a, principal, ok := s.shapeCaller(w, r)
	if !ok {
		return nil, "", false
	}
	svc := a.candidateService()
	if svc.Kind() == "web" && svc.Owner() != "" {
		admitted, err := svc.AdmitsScope(s.requestShapeCaller(a, r, principal), appserver.ScopeEdit)
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return nil, "", false
		}
		if !admitted {
			http.Error(w, "shaping requires the owner or a scoped member", http.StatusForbidden)
			return nil, "", false
		}
	}
	return a, principal, true
}

func (s *server) handleShapeCreate(w http.ResponseWriter, r *http.Request) {
	a, principal, ok := s.shapeCaller(w, r)
	if !ok {
		return
	}
	in, ok := readWish(w, r)
	if !ok {
		return
	}
	svc := a.candidateService()
	reqCaller := s.requestShapeCaller(a, r, principal)
	if svc.Kind() != "web" {
		c, e := svc.Wish(r.Context(), reqCaller, shapecore.Wish{Request: in.Request, Page: in.Page, Element: in.Element, Story: in.Story, Todo: in.Todo})
		if e != nil {
			http.Error(w, e.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusOK, webCandidate(c))
		return
	}
	in.operator = s.operatorSession(r)
	if (in.Story != "" || in.Todo != "") && !in.operator {
		http.Error(w, "linking a story or todo requires an operator session", http.StatusForbidden)
		return
	}
	if svc.Owner() != "" {
		if reqCaller.Tier == "anonymous" || reqCaller.Tier == "account" || reqCaller.Tier == "signed-in" || strings.HasPrefix(strings.TrimSpace(principal), "visitor:") {
			http.Error(w, "shaping requires the owner or a scoped member", http.StatusForbidden)
			return
		}
		okScope, err := svc.AdmitsScope(reqCaller, appserver.ScopeShape)
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		if !okScope {
			in.operator = false
			c, err := s.fileRequest(a, principal, in)
			if err != nil {
				http.Error(w, err.Error(), http.StatusServiceUnavailable)
				return
			}
			writeJSON(w, http.StatusAccepted, c)
			return
		}
		if !strings.EqualFold(strings.TrimSpace(principal), svc.Owner()) {
			in.operator = false
		}
	}
	if in.Protected {
		// A wish from a protected page (the common Genie button says which):
		// filed, not built (F2 of the operator findings) — unless Genie
		// reads it as a new app, which is not the protected page.
		c, err := s.fileRequest(a, principal, in)
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, http.StatusAccepted, c)
		return
	}
	c, err := s.startCandidateFor(a, reqCaller, in)
	if err != nil {
		if errors.Is(err, shapecore.ErrUnauthorized) {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusAccepted, c)
}

// operatorSession reports whether the request comes from someone who may
// ADMINISTER this host: the admission for making apps, for host-scoped
// shaping, and for linking a story or todo to a wish. registryWriter applies
// the same predicate, and there is exactly one definition of it.
//
// Two kinds of caller, judged differently, because they carry different
// evidence:
//
//   - a CLOUD-ARRIVED caller is an operator only when the host's Operators
//     name their vouched identity. The allowlist is read directly, never
//     Identity.IsAdmin(), because coopauth falls back to the cloud tier when
//     the allowlist is empty and cloudbox marks every sharee "admin"
//     (coopauth/guard.go). Empty list, no cloud operator.
//   - an ON-HOST caller — loopback, or a console session — is the machine's
//     own user, and is an operator unless the session belongs to a paired
//     device. A phone that was handed a device grant is not an operator.
//
// Before this, the single test was "not a paired device", which was sound
// while those were the only two sessions that existed. It admitted every
// cloud sharee the moment they could reach these routes (todo d871ac00b808).
func (s *server) operatorSession(r *http.Request) bool {
	if coopauth.ArrivedViaCloud(r) {
		id, ok := coopauth.IdentityOf(r)
		if !ok {
			return false
		}
		return s.namedOperator(id.User) || s.namedOperator(id.Email)
	}
	user, _ := s.userOf(r)
	_, _, device := splitDeviceSubject(user)
	return !device
}

// namedOperator reports whether this email is on the host's operator
// allowlist. Case and surrounding space are ignored; an empty address never
// matches.
func (s *server) namedOperator(email string) bool {
	e := strings.ToLower(strings.TrimSpace(email))
	if e == "" || s.guard == nil {
		return false
	}
	return s.guard.Policy.AdminEmails[e]
}

func (s *server) candidateFor(w http.ResponseWriter, r *http.Request) (*shapedApp, Candidate, string, bool) {
	a, principal, ok := s.shapeCaller(w, r)
	if !ok {
		return nil, Candidate{}, "", false
	}
	c, dir, err := a.loadCandidateFor(s.requestShapeCaller(a, r, principal), r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return nil, Candidate{}, "", false
	}
	return a, c, dir, true
}

func (s *server) handleShapeCandidate(w http.ResponseWriter, r *http.Request) {
	if a, c, _, ok := s.candidateFor(w, r); ok {
		writeJSON(w, http.StatusOK, a.withBuildApproval(c))
	}
}

func (s *server) handleShapeDiff(w http.ResponseWriter, r *http.Request) {
	_, c, dir, ok := s.candidateFor(w, r)
	if !ok {
		return
	}
	if c.Rev == "" {
		http.Error(w, "candidate has no result yet", http.StatusConflict)
		return
	}
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		patch, e := shapecore.Diff(filepath.Join(dir, "work"), c.BaseRev, c.Rev)
		if e != nil {
			http.Error(w, "diff unavailable", http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"diff": patch})
		return
	}
	frag, err := renderDiff(filepath.Join(dir, "work"), c.BaseRev, c.Rev)
	if err != nil {
		http.Error(w, "diff unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, frag)
}

// candidateTouchesProtected compares the candidate's protected paths against
// the revision it was shaped from, in the candidate's own clone.
func candidateTouchesProtected(work, baseRev, rev string, protected []string) error {
	repo, err := gogit.PlainOpen(work)
	if err != nil {
		return fmt.Errorf("candidate unavailable: %w", err)
	}
	baseTree, err := treeOf(repo, baseRev)
	if err != nil {
		return fmt.Errorf("candidate base %s: %w", shortRev(baseRev), err)
	}
	tree, err := treeOf(repo, rev)
	if err != nil {
		return fmt.Errorf("candidate %s: %w", shortRev(rev), err)
	}
	if err := protectedDiff(baseTree, tree, protected); err != nil {
		return fmt.Errorf("candidate touches protected paths: %w", err)
	}
	return nil
}

func treeOf(repo *gogit.Repository, rev string) (*object.Tree, error) {
	c, err := repo.CommitObject(plumbing.NewHash(rev))
	if err != nil {
		return nil, err
	}
	return c.Tree()
}

func shortRev(rev string) string {
	if len(rev) > 12 {
		return rev[:12]
	}
	return rev
}

func (s *server) handleShapeVerify(w http.ResponseWriter, r *http.Request) {
	a, c, _, ok := s.candidateFor(w, r)
	if !ok {
		return
	}
	if c.Rev == "" || (c.Status != candReady && c.Status != candVerified) {
		http.Error(w, "candidate is "+c.Status+"; nothing to verify", http.StatusConflict)
		return
	}
	verified, err := a.candidateService().Verify(r.Context(), a.caller(c.Principal), c.ID)
	if err != nil && !errors.Is(err, shapecore.ErrVerification) {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, a.withBuildApproval(webCandidate(verified)))
}

// removeCandidate deletes the workspace and the principal's preview data.
func (a *shapedApp) removeCandidate(principal, id, dir string) error {
	if st, err := a.store(principal); err == nil {
		_ = os.RemoveAll(filepath.Join(st.Dir(), "preview", id))
	}
	return os.RemoveAll(dir)
}

func (s *server) handleShapeApprove(w http.ResponseWriter, r *http.Request) {
	a, principal, ok := s.shapeCaller(w, r)
	if !ok {
		return
	}
	v, e := a.candidateService().Approve(r.Context(), s.requestShapeCaller(a, r, principal), r.PathValue("id"))
	if e != nil {
		if errors.Is(e, fs.ErrNotExist) {
			http.NotFound(w, r)
			return
		}
		if errors.Is(e, shapecore.ErrUnauthorized) {
			http.Error(w, e.Error(), http.StatusForbidden)
			return
		}
		if errors.Is(e, shapecore.ErrVerification) {
			writeJSON(w, http.StatusConflict, webCandidate(v))
		} else {
			http.Error(w, "activation refused: "+e.Error(), http.StatusConflict)
		}
		return
	}
	writeJSON(w, http.StatusOK, webCandidate(v))
}

func (s *server) handleShapeAcceptDB(w http.ResponseWriter, r *http.Request) {
	a, principal, ok := s.shapeCaller(w, r)
	if !ok {
		return
	}
	v, e := a.candidateService().AcceptDatabaseChange(r.Context(), s.requestShapeCaller(a, r, principal), r.PathValue("id"))
	if e != nil {
		if errors.Is(e, fs.ErrNotExist) {
			http.NotFound(w, r)
			return
		}
		if errors.Is(e, shapecore.ErrUnauthorized) {
			http.Error(w, e.Error(), http.StatusForbidden)
			return
		}
		http.Error(w, e.Error(), http.StatusConflict)
		return
	}
	writeJSON(w, http.StatusOK, webCandidate(v))
}
func (s *server) handleShapeReject(w http.ResponseWriter, r *http.Request) {
	a, principal, ok := s.shapeCaller(w, r)
	if !ok {
		return
	}
	var in struct {
		Reason string `json:"reason"`
	}
	if r.ContentLength != 0 && !decodeHistoryBody(w, r, &in) {
		return
	}
	v, e := a.candidateService().RejectWithReason(r.Context(), s.requestShapeCaller(a, r, principal), r.PathValue("id"), in.Reason)
	if e != nil {
		if errors.Is(e, fs.ErrNotExist) {
			http.NotFound(w, r)
			return
		}
		if errors.Is(e, shapecore.ErrUnauthorized) {
			http.Error(w, e.Error(), http.StatusForbidden)
			return
		}
		http.Error(w, "reject: "+e.Error(), http.StatusConflict)
		return
	}
	writeJSON(w, http.StatusOK, webCandidate(v))
}

func (s *server) handleShapePreview(w http.ResponseWriter, r *http.Request) {
	a, c, dir, ok := s.candidateFor(w, r)
	if !ok {
		return
	}
	prefix := "/shape/" + a.name + "/preview/" + c.ID
	s.serveShapePreview(w, r, a, c, dir, prefix, coopauth.PrefixPath(r, prefix))
}

// serveShapePreview renders an authorized candidate using its private data copy.
func (s *server) serveShapePreview(w http.ResponseWriter, r *http.Request, a *shapedApp, c Candidate, dir, prefix, externalPrefix string) {
	if c.Rev == "" {
		http.Error(w, fmt.Sprintf("candidate has no result yet; check its progress with `bashy shape show %s %s`", a.name, c.ID), http.StatusConflict)
		return
	}
	if svc := a.candidateService(); svc.ProfilePage() != nil {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.NotFound(w, r)
			return
		}
		body, err := svc.ProfilePreview(r.Context(), a.caller(c.Principal), c.ID)
		if err != nil {
			http.Error(w, "profile page preview failed verification", http.StatusConflict)
			return
		}
		writeProfileDocument(w, r, body)
		return
	}
	if a.candidateService().Kind() != "web" {
		args := r.URL.Query()["arg"]
		total := 0
		for _, arg := range args {
			total += len(arg)
			if strings.IndexByte(arg, 0) >= 0 {
				http.Error(w, "preview arguments contain NUL", http.StatusBadRequest)
				return
			}
		}
		if len(args) > 128 || total > 32<<10 {
			http.Error(w, "preview arguments exceed 128 arguments or 32 KiB", http.StatusBadRequest)
			return
		}
		if a.candidateService().Kind() != "cli" && len(args) > 0 {
			http.Error(w, "arguments apply only to CLI previews", http.StatusBadRequest)
			return
		}
		preview, e := a.candidateService().PreviewProgram(r.Context(), a.caller(c.Principal), c.ID)
		if e != nil {
			http.Error(w, e.Error(), http.StatusConflict)
			return
		}
		if preview.Kind == "service" {
			http.Redirect(w, r, preview.URL, http.StatusSeeOther)
			return
		}
		out, e := a.candidateService().RunProgramPreview(r.Context(), a.caller(c.Principal), c.ID, args...)
		if e != nil {
			http.Error(w, e.Error(), http.StatusConflict)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<pre>"+html.EscapeString(out.Stdout+out.Stderr)+"</pre>")
		return
	}
	repo, err := gogit.PlainOpen(filepath.Join(dir, "work"))
	if err != nil {
		http.Error(w, fmt.Sprintf("candidate workspace is unavailable; create a replacement with `bashy shape wish %s 'Rebuild the preview'`", a.name), http.StatusInternalServerError)
		return
	}
	commit, err := repo.CommitObject(plumbing.NewHash(c.Rev))
	if err != nil {
		http.Error(w, fmt.Sprintf("candidate revision is unavailable; create a replacement with `bashy shape wish %s 'Rebuild the preview'`", a.name), http.StatusInternalServerError)
		return
	}
	previewPrincipal := c.Principal
	if c.ActivationPrincipal != "" && a.candidateService().Kind() == "web" {
		previewPrincipal = c.ActivationPrincipal
	}
	data, err := a.previewData(previewPrincipal, c.ID)
	if err != nil {
		http.Error(w, fmt.Sprintf("preview data is unavailable; inspect the app with `bashy shape status %s` before retrying", a.name), http.StatusServiceUnavailable)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, prefix)
	if rest == "" {
		http.Redirect(w, r, externalPrefix+"/", http.StatusFound)
		return
	}
	r2 := withPreview(r.Clone(r.Context()), c.ID)
	r2.URL.Path, r2.URL.RawPath = rest, ""
	if a.name == consoleApp {
		// The launcher's pages talk to Go handlers that are not in the tree
		// (console_shaped.go).
		s.serveConsolePreview(w, r2, commit, prefix)
		return
	}
	a.serveTree(w, r2, commit, mountRel(r2), c.Principal, data)
}

// previewData seeds, once, a private copy of the owner's data for previews.
func (a *shapedApp) previewData(principal, id string) (string, error) {
	st, err := a.store(principal)
	if err != nil {
		return "", err
	}
	dst := filepath.Join(st.Dir(), "preview", id)
	if _, err := os.Stat(dst); err == nil {
		return dst, nil
	}
	src, err := st.DataDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return "", err
	}
	staging, err := os.MkdirTemp(filepath.Dir(dst), ".preview-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(staging)
	if err := copyTree(src, staging); err != nil {
		return "", err
	}
	// Publish the seed only after copying it completely. Concurrent page and
	// JSON requests can share the winning copy, including any later writes.
	if err := os.Rename(staging, dst); err != nil {
		if st, statErr := os.Stat(dst); statErr != nil || !st.IsDir() {
			return "", err
		}
	}
	return dst, nil
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		if !d.Type().IsRegular() {
			return nil // never follow links out of the data plane
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o600)
	})
}

// shapedRoutes registers the Shape panel and preview routes.
func (s *server) shapedRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /shape/{app}/{$}", s.handleShapePage)
	mux.HandleFunc("/shape/{app}/preview/{id}/", s.handleShapePreview)
	mux.HandleFunc("POST /api/shape/{app}/genie", s.handleGenieAccess)
	mux.HandleFunc("GET /api/shape/{app}", s.handleShapeState)
	mux.HandleFunc("POST /api/shape/{app}/candidates", s.handleShapeCreate)
	mux.HandleFunc("GET /api/shape/{app}/candidates/{id}", s.handleShapeCandidate)
	mux.HandleFunc("GET /api/shape/{app}/candidates/{id}/diff", s.handleShapeDiff)
	mux.HandleFunc("POST /api/shape/{app}/candidates/{id}/verify", s.handleShapeVerify)
	mux.HandleFunc("POST /api/shape/{app}/candidates/{id}/accept-db", s.handleShapeAcceptDB)
	mux.HandleFunc("POST /api/shape/{app}/candidates/{id}/approve", s.handleShapeApprove)
	mux.HandleFunc("POST /api/shape/{app}/candidates/{id}/reject", s.handleShapeReject)
	mux.HandleFunc("POST /api/shape/{app}/submit", s.handleShapeSubmit)
	mux.HandleFunc("GET /api/shape/{app}/suggest", s.handleShapeSuggest)
	mux.HandleFunc("POST /api/shape/{app}/incidents", s.handleShapeIncidentReport)
	mux.HandleFunc("GET /api/shape/{app}/incidents/{id}", s.handleShapeIncident)
	s.historyRoutes(mux)
	s.draftRoutes(mux)
	s.registerShapeHandoff(mux)
}

// verifyRelationship checks outpost's relationship stamp with the console's
// secrets (the guard's, then the console mount's service SSO secret).
func (s *server) verifyRelationship(r *http.Request) (coopauth.Relationship, bool) {
	var secrets [][]byte
	if s.guard != nil && len(s.guard.Secret) > 0 {
		secrets = append(secrets, s.guard.Secret)
	}
	if t, ok := loadOutpostTrust(s.cloudApp()); ok && len(t.ssoSecret) > 0 {
		secrets = append(secrets, t.ssoSecret)
	}
	for _, secret := range secrets {
		if rel, ok := coopauth.VerifyRelationship(r, secret); ok {
			return rel, true
		}
	}
	return coopauth.Relationship{}, false
}

type cloudRelationshipKey struct{}

// withCloudRelationship keeps the gate's verdict on the relationship stamp
// for handlers behind a panel mount, which see a rewritten prefix.
func withCloudRelationship(r *http.Request, rel coopauth.Relationship, ok bool) *http.Request {
	if !ok {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), cloudRelationshipKey{}, rel))
}

func cloudRelationshipFrom(r *http.Request) (coopauth.Relationship, bool) {
	rel, ok := r.Context().Value(cloudRelationshipKey{}).(coopauth.Relationship)
	return rel, ok
}
