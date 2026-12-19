package shape

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/qiangli/coreutils/pkg/lockfile"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/shape/appserver"
	"github.com/qiangli/yoke/pkg/shape/evidence"
)

// UpstreamPullResult reports the owner revision fetched and the copy revision
// that remained or became active.
type UpstreamPullResult struct {
	Status           string `json:"status"`
	PreviousUpstream string `json:"previous_upstream,omitempty"`
	UpstreamRevision string `json:"upstream_revision,omitempty"`
	PreviousRevision string `json:"previous_revision,omitempty"`
	Revision         string `json:"revision,omitempty"`
	Candidate        string `json:"candidate,omitempty"`
	DataModeChange   string `json:"data_mode_change,omitempty"`
	Cause            string `json:"cause,omitempty"`
	Fix              string `json:"fix,omitempty"`
}

// PullUpstream fetches and verifies updates to a member's local copy.
func (s Service) PullUpstream(ctx context.Context, caller Caller) (UpstreamPullResult, error) {
	out := UpstreamPullResult{Status: "refused"}
	var refusalPath string
	var refusalTip plumbing.Hash
	refuse := func(err error, fix string) (UpstreamPullResult, error) {
		out.Cause, out.Fix = err.Error(), fix
		if ctx.Err() != nil {
			return out, fmt.Errorf("%w. Fix: %s", err, fix)
		}
		failure := fmt.Errorf("%w. Fix: %s", err, fix)
		if !refusalTip.IsZero() {
			record := upstreamRefusal{Tip: refusalTip.String(), Result: out}
			if data, marshalErr := json.Marshal(record); marshalErr == nil {
				if writeErr := os.WriteFile(refusalPath, data, 0600); writeErr != nil {
					failure = fmt.Errorf("%w; could not record the upstream refusal: %v", failure, writeErr)
				}
			}
		}
		s.LogDecision(Candidate{ID: out.Candidate, App: s.App.Name, Principal: caller.Principal, ActivationPrincipal: s.ActivationPrincipalFor(caller)}, "upstream", "refused", failure.Error())
		if !refusalTip.IsZero() {
			s.notify(ctx, Notice{Kind: "upstream", Candidate: out.Candidate, Text: failure.Error()})
		}
		return out, failure
	}
	app := upstreamShellArg(s.App.Name)
	status := fmt.Sprintf("inspect the copy with `bashy shape status %s`", app)
	reconcile := fmt.Sprintf("reconcile the member edits with refs/heads/upstream using `bashy shape wish %s 'Reconcile my local edits with the latest owner snapshot on refs/heads/upstream'`", app)
	if err := s.validate(caller); err != nil {
		out.Cause, out.Fix = err.Error(), status
		return out, fmt.Errorf("%w. Fix: %s", err, status)
	}
	if s.App.Upstream == "" || s.Kind() != "web" || s.isBashy() || s.ProfilePage() != nil {
		return refuse(errors.New("shape: app is not an upstream web copy"), fmt.Sprintf("inspect its source with `bashy app show %s`", app))
	}
	if isStrangerCaller(caller) || (s.Owner() != "" && !s.isOwner(caller)) {
		out.Cause, out.Fix = ErrUnauthorized.Error(), "sign in to the member outpost as its owner and run `bashy app list`"
		return out, fmt.Errorf("%w. Fix: %s", ErrUnauthorized, out.Fix)
	}
	root, err := s.root()
	if err != nil {
		return refuse(err, status)
	}
	lock, err := lockfile.AcquireWithin(filepath.Join(root, ".locks", s.App.Name+".upstream.lock"), 30*time.Second, lockfile.Holder{Intent: "shape upstream pull"})
	if err != nil {
		return refuse(err, status)
	}
	defer lock.Release()
	principal := s.ActivationPrincipalFor(caller)
	refusalPath = filepath.Join(root, ".locks", s.App.Name+"-"+PrincipalKey(principal)+".upstream-refusal.json")
	active, err := s.active(principal)
	if err != nil {
		return refuse(err, status)
	}
	out.PreviousRevision, out.Revision = active, active
	repo, err := gogit.PlainOpen(s.App.SourceDir)
	if err != nil {
		return refuse(err, status)
	}
	ref, err := repo.Reference(fleet.ShapedUpstreamBranch, true)
	if err != nil {
		return refuse(fmt.Errorf("read upstream branch: %w", err), status)
	}
	tip, err := repo.CommitObject(ref.Hash())
	if err != nil {
		return refuse(err, status)
	}
	activeCommit, err := repo.CommitObject(plumbing.NewHash(active))
	if err != nil {
		return refuse(err, status)
	}
	integrated, err := integratedSnapshot(repo, activeCommit, tip)
	if err != nil {
		return refuse(err, status)
	}
	out.PreviousUpstream = fleet.SnapshotRevision(integrated)

	snapshot, err := fleet.FetchShapedSnapshot(ctx, s.App.Upstream, callerEmail(caller))
	if err != nil {
		return refuse(err, fmt.Sprintf("check the member credential and ask the owner to confirm shape scope with `bashy shape scope ls shape --app %s`", upstreamShellArg(upstreamAppName(s.App.Upstream, s.App.Name))))
	}
	out.UpstreamRevision = snapshot.Revision
	next := tip.Hash
	if fleet.SnapshotRevision(tip) != snapshot.Revision {
		next, err = fleet.StoreShapedSnapshot(repo, snapshot, tip.Hash)
		if err != nil {
			return refuse(err, status)
		}
		nextCommit, err := repo.CommitObject(next)
		if err != nil {
			return refuse(err, status)
		}
		nextMode, err := appserver.SnapshotDataMode(nextCommit)
		if err != nil {
			return refuse(fmt.Errorf("invalid owner snapshot data declaration: %w", err), fmt.Sprintf("inspect the owner app with `bashy app show %s` and ask its author to fix shaped.json", app))
		}
		previousMode, previousModeErr := appserver.SnapshotDataMode(tip)
		if err := repo.Storer.CheckAndSetReference(plumbing.NewHashReference(fleet.ShapedUpstreamBranch, next), ref); err != nil {
			return refuse(err, status)
		}
		if previousModeErr == nil && previousMode != nextMode {
			out.DataModeChange = previousMode + " -> " + nextMode
			s.LogDecision(Candidate{App: s.App.Name, Principal: caller.Principal, ActivationPrincipal: principal}, "upstream", "data_mode_change", out.DataModeChange)
		}
	}
	if next == integrated.Hash {
		out.Status = "current"
		return out, nil
	}
	// A verdict or patch refusal already reported for these exact commits
	// is still a refusal. Poll without creating duplicate candidates.
	if data, err := os.ReadFile(refusalPath); err == nil {
		var prior upstreamRefusal
		if json.Unmarshal(data, &prior) == nil && prior.Tip == next.String() && prior.Result.PreviousRevision == active {
			return prior.Result, fmt.Errorf("%s. Fix: %s", prior.Result.Cause, prior.Result.Fix)
		}
	}

	var diff string
	var added, paths []string
	if activeCommit.TreeHash != integrated.TreeHash {
		diff, added, paths, err = upstreamPatch(ctx, integrated, activeCommit)
		if err != nil {
			refusalTip = next
			return refuse(err, reconcile)
		}
	}
	request := "Update from owner snapshot " + snapshot.Revision
	var patchFailure *upstreamPatchError
	c, err := s.importChangesAt(ctx, caller, Wish{Request: request}, active, next.String(), func(dir string) error {
		return commitUpstreamCandidate(dir, activeCommit.Hash, next, request, diff, added)
	})
	out.Candidate = c.ID
	if err != nil {
		if errors.As(err, &patchFailure) {
			refusalTip = next
			return refuse(fmt.Errorf("reapply member changes in %s: %w", strings.Join(paths, ", "), err), reconcile)
		}
		return refuse(err, status)
	}
	// A publisher's signature does not authorize new effects. Hold the exact
	// candidate for owner review even with a custom verifier. Normal approval
	// still enforces the base cap and rechecks the active revision.
	addedEffects, err := s.upstreamAddedEffects(caller, c)
	if err != nil {
		return refuse(err, status)
	}
	if len(addedEffects) > 0 {
		refusalTip = next
		return refuse(fmt.Errorf("upstream adds effects %s and requires owner approval", strings.Join(addedEffects, ", ")),
			fmt.Sprintf("review with `bashy shape show %s %s` before `bashy shape approve %s %s`. Effects outside the base cap still require a compatible release", app, c.ID, app, c.ID))
	}
	// Approve's locked path verifies and checks the expected active revision.
	// A concurrent member edit must cause a retry, never stale wish regeneration.
	c, err = s.approve(ctx, caller, c.ID)
	if err != nil && c.Status != Approved {
		if errors.Is(err, ErrVerification) && c.Verdict != nil && !c.Verdict.Pass {
			refusalTip = next
			err = fmt.Errorf("%w: %s", ErrVerification, upstreamVerificationCause(s, c))
		}
		return refuse(err, fmt.Sprintf("inspect the candidate with `bashy shape show %s %s`, then rerun its checks and activate with `bashy shape approve %s %s` after fixing the failure", app, out.Candidate, app, out.Candidate))
	}
	out.Status, out.Revision = "moved", c.Rev
	if diff != "" {
		out.Status = "reapplied"
	}
	s.LogDecision(c, "activation", "activated", joinDetail(c.ID, c.Rev))
	if err != nil {
		out.Cause = err.Error()
		out.Fix = fmt.Sprintf("finish recording the active candidate with `bashy shape approve %s %s`", app, out.Candidate)
		return out, fmt.Errorf("%w. Fix: %s", err, out.Fix)
	}
	return out, nil
}

