// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"

	shapecore "github.com/qiangli/yoke/pkg/shape"
	shapeverify "github.com/qiangli/yoke/pkg/shape/verify"
	"github.com/qiangli/yoke/pkg/src"
)

// The history view: the shaped app's page gains a version list beside the
// candidate panel. It calls the pkg/src exported API only — History, Diff,
// Name, Restore and the existing preview path — so there is exactly one
// history store. Restores verify the target first and then commit forward
// through the same sealed-evidence gate an approval passes; refusals leave
// the active revision untouched.

// historyVersion is one version as the history view serves it: the src
// record plus the names pinned to it and whether it is the active one.
type historyVersion struct {
	Activation  string    `json:"activation"`
	Revision    string    `json:"revision"`
	Version     string    `json:"version,omitempty"`
	Kind        string    `json:"kind"`
	Request     string    `json:"request,omitempty"`
	Summary     string    `json:"summary,omitempty"`
	Verdict     string    `json:"verdict,omitempty"`
	Evidence    string    `json:"evidence,omitempty"`
	Agent       string    `json:"agent,omitempty"`
	Trigger     string    `json:"trigger,omitempty"`
	Principal   string    `json:"principal,omitempty"`
	Author      string    `json:"author,omitempty"`
	When        time.Time `json:"when,omitempty"`
	Names       []string  `json:"names,omitempty"`
	Active      bool      `json:"active,omitempty"`
	Submittable bool      `json:"submittable,omitempty"`
}

// historyView is the GET history response: every version newest-first with
// who, when, request text, verifier result, evidence reference, names and
// the active marker, plus the raw named and review labels. Base is the
// oldest restorable version, initially the shared release and later a
// principal's tidy base, rendered as the last row.
type historyView struct {
	App         string              `json:"app"`
	Principal   string              `json:"principal"`
	Line        string              `json:"line"`
	Tip         string              `json:"tip,omitempty"`
	Active      string              `json:"active,omitempty"`
	Base        string              `json:"base,omitempty"`
	BaseVersion *historyVersion     `json:"base_version,omitempty"`
	Versions    []historyVersion    `json:"versions,omitempty"`
	Named       []src.NamedVersion  `json:"named,omitempty"`
	Reviews     []src.ReviewVersion `json:"reviews,omitempty"`
	Releases    []src.ReleaseTag    `json:"releases,omitempty"`
}

func toHistoryView(h src.VersionHistory) historyView {
	names := map[string][]string{}
	savedMessages := map[string]string{}
	for _, n := range h.Named {
		names[n.Revision] = append(names[n.Revision], n.Name)
	}
	for _, e := range h.Entries {
		if e.Kind != "restore" && e.Kind != "undo" && e.Request != "" {
			savedMessages[e.Revision] = e.Request
		}
	}
	v := historyView{
		App: h.App, Principal: h.Principal, Line: h.Line,
		Tip: h.Tip, Active: h.Active, Base: h.Base, Named: h.Named, Reviews: h.Reviews,
		Releases: h.Releases,
	}
	for _, e := range h.Entries {
		message := e.Request
		if savedMessages[e.Revision] != "" {
			message = savedMessages[e.Revision]
		}
		v.Versions = append(v.Versions, historyVersion{
			Activation: e.Activation, Revision: e.Revision, Version: e.Version, Kind: e.Kind,
			Request: e.Request, Verdict: e.Verdict, Evidence: e.Evidence, Trigger: e.Trigger,
			Summary:   historySummary(message),
			Principal: e.Principal, Agent: e.Agent, Author: e.Author, When: e.When,
			Names: names[e.Revision], Active: e.Revision == h.Active && h.Active != "",
		})
	}
	return v
}

// historySummary is the saved message, condensed for the editor-style list.
// The request trailer records a single wish or the draft's ordered wish list.
func historySummary(message string) string {
	return strings.Join(strings.Fields(message), " ")
}

// srcHome is the bashy home the src checkout and the per-principal state
// share. The shaping store (shapedApp.store) and the production activator
// resolve it the same way, so history verbs and approvals meet at one
// checkout; a mismatch fails loud at the route, never silently elsewhere.
func (a *shapedApp) srcHome() (string, error) {
	if pa, ok := a.opts.Activator.(*productionActivator); ok && pa.home != "" {
		return pa.home, nil
	}
	return a.opts.home()
}

