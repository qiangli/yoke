package sdlc

import (
	"context"
	"fmt"
	"net/http"
	"strings"
)

// Post-merge safety for PRs merged with no human in the loop (the safety net
// that replaces a person). The PR lane (github_pr.go) calls it through its
// AfterPRMerge step after every merge it performs:
//
//	PostMergeCheck(ctx, cfg, pr, mergeCommit, gateClass, opts)
//
// Flow: run the class's gates from pull_requests: (the same gate set, the
// same sandbox and the same SDLC_PR_* values as pre-merge) on a checkout of
// the merge commit. A red that the pre-merge run on the same gate did not
// show is attributed to the merge; an attributed regression is auto-reverted
// with a revert commit on main (GitHub Git Data API, ref updated without
// force — never a force-push, never a history rewrite), the PR is reopened
// (or a follow-up issue referencing it is opened) with the failing evidence,
// and the author's agent is notified.
//
// The kill switch (merge.pause_auto_merge) is not here: it holds the merge
// at the PR lane's one merge decision point, applyPRDecision.

// PullRequest is the merged PR PostMergeCheck takes. It carries no PR text
// (title, body): only numbers, names and paths.
type PullRequest struct {
	Repo        string   `json:"repo"` // owner/name
	Number      int      `json:"number"`
	URL         string   `json:"url,omitempty"`
	Author      string   `json:"author,omitempty"`       // GitHub login of the author
	AuthorAgent string   `json:"author_agent,omitempty"` // fleet agent name for the author, when known
	BaseBranch  string   `json:"base_branch,omitempty"`  // default branch the PR merged into (default "main")
	RiskClass   string   `json:"risk_class,omitempty"`   // a pull_requests.classes name; empty means default_class
	CloneURL    string   `json:"clone_url,omitempty"`    // default https://github.com/<repo>.git
	Files       []string `json:"files,omitempty"`        // SDLC_PR_FILES for the gates
	Apps        []string `json:"apps,omitempty"`         // SDLC_PR_APPS for the gates
}

// PostMergeOptions carries the injectable seams for PostMergeCheck. Zero
// fields get the production defaults, so the merge step can pass a zero
// value; tests pass fakes.
type PostMergeOptions struct {
	// Dir is a checkout of the merge commit; empty clones one (mergeCheckout).
	// Either way the gates run only inside the sandbox, as pre-merge.
	Dir string
	// Token is the GitHub token; empty resolves via GitHubToken().
	Token string
	// PreMerge holds the pre-merge gate results for the same gate set, used
	// for attribution. Nil means no pre-merge record: every post-merge red
	// is then attributed to the merge (fail closed).
	PreMerge []PRGateResult
	// Notify delivers the author-agent notification; nil posts it as a PR
	// comment (the default, always available with just a token).
	Notify func(ctx context.Context, pr PullRequest, evidence string) error
}

// PostMergeResult is the recorded outcome of PostMergeCheck. Status is "ok"
// (gates green, or every red already showed pre-merge), "reverted" (an
// attributed regression was reverted and the PR reopened), or "error".
type PostMergeResult struct {
	SchemaVersion string         `json:"schema_version"`
	Status        string         `json:"status"`
	PR            PullRequest    `json:"pr"`
	MergeCommit   string         `json:"merge_commit"`
	GateClass     string         `json:"gate_class"`
	Gates         []PRGateResult `json:"gates,omitempty"`
	Regressions   []PRGateResult `json:"regressions,omitempty"`
	RevertCommit  string         `json:"revert_commit,omitempty"`
	Reopened      bool           `json:"reopened,omitempty"`
	FollowUpURL   string         `json:"follow_up_url,omitempty"`
	Notified      string         `json:"notified,omitempty"`
	Evidence      string         `json:"evidence,omitempty"`
}

// PauseAutoMergeSetting is the one documented kill-switch setting.
const PauseAutoMergeSetting = "merge.pause_auto_merge"

// LabelReverted marks a PR whose merge was auto-reverted post-merge.
const LabelReverted = "sdlc:reverted"

// AutoMergePaused reports whether the kill switch is set.
func (cfg Config) AutoMergePaused() bool { return cfg.Merge.PauseAutoMerge }