func (s Service) upstreamAddedEffects(caller Caller, c Candidate) ([]string, error) {
	l, err := s.lock(caller)
	if err != nil {
		return nil, err
	}
	defer l.Release()
	dir, err := s.CandidateDir(s.candidateQueuePrincipal(c), c.ID)
	if err != nil {
		return nil, err
	}
	delta, err := candidateSpecDelta(c, dir)
	return delta.AddedEffects, err
}

type upstreamRefusal struct {
	Tip    string             `json:"tip"`
	Result UpstreamPullResult `json:"result"`
}

func upstreamShellArg(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func upstreamVerificationCause(s Service, c Candidate) string {
	detail := c.Verdict.Detail
	if home, err := s.home(); err == nil {
		if record, err := evidence.Read(home, c.Rev); err == nil {
			var failed []string
			for _, check := range record.Checks {
				if check.Status != evidence.StatusPass {
					failed = append(failed, check.Name)
				}
			}
			if len(failed) > 0 {
				detail = strings.TrimSpace(joinDetail(detail, "failed checks: "+strings.Join(failed, ", ")))
			}
			if len(record.Uncalled) > 0 {
				detail = strings.TrimSpace(joinDetail(detail, "unchecked functions: "+strings.Join(record.Uncalled, ", ")))
			}
		}
	}
	if detail == "" {
		detail = "verifier returned a failing verdict"
	}
	return detail
}

func upstreamAppName(route, fallback string) string {
	if endpoint, err := fleet.ParseOwnerAppBase(route); err == nil {
		return endpoint.App
	}
	return fallback
}

// A pull candidate has the old active revision as first parent and the new
// snapshot as second parent. This keeps the applied base recoverable after a
// refusal, crash or undo, independently of the last fetch on upstream.
func integratedSnapshot(repo *gogit.Repository, active, tip *object.Commit) (*object.Commit, error) {
	snapshots := map[plumbing.Hash]*object.Commit{}
	for c := tip; ; {
		if !plumbing.IsHash(fleet.SnapshotRevision(c)) || len(c.ParentHashes) > 1 {
			return nil, errors.New("upstream branch contains a non-snapshot commit")
		}
		snapshots[c.Hash] = c
		if len(c.ParentHashes) == 0 {
			break
		}
		var err error
		c, err = repo.CommitObject(c.ParentHashes[0])
		if err != nil {
			return nil, err
		}
	}
	for c := active; ; {
		if snapshot := snapshots[c.Hash]; snapshot != nil {
			return snapshot, nil
		}
		if len(c.ParentHashes) == 0 {
			return nil, errors.New("active copy has no upstream snapshot in its history")
		}
		for _, parent := range c.ParentHashes[1:] {
			if snapshot := snapshots[parent]; snapshot != nil {
				return snapshot, nil
			}
		}
		var err error
		c, err = repo.CommitObject(c.ParentHashes[0])
		if err != nil {
			return nil, err
		}
	}
}

func upstreamPatch(ctx context.Context, base, active *object.Commit) (diff string, added, paths []string, err error) {
	before, err := base.Tree()
	if err != nil {
		return "", nil, nil, err
	}
	after, err := active.Tree()
	if err != nil {
		return "", nil, nil, err
	}
	changes, err := object.DiffTreeWithOptions(ctx, before, after, nil)
	if err != nil {
		return "", nil, nil, err
	}
	p, err := changes.PatchContext(ctx)
	if err != nil {
		return "", nil, nil, err
	}
	for _, f := range p.FilePatches() {
		old, newFile := f.Files()
		var name string
		if newFile != nil {
			name = newFile.Path()
		} else {
			name = old.Path()
		}
		if f.IsBinary() || len(f.Chunks()) == 0 ||
			(old != nil && !upstreamTextMode(old.Mode())) ||
			(newFile != nil && !upstreamTextMode(newFile.Mode())) ||
			(old != nil && newFile != nil && old.Mode() != newFile.Mode()) ||
			(old == nil && newFile.Mode() != filemode.Regular) {
			return "", nil, nil, fmt.Errorf("cannot reapply non-text or mode-only member change in %q", name)
		}
		paths = append(paths, name)
		if old == nil {
			added = append(added, name)
		}
	}
	diff = p.String()
	if len(diff) == 0 || len(diff) > maxTransferBytes {
		return "", nil, nil, fmt.Errorf("member patch for %s must contain unified text up to 8 MiB", strings.Join(paths, ", "))
	}
	return diff, added, paths, nil
}

func upstreamTextMode(mode filemode.FileMode) bool {
	return mode == filemode.Regular || mode == filemode.Executable
}

func commitUpstreamCandidate(dir string, active, upstream plumbing.Hash, message, diff string, added []string) error {
	repo, err := gogit.PlainOpen(dir)
	if err != nil {
		return err
	}
	commit, err := repo.CommitObject(upstream)
	if err != nil {
		return err
	}
	if diff != "" {
		if err := applySourcePatch(dir, diff); err != nil {
			return &upstreamPatchError{err}
		}
		wt, err := repo.Worktree()
		if err != nil {
			return err
		}
		for _, name := range added {
			if err := wt.AddWithOptions(&gogit.AddOptions{Path: name, SkipStatus: true}); err != nil {
				return fmt.Errorf("stage member file %q: %w", name, err)
			}
		}
		rev, err := CommitCandidate(repo, Candidate{BaseRev: upstream.String(), Request: message})
		if err != nil {
			return err
		}
		commit, err = repo.CommitObject(plumbing.NewHash(rev))
		if err != nil {
			return err
		}
	}
	signature := object.Signature{Name: "bashy shape", Email: "shape@bashy.invalid", When: time.Now()}
	merged := &object.Commit{
		Author: signature, Committer: signature, TreeHash: commit.TreeHash,
		Message: "shape: " + message + "\n", ParentHashes: []plumbing.Hash{active, upstream},
	}
	encoded := repo.Storer.NewEncodedObject()
	if err := merged.Encode(encoded); err != nil {
		return err
	}
	hash, err := repo.Storer.SetEncodedObject(encoded)
	if err != nil {
		return err
	}
	return repo.Storer.SetReference(plumbing.NewHashReference(plumbing.HEAD, hash))
}

type upstreamPatchError struct{ cause error }

func (e *upstreamPatchError) Error() string { return e.cause.Error() }
func (e *upstreamPatchError) Unwrap() error { return e.cause }