// srcRepo refuses a history verb when the panel's source is not the managed
// src checkout for this home: versions would resolve in a different
// repository than the one the app is served from.
func (a *shapedApp) srcRepo() (home string, err error) {
	home, err = a.srcHome()
	if err != nil {
		return "", err
	}
	want := filepath.Join(src.SrcDir(home), a.name)
	got := a.repo
	if resolved, rerr := filepath.EvalSymlinks(want); rerr == nil {
		want = resolved
	}
	if abs, aerr := filepath.Abs(got); aerr == nil {
		got = abs
	}
	if resolved, rerr := filepath.EvalSymlinks(got); rerr == nil {
		got = resolved
	}
	if got != want {
		return "", fmt.Errorf("shaped app %s source is %s, want the managed src checkout %s", a.name, got, want)
	}
	return home, nil
}

// resolveHistoryVersion maps anything the caller may name — a full commit, a
// label they pinned, a review id, or the shared base release ("base" or its
// SHA) — to the content revision, but only among versions on THEIR OWN
// line plus that shared base. Anything else, including another principal's
// versions, is simply unknown: 404, never a cross-principal read.
func resolveHistoryVersion(h src.VersionHistory, rev string) (string, bool) {
	rev = strings.TrimSpace(rev)
	if rev == "" {
		return "", false
	}
	if h.Base != "" && (rev == "base" || strings.EqualFold(rev, h.Base)) {
		return h.Base, true
	}
	for _, e := range h.Entries {
		if rev == e.Activation || rev == e.Revision {
			return e.Revision, true
		}
	}
	for _, n := range h.Named {
		if rev == n.Name {
			return n.Revision, true
		}
	}
	for _, r := range h.Reviews {
		if rev == r.ID {
			return r.Revision, true
		}
	}
	return "", false
}

func (s *server) historyFor(w http.ResponseWriter, r *http.Request, undo bool) (*shapedApp, string, string, src.VersionHistory, bool) {
	resolveCaller := s.shapeReadCaller
	if undo {
		resolveCaller = s.shapeCaller
	}
	a, principal, ok := resolveCaller(w, r)
	if !ok {
		return nil, "", "", src.VersionHistory{}, false
	}
	svc := a.candidateService()
	linePrincipal := svc.QueuePrincipal(svc.ActivationPrincipal(principal))
	if r.Method == http.MethodPost && svc.Kind() == "web" && !strings.EqualFold(linePrincipal, principal) {
		if !undo {
			http.Error(w, "only the owner may change this version history", http.StatusForbidden)
			return nil, "", "", src.VersionHistory{}, false
		}
		if err := svc.AuthorizeApproval(s.requestShapeCaller(a, r, principal), linePrincipal); err != nil {
			status := http.StatusServiceUnavailable
			if errors.Is(err, shapecore.ErrUnauthorized) {
				status = http.StatusForbidden
			}
			http.Error(w, err.Error(), status)
			return nil, "", "", src.VersionHistory{}, false
		}
	}
	home, err := a.srcRepo()
	if err != nil {
		http.Error(w, "version history unavailable: "+err.Error(), http.StatusServiceUnavailable)
		return nil, "", "", src.VersionHistory{}, false
	}
	h, err := src.History(home, a.name, linePrincipal)
	if err != nil {
		http.Error(w, "version history unavailable: "+err.Error(), http.StatusServiceUnavailable)
		return nil, "", "", src.VersionHistory{}, false
	}
	return a, principal, home, h, true
}