// KillSwitchNote names the switch and how to clear it. It returns "" when
// the switch is off so callers can print it unconditionally when paused.
func KillSwitchNote(cfg Config) string {
	if !cfg.AutoMergePaused() {
		return ""
	}
	return "auto-merge is PAUSED by " + PauseAutoMergeSetting + "=true in .bashy/sdlc.yaml; PRs are evaluated and recorded but not merged; clear it by setting " + PauseAutoMergeSetting + ": false in .bashy/sdlc.yaml, then run: bashy sdlc doctor"
}

// regressionsOf returns the post-merge reds the pre-merge run on the same
// gate (matched by command) did not show. Those are attributed to the merge.
func regressionsOf(pre, post []PRGateResult) []PRGateResult {
	preRed := map[string]bool{}
	for _, g := range pre {
		if g.Status == gateFail || g.Status == gateError {
			preRed[g.Run] = true
		}
	}
	var out []PRGateResult
	for _, g := range post {
		if g.Status == gateFail && !preRed[g.Run] {
			out = append(out, g)
		}
	}
	return out
}

func gateEvidence(pr PullRequest, mergeCommit string, regressions []PRGateResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Post-merge safety: PR #%d merge commit %s broke %d gate(s) that were green pre-merge. The merge has been auto-reverted on main.\n", pr.Number, mergeCommit, len(regressions))
	for _, g := range regressions {
		fmt.Fprintf(&b, "\n- gate `%s` (`%s`) failed post-merge (exit %d, %s):\n\n```text\n%s\n```\n", g.Name, g.Run, g.ExitCode, g.Sandbox, strings.ReplaceAll(truncateOutput(g.Output, 2000), "```", "'''"))
	}
	fmt.Fprintf(&b, "\nFix: address the failing gate(s) above on a new branch and open a fresh PR; do not re-merge #%d as-is.\n", pr.Number)
	return b.String()
}

func truncateOutput(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "\n... (truncated)"
}

