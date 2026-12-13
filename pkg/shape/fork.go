package shape

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	ygit "github.com/qiangli/yoke/git"
	"github.com/qiangli/yoke/pkg/src"
)

const forkTier = "fork"

const reviewForkFix = "review and merge a local change with bashy src pr open and bashy src pr merge"

func (s Service) outgoingFork() ([]OutgoingChange, error) {
	home, err := s.home()
	if err != nil {
		return nil, fmt.Errorf("shape: cannot locate bashy home: %w; check BASHY_HOME", err)
	}
	source, err := src.ResolveForkSource(home, s.App.Name)
	if err != nil {
		return nil, err
	}
	repo, err := gogit.PlainOpen(source.Dir)
	if err != nil {
		return nil, fmt.Errorf("shape: cannot read src tree: %w; repair the src checkout", err)
	}
	prs, err := src.ListPRs(home, s.App.Name)
	if err != nil {
		return nil, fmt.Errorf("shape: cannot list local PRs: %w; check bashy src pr list", err)
	}
	var out []OutgoingChange
	for _, pr := range prs {
		base, err := src.ReviewedPatch(home, pr)
		if err != nil {
			continue
		}
		change := OutgoingChange{ID: pr.ID, Title: pr.Title, Base: base, Candidate: pr.HeadSHA, Status: map[string]string{forkTier: "outgoing"}}
		if _, err := reviewedForkChanges(repo, base, pr.HeadSHA); err != nil {
			change.Status[forkTier] = "warning"
			change.Warning = fmt.Sprintf("%v; correct the change and merge a new local PR", err)
		}
		out = append(out, change)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("shape: %s has no exportable reviewed local PR; %s", s.App.Name, reviewForkFix)
	}
	return out, nil
}

type forkGitHub struct {
	base, token string
}

func (g forkGitHub) request(ctx context.Context, method, endpoint string, payload, out any) error {
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, g.base+endpoint, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+g.token)
	req.Header.Set("Accept", "application/vnd.github+json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("GitHub %s %s returned %s", method, endpoint, resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}

type forkPullRequest struct {
	URL  string `json:"html_url"`
	Head struct {
		Repo forkRepository `json:"repo"`
	} `json:"head"`
}

func (g forkGitHub) findPR(ctx context.Context, target, fork, branch string) (string, error) {
	query := url.Values{"head": {githubOwner(fork) + ":" + branch}, "state": {"all"}}
	var prs []forkPullRequest
	if err := g.request(ctx, http.MethodGet, "/repos/"+target+"/pulls?"+query.Encode(), nil, &prs); err != nil {
		return "", err
	}
	for _, pr := range prs {
		if strings.EqualFold(pr.Head.Repo.Name, fork) && pr.URL != "" {
			return pr.URL, nil
		}
	}
	return "", nil
}

type forkRepository struct {
	Name    string          `json:"full_name"`
	Base    string          `json:"default_branch"`
	Clone   string          `json:"clone_url"`
	Fork    bool            `json:"fork"`
	Private bool            `json:"private"`
	Parent  *forkRepository `json:"parent"`
	Source  *forkRepository `json:"source"`
}

func forkSlug(raw string) string {
	name := repositoryName(raw)
	if name == "" && filepath.IsAbs(raw) {
		name = filepath.Base(filepath.Dir(raw)) + "/" + strings.TrimSuffix(filepath.Base(raw), ".git")
	}
	owner, repo, ok := strings.Cut(name, "/")
	if !ok || owner == "" || repo == "" {
		return ""
	}
	for _, c := range owner + repo {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("._-", c)) {
			return ""
		}
	}
	if repo == "." || repo == ".." || owner == "." || owner == ".." {
		return ""
	}
	return name
}