func (s *server) handleShapeHistory(w http.ResponseWriter, r *http.Request) {
	a, principal, _, h, ok := s.historyFor(w, r, false)
	if !ok {
		return
	}
	view := toHistoryView(h)
	for i := range view.Versions {
		view.Versions[i].Submittable = a.candidateService().Submittable(r.Context(), a.caller(principal), view.Versions[i].Revision)
	}
	if h.Base != "" && len(h.Entries) > 0 {
		if repo, err := gogit.PlainOpen(a.repo); err == nil {
			if commit, err := repo.CommitObject(plumbing.NewHash(h.Base)); err == nil {
				view.BaseVersion = &historyVersion{Revision: h.Base, Activation: h.Base, Summary: "Base release", Kind: "base", Author: commit.Author.Name, When: commit.Author.When, Active: h.Active == h.Base}
			}
		}
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *server) handleShapeHistoryDiff(w http.ResponseWriter, r *http.Request) {
	a, _, _, h, ok := s.historyFor(w, r, false)
	if !ok {
		return
	}
	from, okFrom := resolveHistoryVersion(h, r.URL.Query().Get("from"))
	to, okTo := resolveHistoryVersion(h, r.URL.Query().Get("to"))
	if !okFrom || !okTo {
		http.Error(w, "unknown version: name two versions from your own history", http.StatusNotFound)
		return
	}
	frag, err := renderDiff(a.repo, from, to)
	if err != nil {
		http.Error(w, "diff unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, frag)
}

func decodeHistoryBody(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		http.Error(w, "send a JSON object", http.StatusBadRequest)
		return false
	}
	return true
}

func (s *server) handleShapeHistoryName(w http.ResponseWriter, r *http.Request) {
	_, _, home, h, ok := s.historyFor(w, r, false)
	if !ok {
		return
	}
	var in struct {
		Rev  string `json:"rev"`
		Name string `json:"name"`
	}
	if !decodeHistoryBody(w, r, &in) {
		return
	}
	target, ok := resolveHistoryVersion(h, in.Rev)
	if !ok {
		http.Error(w, "unknown version: name a version from your own history", http.StatusNotFound)
		return
	}
	if strings.TrimSpace(in.Name) == "" {
		http.Error(w, "send {\"rev\": \"<version>\", \"name\": \"<label>\"}", http.StatusBadRequest)
		return
	}
	ref, err := src.Name(home, h.App, h.Principal, target, strings.TrimSpace(in.Name))
	if err != nil {
		if strings.Contains(err.Error(), "already names") {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"name": in.Name, "ref": ref, "revision": target,
	})
}

// restoreRunner is the check runner a history restore verifies through:
// the same runner approvals judge candidates with, so the web route and
// the src CLI seal through one shared verify-seal-gate function.
func restoreRunner(a *shapedApp) (shapeverify.Runner, error) {
	if a.opts.Verifier == nil {
		return nil, errors.New("no verifier is configured on this console; nothing can be restored")
	}
	if pv, ok := a.opts.Verifier.(interface{ VerifyRunner() shapeverify.Runner }); ok {
		return pv.VerifyRunner(), nil
	}
	return nil, errors.New("this console's verifier cannot judge a restore")
}

// restoreVersion records the restore as a new forward commit through the
// shared verify-seal-gate function the src CLI uses too. Every refusal —
// unknown version, failed verification, schema incompatibility, gate
// refusal — returns the reason and leaves the active revision unchanged.
func (s *server) restoreVersion(ctx context.Context, a *shapedApp, principal, home, rev, reason string) (src.ActivateResult, error) {
	runner, err := restoreRunner(a)
	if err != nil {
		return src.ActivateResult{}, err
	}
	res, err := src.RestoreSealed(ctx, home, a.name, rev, principal, src.RestoreSealedOptions{Runner: runner, Reason: reason})
	if err != nil {
		if errors.Is(err, src.ErrUnknownVersion) {
			return src.ActivateResult{}, errUnknownHistoryVersion
		}
		return src.ActivateResult{}, err
	}
	return res, nil
}

// undoVersion returns to the previous active revision through the same
// shared function: the undo of a restore is a restore.
func (s *server) undoVersion(ctx context.Context, a *shapedApp, caller shapecore.Caller, home, reason string) (src.ActivateResult, error) {
	runner, err := restoreRunner(a)
	if err != nil {
		return src.ActivateResult{}, err
	}
	svc := a.candidateService()
	svc.Options.Home = home
	res, err := svc.WebUndo(ctx, caller, runner, reason)
	if err != nil {
		if errors.Is(err, src.ErrUnknownVersion) {
			return src.ActivateResult{}, errUnknownHistoryVersion
		}
		return src.ActivateResult{}, err
	}
	return res, nil
}

var errUnknownHistoryVersion = errors.New("unknown version: restore a version from your own history")

func writeRestore(w http.ResponseWriter, h src.VersionHistory, res src.ActivateResult) {
	active := res.Revision
	if active == "" {
		active = h.Active
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"app": h.App, "principal": res.Principal,
		"revision": res.Revision, "activation": res.Activation,
		"previous": res.Previous, "active": active,
	})
}

func (s *server) handleShapeHistoryRestore(w http.ResponseWriter, r *http.Request) {
	a, principal, home, h, ok := s.historyFor(w, r, false)
	if !ok {
		return
	}
	if a.candidateService().ProfilePage() != nil {
		http.Error(w, "profile pages use the approved predecessor for undo", http.StatusConflict)
		return
	}
	var in struct {
		Rev    string `json:"rev"`
		Reason string `json:"reason"`
	}
	if !decodeHistoryBody(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.Rev) == "" {
		http.Error(w, "send {\"rev\": \"<version>\"}", http.StatusBadRequest)
		return
	}
	if a.candidateService().Kind() != "web" {
		status, e := a.candidateService().HostRestoreWithReason(r.Context(), a.caller(principal), in.Rev, in.Reason)
		if e != nil {
			http.Error(w, e.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"active": status.SourceRevision, "host": status})
		return
	}
	res, err := s.restoreVersion(r.Context(), a, h.Principal, home, in.Rev, in.Reason)
	if err != nil {
		slog.Warn("shape history restore refused", "app", a.name, "principal", principal, "rev", in.Rev, "err", err)
		if errors.Is(err, errUnknownHistoryVersion) {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	writeRestore(w, h, res)
}

// handleShapeHistoryUndo restores the previous active revision — the undo of
// a restore is a restore. With nothing to undo it refuses and the active
// revision stays where it is.
func (s *server) handleShapeHistoryUndo(w http.ResponseWriter, r *http.Request) {
	a, principal, home, h, ok := s.historyFor(w, r, true)
	if !ok {
		return
	}
	var in struct {
		Reason string `json:"reason"`
	}
	if r.ContentLength != 0 && !decodeHistoryBody(w, r, &in) {
		return
	}
	if svc := a.candidateService(); svc.ProfilePage() != nil {
		publication, err := svc.UndoProfilePage(r.Context(), a.caller(principal))
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"app": h.App, "publication": publication})
		return
	}
	if a.candidateService().Kind() != "web" {
		status, e := a.candidateService().HostUndoWithReason(r.Context(), a.caller(principal), in.Reason)
		if e != nil {
			http.Error(w, e.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"active": status.SourceRevision, "host": status})
		return
	}
	res, err := s.undoVersion(r.Context(), a, s.requestShapeCaller(a, r, principal), home, in.Reason)
	if err != nil {
		slog.Warn("shape history undo refused", "app", a.name, "principal", principal, "err", err)
		if errors.Is(err, errUnknownHistoryVersion) {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	writeRestore(w, h, res)
}

// handleShapeHistoryPreview serves one history version exactly as the app
// would be served, for its owner only — the existing preview path
// (serveTree over a private copy of the owner's data), so a preview can
// never move the active version or touch real data.
func (s *server) handleShapeHistoryPreview(w http.ResponseWriter, r *http.Request) {
	a, principal, _, h, ok := s.historyFor(w, r, false)
	if !ok {
		return
	}
	if a.candidateService().Kind() != "web" {
		http.Error(w, "native history preview requires a freshly verified candidate", http.StatusConflict)
		return
	}
	rev := r.PathValue("rev")
	target, ok := resolveHistoryVersion(h, rev)
	if !ok {
		http.NotFound(w, r)
		return
	}
	repo, err := a.open()
	if err != nil {
		http.Error(w, "version unavailable", http.StatusInternalServerError)
		return
	}
	commit, err := repo.CommitObject(plumbing.NewHash(target))
	if err != nil {
		http.Error(w, "version unavailable", http.StatusInternalServerError)
		return
	}
	key := "history-" + target
	if len(key) > 20 {
		key = key[:20]
	}
	data, err := a.previewData(principal, key)
	if err != nil {
		http.Error(w, "preview data unavailable", http.StatusServiceUnavailable)
		return
	}
	prefix := "/shape/" + a.name + "/history/" + rev
	rest := strings.TrimPrefix(r.URL.Path, prefix)
	if rest == "" {
		http.Redirect(w, r, prefix+"/", http.StatusFound)
		return
	}
	r2 := r.Clone(r.Context())
	r2.URL.Path = rest
	a.serveTree(w, r2, commit, mountRel(r2), principal, data)
}

// handleShapeLedger answers why the app was shaped the way it was: its
// attempts grouped by problem, derived from the decision log. ?base=REV asks
// for the view at a revision and ?max=N bounds the reply (0 is the default,
// negative is unbounded). Only an operator session or the app's owner gets
// the unfiltered ledger.
func (s *server) handleShapeLedger(w http.ResponseWriter, r *http.Request) {
	a, principal, ok := s.shapeReadCaller(w, r)
	if !ok {
		return
	}
	max, _ := strconv.Atoi(r.URL.Query().Get("max"))
	l, err := a.candidateService().Ledger(s.requestShapeCaller(a, r, principal), s.operatorSession(r), r.URL.Query().Get("base"), max)
	if err != nil {
		http.Error(w, "ledger unavailable", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, l)
}

// historyRoutes registers the version-history view and its actions.
func (s *server) historyRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/shape/{app}/history", s.handleShapeHistory)
	mux.HandleFunc("GET /api/shape/{app}/history/diff", s.handleShapeHistoryDiff)
	mux.HandleFunc("GET /api/shape/{app}/ledger", s.handleShapeLedger)
	mux.HandleFunc("POST /api/shape/{app}/history/name", s.handleShapeHistoryName)
	mux.HandleFunc("POST /api/shape/{app}/history/restore", s.handleShapeHistoryRestore)
	mux.HandleFunc("POST /api/shape/{app}/history/undo", s.handleShapeHistoryUndo)
	mux.HandleFunc("/shape/{app}/history/{rev}/", s.handleShapeHistoryPreview)
}