// PostMergeCheck is the seam the PR lane calls after a merge, with the PR,
// the merge commit and the gate (risk) class. It runs the class's gates from
// pull_requests: in the sandbox on the merge commit. On an attributed
// regression it reverts the merge on main, reopens the PR (or opens a
// follow-up referencing it) with the failing evidence, and notifies the
// author's agent. A token is required for the revert/reopen writes; gates
// still run and the regression is reported without one.
func PostMergeCheck(ctx context.Context, cfg Config, pr PullRequest, mergeCommit, gateClass string, opts PostMergeOptions) (PostMergeResult, error) {
	if strings.TrimSpace(pr.Repo) == "" {
		return PostMergeResult{}, fmt.Errorf("sdlc: post-merge check requires the PR repository (owner/name); fix: pass the merged PR with Repo set, then re-run the merge step")
	}
	if pr.Number <= 0 {
		return PostMergeResult{}, fmt.Errorf("sdlc: post-merge check requires the PR number; fix: pass the merged PR with Number set, then re-run the merge step")
	}
	if strings.TrimSpace(mergeCommit) == "" {
		return PostMergeResult{}, fmt.Errorf("sdlc: post-merge check requires the merge commit SHA; fix: pass the merge commit returned by the merge step, then re-run the merge step")
	}
	if strings.TrimSpace(gateClass) == "" {
		gateClass = pr.RiskClass
	}
	if strings.TrimSpace(pr.BaseBranch) == "" {
		pr.BaseBranch = "main"
	}
	res := PostMergeResult{SchemaVersion: schemaVersion, Status: "ok", PR: pr, MergeCommit: mergeCommit, GateClass: gateClass}

	pc := cfg.PullRequests
	gates, err := pc.GatesFor(gateClass)
	if err != nil {
		res.Status = "error"
		return res, err
	}
	dir := opts.Dir
	if dir == "" {
		d, cleanup, err := mergeCheckout(ctx, pr, mergeCommit)
		if err != nil {
			res.Status = "error"
			return res, fmt.Errorf("sdlc: check out merge commit %s of PR #%d for the post-merge gates: %w; fix: check the gate host's git and network, then re-run the gates on %s", shortSHA(mergeCommit), pr.Number, err, mergeCommit)
		}
		if cleanup != nil {
			defer cleanup()
		}
		dir = d
	}
	env := prGateEnv(pr.Number, pr.BaseBranch, mergeCommit, gateClass, pr.Files, pr.Apps)
	res.Gates = runPRGates(ctx, pc, dir, env, gates, true)
	for _, g := range res.Gates {
		if g.Status == gateError {
			res.Status = "error"
			return res, fmt.Errorf("sdlc: post-merge gate %s on PR #%d could not run: %s; fix: make `bashy oci run` work on the gate host (`bashy oci info`), then re-run the gates on %s", g.Name, pr.Number, g.Error, mergeCommit)
		}
	}
	res.Regressions = regressionsOf(opts.PreMerge, res.Gates)
	if len(res.Regressions) == 0 {
		return res, nil
	}
	res.Evidence = gateEvidence(pr, mergeCommit, res.Regressions)

	token := strings.TrimSpace(opts.Token)
	if token == "" {
		token = GitHubToken()
	}
	if token == "" {
		res.Status = "error"
		return res, fmt.Errorf("sdlc: PR #%d broke %d gate(s) post-merge but no GitHub token is available to revert merge %s; fix: set GITHUB_TOKEN and re-run the merge step, or revert manually with: git revert -m 1 %s", pr.Number, len(res.Regressions), mergeCommit, mergeCommit)
	}

	revertSHA, err := revertMergeCommit(ctx, pr.Repo, pr.BaseBranch, mergeCommit, pr, token)
	if err != nil {
		res.Status = "error"
		return res, err
	}
	res.RevertCommit = revertSHA
	res.Status = "reverted"

	// Reopen with evidence; a merged PR cannot always be reopened, so fall
	// back to a follow-up issue referencing it. Either way the evidence and
	// the author-agent notification land on the forge.
	evidence := res.Evidence + "\nRevert commit: " + revertSHA + "\n"
	reopened, ferr := reopenPRWithEvidence(ctx, pr, evidence, token)
	res.Reopened = reopened
	if ferr != nil {
		followURL, cerr := openFollowUpIssue(ctx, pr, evidence, token)
		if cerr != nil {
			return res, fmt.Errorf("sdlc: reverted PR #%d (%s) but could not reopen it or open a follow-up: %v; fix: comment the evidence on PR #%d manually, then re-run: bashy sdlc doctor", pr.Number, revertSHA, cerr, pr.Number)
		}
		res.FollowUpURL = followURL
	}
	_ = applyGitHubLabels(ctx, pr.Repo, pr.Number, []string{LabelReverted}, token)

	notify := opts.Notify
	if notify == nil {
		notify = func(ctx context.Context, pr PullRequest, evidence string) error {
			who := pr.AuthorAgent
			if who == "" {
				who = pr.Author
			}
			if who == "" {
				who = "author"
			}
			body := fmt.Sprintf("Author agent %s: PR #%d was auto-reverted post-merge (revert %s). Failing evidence is on the PR; please fix the gate(s) and open a fresh PR.", who, pr.Number, revertSHA)
			return commentGitHubIssue(ctx, pr.Repo, pr.Number, body, token)
		}
	}
	if err := notify(ctx, pr, evidence); err != nil {
		return res, fmt.Errorf("sdlc: reverted PR #%d (%s) but notifying the author's agent failed: %w; fix: comment on PR #%d manually, then check the token with: bashy sdlc doctor", pr.Number, revertSHA, err, pr.Number)
	}
	res.Notified = pr.AuthorAgent
	if res.Notified == "" {
		res.Notified = pr.Author
	}
	return res, nil
}