func githubForkURL(raw string) bool {
	if strings.HasPrefix(raw, "git@github.com:") {
		return true
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && strings.EqualFold(u.Host, "github.com") && u.User == nil && u.RawQuery == "" && u.Fragment == ""
}

func githubOwner(name string) string {
	owner, _, _ := strings.Cut(name, "/")
	return owner
}

func (s Service) pushFork(ctx context.Context, id string) (PushResult, error) {
	home, err := s.home()
	if err != nil {
		return PushResult{}, fmt.Errorf("shape: cannot locate bashy home: %w; check BASHY_HOME", err)
	}
	source, err := src.ResolveForkSource(home, s.App.Name)
	if err != nil {
		return PushResult{}, err
	}
	if _, err := strconv.ParseUint(id, 10, 64); err != nil {
		return PushResult{}, fmt.Errorf("shape: %q is not a local PR number; choose one from bashy src pr list", id)
	}
	pr, err := src.GetPR(home, id)
	if err != nil || pr.Repo != s.App.Name {
		return PushResult{}, fmt.Errorf("shape: no local PR %s for %s; %s", id, s.App.Name, reviewForkFix)
	}
	base, err := src.ReviewedPatch(home, pr)
	if err != nil {
		return PushResult{}, err
	}
	local, err := gogit.PlainOpen(source.Dir)
	if err != nil {
		return PushResult{}, fmt.Errorf("shape: cannot read src tree: %w; repair the src checkout", err)
	}
	changes, err := reviewedForkChanges(local, base, pr.HeadSHA)
	if err != nil {
		return PushResult{}, fmt.Errorf("shape: cannot promote the reviewed patch: %w; correct the change and merge a new local PR", err)
	}

	setFork := "bashy src upstream set --tier fork " + source.TierKey + " <fork-url>"
	forkURL, err := src.ConfiguredTier(home, source.TierKey, forkTier)
	if err != nil {
		return PushResult{}, fmt.Errorf("shape: cannot read the fork tier: %w; check the src upstream configuration and run %s", err, setFork)
	}
	targetName := repositoryName(source.TargetURL)
	api, customAPI := forkAPIBase(s.Options.forkAPI)
	token := promotionToken()
	gh := forkGitHub{base: api, token: token}
	if forkURL == "" {
		if token != "" {
			var user struct{ Login string }
			if gh.request(ctx, http.MethodGet, "/user", nil, &user) == nil && strings.EqualFold(user.Login, githubOwner(targetName)) {
				return PushResult{}, fmt.Errorf("shape: GitHub cannot fork %s into its owning account; use %s with a fork under another account or organization", targetName, setFork)
			}
		}
		return PushResult{}, fmt.Errorf("shape: fork tier for %s is not configured; run %s (with your approval, bashy gh repo fork %s can create the fork)", targetName, setFork, targetName)
	}
	forkName := forkSlug(forkURL)
	if forkName == "" || (!customAPI && !githubForkURL(forkURL)) {
		return PushResult{}, fmt.Errorf("shape: cannot identify the configured GitHub fork; run %s with its GitHub URL", setFork)
	}
	if strings.EqualFold(githubOwner(forkName), githubOwner(targetName)) {
		return PushResult{}, fmt.Errorf("shape: GitHub cannot fork %s into its owning account; use %s with a fork under another account or organization", targetName, setFork)
	}
	if token == "" {
		return PushResult{}, fmt.Errorf("shape: GitHub authentication is missing; set GH_TOKEN or GITHUB_TOKEN with access to the fork and permission to open the PR")
	}

	var target, fork forkRepository
	if err := gh.request(ctx, http.MethodGet, "/repos/"+targetName, nil, &target); err != nil {
		return PushResult{}, fmt.Errorf("shape: cannot read the target repository: %w; check token access and retry", err)
	}
	if err := gh.request(ctx, http.MethodGet, "/repos/"+forkName, nil, &fork); err != nil {
		return PushResult{}, fmt.Errorf("shape: cannot read the fork repository: %w; check token access and run %s", err, setFork)
	}
	isTarget := func(r *forkRepository) bool { return r != nil && strings.EqualFold(r.Name, targetName) }
	if target.Private || !strings.EqualFold(target.Name, targetName) {
		return PushResult{}, fmt.Errorf("shape: the public target %s could not be confirmed; check the src tree lineage or canonical repository", targetName)
	}
	if !fork.Fork || !strings.EqualFold(fork.Name, forkName) || !(isTarget(fork.Parent) || isTarget(fork.Source)) {
		return PushResult{}, fmt.Errorf("shape: configured destination is not a fork of %s; run %s with a fork of that repository", targetName, setFork)
	}

	sig, err := forkIdentity(ctx, source.Dir)
	if err != nil {
		return PushResult{}, err
	}
	if when, err := time.Parse(time.RFC3339, pr.MergedAt); err == nil {
		sig.When = when
	}
	return s.buildForkPR(ctx, home, source, local, changes, sig, gh, target, targetName, forkName, forkURL, pr, customAPI)
}

// forkAPIBase is the GitHub API root of a fork promotion. A test or a GitHub
// Enterprise Server names its own ($GITHUB_API_URL, as in GitHub Actions); a
// custom API also supplies the fork and clone URLs.
func forkAPIBase(option string) (string, bool) {
	api := option
	if api == "" {
		api = strings.TrimRight(strings.TrimSpace(os.Getenv("GITHUB_API_URL")), "/")
	}
	if api == "" {
		return "https://api.github.com", false
	}
	return api, true
}

func reviewedForkChanges(repo *gogit.Repository, base, head string) (object.Changes, error) {
	if !plumbing.IsHash(base) || !plumbing.IsHash(head) {
		return nil, fmt.Errorf("reviewed PR revisions are invalid")
	}
	b, err := repo.CommitObject(plumbing.NewHash(base))
	if err != nil {
		return nil, err
	}
	h, err := repo.CommitObject(plumbing.NewHash(head))
	if err != nil {
		return nil, err
	}
	changes, err := forkChanges(b, h)
	if err == nil && len(changes) == 0 {
		err = fmt.Errorf("reviewed patch has no source changes")
	}
	return changes, err
}

func forkIdentity(ctx context.Context, dir string) (*object.Signature, error) {
	name, _, nameErr := ygit.ConfigGetWithContext(ctx, dir, "user.name")
	email, _, emailErr := ygit.ConfigGetWithContext(ctx, dir, "user.email")
	name, email = strings.TrimSpace(name), strings.TrimSpace(email)
	if nameErr != nil || emailErr != nil || name == "" || email == "" || strings.ContainsAny(name+email, "\r\n\x00<>") {
		return nil, fmt.Errorf("shape: missing or invalid signing identity; configure git user.name and user.email for the src tree")
	}
	return &object.Signature{Name: name, Email: email, When: time.Now()}, nil
}

func (s Service) buildForkPR(ctx context.Context, home string, source src.ForkSource, local *gogit.Repository,
	changes object.Changes, sig *object.Signature, gh forkGitHub, target forkRepository, targetName, forkName, forkURL string, pr src.PR, customAPI bool,
) (result PushResult, err error) {
	branch := "shape-fork/" + pr.HeadSHA
	if url, err := gh.findPR(ctx, targetName, forkName, branch); err != nil {
		return result, fmt.Errorf("shape: cannot check for an existing PR: %w; check token access and retry", err)
	} else if url != "" {
		return PushResult{Branch: branch, PR: url, Scrub: "skipped (PR already exists)"}, nil
	}
	cache := filepath.Join(home, "cache", "shape")
	if err := os.MkdirAll(cache, 0700); err != nil {
		return result, fmt.Errorf("shape: cannot create the promotion cache: %w; check bashy home permissions", err)
	}
	temp, err := os.MkdirTemp(cache, "fork-")
	if err != nil {
		return result, fmt.Errorf("shape: cannot create a promotion folder: %w; check cache permissions and free space", err)
	}
	defer func() {
		if e := os.RemoveAll(temp); e != nil && err == nil {
			err = fmt.Errorf("shape: could not remove promotion folder %s: %w; remove it from the cache", temp, e)
		}
	}()
	dir := filepath.Join(temp, "checkout")
	cloneURL := source.TargetURL
	if customAPI && target.Clone != "" {
		cloneURL = target.Clone
	}
	base := plumbing.NewBranchReferenceName(target.Base)
	if target.Base == "" || base.Validate() != nil {
		return result, fmt.Errorf("shape: target has no usable default branch; configure a default branch in GitHub and retry")
	}
	repo, err := gogit.PlainCloneContext(ctx, dir, false, &gogit.CloneOptions{URL: cloneURL, ReferenceName: base, SingleBranch: true, Tags: gogit.NoTags})
	if err != nil {
		return result, fmt.Errorf("shape: cannot clone the target default branch: %w; check repository access and retry", err)
	}
	wt, err := repo.Worktree()
	if err == nil {
		err = wt.Checkout(&gogit.CheckoutOptions{Branch: plumbing.NewBranchReferenceName(branch), Create: true})
	}
	if err != nil {
		return result, fmt.Errorf("shape: cannot prepare the fork branch: %w; check the target branch and retry", err)
	}

	targetHead, err := repo.Head()
	if err != nil {
		return result, fmt.Errorf("shape: cannot read the target head: %w; check the target default branch and retry", err)
	}
	targetCommit, err := repo.CommitObject(targetHead.Hash())
	if err != nil {
		return result, fmt.Errorf("shape: cannot read the target commit: %w; check the target default branch and retry", err)
	}
	targetTree, err := targetCommit.Tree()
	if err != nil {
		return result, fmt.Errorf("shape: cannot read the target files: %w; check the target default branch and retry", err)
	}
	if err := applyForkPatch(dir, source.Path, targetTree, local, changes); err != nil {
		return result, fmt.Errorf("shape: cannot replay the reviewed patch onto %s: %w; run bashy src upgrade %s <release-commit> first and review the rebased change", target.Base, err, pr.Repo)
	}

	if source.Path != "" {
		generate := s.Options.forkGenerate
		if generate == nil {
			generate = func(ctx context.Context, dir string) error {
				cmd := exec.CommandContext(ctx, "go", "generate", "./internal/agentos/adapterembed")
				cmd.Dir = dir
				cmd.Env = forkToolEnv()
				return cmd.Run()
			}
		}
		if err := generate(ctx, dir); err != nil {
			return result, fmt.Errorf("shape: embedded mirror generation failed: %w; check the Go toolchain and run go generate ./internal/agentos/adapterembed in the target checkout", err)
		}
	}
	if err := stageForkPatch(wt, source.Path, changes); err != nil {
		return result, fmt.Errorf("shape: cannot stage the source patch: %w; correct the local PR or embedded mirror and retry", err)
	}
	name := source.TierKey
	if source.Path != "" {
		name = path.Base(source.Path)
	}
	title := "Update " + name
	if _, err := wt.Commit(title+"\n\nSigned-off-by: "+sig.Name+" <"+sig.Email+">\n", &gogit.CommitOptions{Author: sig, Committer: sig}); err != nil {
		return result, fmt.Errorf("shape: could not commit the source patch: %w; check whether the target already contains the change", err)
	}
	result.Scrub, err = scrubFork(ctx, dir, repo)
	if err != nil {
		return result, err
	}
	result.Branch = branch
	if err := pushBranch(ctx, repo, forkURL, branch); err != nil {
		return result, fmt.Errorf("shape: pushing to the fork failed: %w; check fork write access and whether the branch already exists", err)
	}
	var opened forkPullRequest
	head := githubOwner(forkName) + ":" + branch
	payload := map[string]string{"title": title, "head": head, "head_repo": path.Base(forkName), "base": target.Base}
	if err := gh.request(ctx, http.MethodPost, "/repos/"+targetName+"/pulls", payload, &opened); err != nil {
		if url, checkErr := gh.findPR(ctx, targetName, forkName, branch); checkErr == nil && url != "" {
			result.PR = url
			return result, nil
		}
		return result, fmt.Errorf("shape: fork branch %s was pushed but PR creation failed: %w; check pull request permissions or open the PR from that branch on GitHub", branch, err)
	}
	if opened.URL == "" {
		return result, fmt.Errorf("shape: GitHub returned no PR URL; check open pull requests for fork branch %s", branch)
	}
	result.PR = opened.URL
	return result, nil
}

func stageForkPatch(wt *gogit.Worktree, prefix string, changes object.Changes) error {
	reviewed := make(map[string]bool)
	for _, change := range changes {
		for _, entry := range []object.ChangeEntry{change.From, change.To} {
			if entry.Name != "" {
				reviewed[path.Join(prefix, entry.Name)] = true
			}
		}
	}
	status, err := wt.Status()
	if err != nil {
		return err
	}
	mirror := ""
	if prefix != "" {
		mirror = "internal/agentos/adapterembed/" + prefix + "/"
	}
	for name := range status {
		if !reviewed[name] {
			if mirror == "" || !strings.HasPrefix(name, mirror) {
				return fmt.Errorf("unexpected change outside the reviewed paths and mapped mirror at %q", name)
			}
			if err := validForkPath(strings.TrimPrefix(name, mirror)); err != nil {
				return err
			}
		}
		if _, err := wt.Add(name); err != nil {
			return err
		}
	}
	return nil
}

func forkToolEnv() []string {
	env := []string{"GOWORK=off", "GIT_TERMINAL_PROMPT=0"}
	for _, key := range []string{"PATH", "HOME", "USERPROFILE", "SYSTEMROOT", "TMPDIR", "TEMP", "GOCACHE", "GOPATH", "GOTOOLCHAIN"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}

// Run the target's existing scrub gate from the base revision. The
// proposed change cannot substitute its own gate or give it credentials.
func scrubFork(ctx context.Context, dir string, repo *gogit.Repository) (string, error) {
	head, err := repo.Head()
	if err != nil {
		return "", fmt.Errorf("shape: cannot locate the commit to scrub: %w; rebuild the proposal", err)
	}
	commit, err := repo.CommitObject(head.Hash())
	if err != nil {
		return "", fmt.Errorf("shape: cannot read the commit to scrub: %w; rebuild the proposal", err)
	}
	base, err := commit.Parent(0)
	if err != nil {
		return "", fmt.Errorf("shape: cannot locate the target scrub gate: %w; check the target default branch", err)
	}
	for _, name := range []string{"script/scrub-gate.sh", "scripts/scrub-gate.sh"} {
		file, err := base.File(name)
		if err != nil {
			continue
		}
		if file.Mode.IsRegular() {
			patterns, err := file.Contents()
			if err != nil {
				return "", fmt.Errorf("shape: cannot read %s: %w; check the target scrub gate", name, err)
			}
			bash, err := exec.LookPath("bash")
			if err != nil {
				return name + " skipped (bash unavailable)", nil
			}
			scriptDir := filepath.Join(dir, filepath.Dir(name))
			info, err := os.Lstat(scriptDir)
			if err != nil || !info.IsDir() {
				return "", fmt.Errorf("shape: the target scrub script directory was changed by the patch; restore it and merge a new local PR")
			}
			trusted, err := os.CreateTemp(scriptDir, ".shape-scrub-*.sh")
			if err != nil {
				return "", fmt.Errorf("shape: cannot prepare %s: %w; check cache permissions", name, err)
			}
			defer os.Remove(trusted.Name())
			_, writeErr := trusted.WriteString(patterns)
			closeErr := trusted.Close()
			if writeErr != nil || closeErr != nil {
				return "", fmt.Errorf("shape: cannot write temporary scrub script; check cache permissions and free space")
			}
			cmd := exec.CommandContext(ctx, bash, trusted.Name(), "--all")
			cmd.Dir = dir
			cmd.Env = forkToolEnv()
			if err := cmd.Run(); err != nil {
				return "", fmt.Errorf("shape: %s rejected the checkout or could not run: %w; run %s --all in the target and remove matching content or repair the gate", name, err, name)
			}
			return name + " passed", nil
		}
	}
	return "skipped (target has no scrub-gate script)", nil
}