// revertMergeCommit creates a revert commit on base via the Git Data API:
// a new commit whose tree is the merge commit's first parent's tree, parented
// on the current base head, then the ref is updated without force. It never
// force-pushes and never rewrites history.
func revertMergeCommit(ctx context.Context, repo, base, mergeCommit string, pr PullRequest, token string) (string, error) {
	var mc struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
		Parents []struct {
			SHA string `json:"sha"`
		} `json:"parents"`
	}
	if err := githubJSON(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/git/commits/%s", repo, mergeCommit), token, nil, &mc); err != nil {
		return "", fmt.Errorf("sdlc: read merge commit %s to revert PR #%d: %w; fix: check the merge commit exists, or revert manually with: git revert -m 1 %s", mergeCommit, pr.Number, err, mergeCommit)
	}
	if len(mc.Parents) == 0 {
		return "", fmt.Errorf("sdlc: merge commit %s has no parent to revert to; fix: revert PR #%d manually with: git revert -m 1 %s", mergeCommit, pr.Number, mergeCommit)
	}
	var parent struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}
	if err := githubJSON(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/git/commits/%s", repo, mc.Parents[0].SHA), token, nil, &parent); err != nil {
		return "", fmt.Errorf("sdlc: read parent of merge commit %s to revert PR #%d: %w; fix: revert manually with: git revert -m 1 %s", mergeCommit, pr.Number, err, mergeCommit)
	}
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := githubJSON(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/git/ref/heads/%s", repo, base), token, nil, &ref); err != nil {
		return "", fmt.Errorf("sdlc: read %s head to revert PR #%d: %w; fix: revert manually with: git revert -m 1 %s", base, pr.Number, err, mergeCommit)
	}
	if ref.Object.SHA != mergeCommit {
		return "", fmt.Errorf("sdlc: %s head %s is not merge commit %s, so an automatic tree revert would drop later commits; fix: revert manually with: git revert -m 1 %s", base, ref.Object.SHA, mergeCommit, mergeCommit)
	}
	var created struct {
		SHA string `json:"sha"`
	}
	body := map[string]any{
		"message": fmt.Sprintf("Revert merge of PR #%d\n\nAuto-reverted by post-merge safety: a gate that was green pre-merge failed on merged %s.", pr.Number, base),
		"tree":    parent.Tree.SHA,
		"parents": []string{ref.Object.SHA},
	}
	if err := githubJSON(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/git/commits", repo), token, body, &created); err != nil {
		return "", fmt.Errorf("sdlc: create revert commit for PR #%d: %w; fix: revert manually with: git revert -m 1 %s", pr.Number, err, mergeCommit)
	}
	if created.SHA == "" {
		return "", fmt.Errorf("sdlc: GitHub created no revert commit for PR #%d; fix: revert manually with: git revert -m 1 %s", pr.Number, mergeCommit)
	}
	// Non-force ref update: fails rather than rewriting history if main moved.
	if err := githubJSON(ctx, http.MethodPatch, fmt.Sprintf("/repos/%s/git/refs/heads/%s", repo, base), token, map[string]any{"sha": created.SHA, "force": false}, nil); err != nil {
		return "", fmt.Errorf("sdlc: point %s at revert commit %s for PR #%d: %w; fix: push the revert commit without force, or revert manually with: git revert -m 1 %s", base, created.SHA, pr.Number, err, mergeCommit)
	}
	return created.SHA, nil
}

// reopenPRWithEvidence reopens the PR and posts the failing evidence on it.
func reopenPRWithEvidence(ctx context.Context, pr PullRequest, evidence, token string) (bool, error) {
	if err := githubJSON(ctx, http.MethodPatch, fmt.Sprintf("/repos/%s/pulls/%d", pr.Repo, pr.Number), token, map[string]string{"state": "open"}, nil); err != nil {
		return false, err
	}
	if err := commentGitHubIssue(ctx, pr.Repo, pr.Number, evidence, token); err != nil {
		return true, fmt.Errorf("sdlc: reopened PR #%d but posting evidence failed: %w; fix: comment the evidence on PR #%d manually", pr.Number, err, pr.Number)
	}
	return true, nil
}

// openFollowUpIssue opens a new issue referencing the reverted PR, carrying
// the same evidence, for forges that refuse to reopen a merged PR.
func openFollowUpIssue(ctx context.Context, pr PullRequest, evidence, token string) (string, error) {
	var out struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
	}
	body := map[string]string{
		"title": fmt.Sprintf("Post-merge revert follow-up for PR #%d", pr.Number),
		"body":  fmt.Sprintf("PR #%d was merged and auto-reverted after a post-merge gate regression.\n\n%s", pr.Number, evidence),
	}
	if err := githubJSON(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/issues", pr.Repo), token, body, &out); err != nil {
		return "", err
	}
	return out.HTMLURL, nil
}
