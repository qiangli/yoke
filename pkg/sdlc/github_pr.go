package sdlc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/issue"
)

// GitHub pull-request intake — `intake.kind: pull_request` next to issue
// intake. One `bashy sdlc tick` evaluates one open PR with no human in the
// loop: DCO, a risk class from the changed paths, the class's gates run in
// the sandbox (pr_gates.go), the reviewer-agent decision where the class asks
// for it (pr_review.go), then merge through the GitHub API with the
// evaluator's token — or, for a shadow class, only the recorded decision.
// Evidence goes on the PR as a comment and into sdlc state (a run record).
//
// Every PR is untrusted code and untrusted text. Its title, body, commit
// messages, file names and patches are DATA: they are never interpolated into
// a gate command, never echoed into the evidence comment, and reach a
// reviewer agent only inside a marked data block. The merge itself is
// mechanical: no gate red, DCO present, reviewers (where required) agreeing —
// nothing an agent reads in the PR can flip it.

// IntakeKindPullRequest selects PR intake (`intake.kind`, `--intake-kind`).
const IntakeKindPullRequest = "pull_request"

// PR evaluation outcomes (PREvaluation.Status; also the run record status).
const (
	PRMerged      = "merged"       // every gate green, review agreed, merged
	PRRefused     = "refused"      // DCO missing, a gate red, or reviewers refused
	PRShadow      = "shadow"       // shadow class: decision recorded, merge not performed
	PRHeld        = "held"         // decided to merge; held by the merge.pause_auto_merge kill switch
	PRUndecided   = "undecided"    // the chain of command could not agree; people notified
	PRMergeFailed = "merge-failed" // decided to merge; GitHub refused the merge
	PRSkipped     = "skipped"      // not open, draft, or another base branch
	PRDryRun      = "dry-run"      // evaluated with --dry-run: no comment, no merge
	PRError       = "error"        // infrastructure failure; retried on the next tick
)

// PRConfig is the `pull_requests:` section of the repo's sdlc config. Every
// field is data with a default; classes replace the defaults as a whole.
type PRConfig struct {
	// Base is the only base branch evaluated (default main).
	Base string `json:"base,omitempty" yaml:"base,omitempty"`
	// MergeMethod is merge | squash | rebase (default merge, which keeps
	// every commit's Signed-off-by).
	MergeMethod string `json:"merge_method,omitempty" yaml:"merge_method,omitempty"`
	// Classes are the risk classes, LOWEST RISK FIRST. Each changed path takes
	// the highest class whose paths match it; the PR takes the highest class of
	// its paths. Gates are cumulative: a class runs its own gates after every
	// lower class's.
	Classes []PRClass `json:"classes,omitempty" yaml:"classes,omitempty"`
	// DefaultClass takes a path no class matches (default dispatch).
	DefaultClass string `json:"default_class,omitempty" yaml:"default_class,omitempty"`
	// EffectsMarkers are regexps over the PR's ADDED lines; a hit means the PR
	// declares new effects and lifts it to EffectsClass (default engine).
	EffectsMarkers []string `json:"effects_markers,omitempty" yaml:"effects_markers,omitempty"`
	EffectsClass   string   `json:"effects_class,omitempty" yaml:"effects_class,omitempty"`
	// Reviewers is the reviewer-agent pool. Empty: the reviewer role
	// (--reviewer, comma-separated), then the fleet's weave roster.
	Reviewers []string `json:"reviewers,omitempty" yaml:"reviewers,omitempty"`
	// MinBand is the lowest band a reviewer may hold (the floor is also the
	// author agent's band when the fleet knows it).
	MinBand int `json:"min_band,omitempty" yaml:"min_band,omitempty"`
	// ReviewTimeout bounds one reviewer turn (default 20m).
	ReviewTimeout string `json:"review_timeout,omitempty" yaml:"review_timeout,omitempty"`
	// Notify are GitHub logins @mentioned in the evidence comment: people are
	// told the outcome, never asked for it.
	Notify  []string  `json:"notify,omitempty" yaml:"notify,omitempty"`
	Sandbox PRSandbox `json:"sandbox,omitempty" yaml:"sandbox,omitempty"`
}

// PRClass is one risk class.
type PRClass struct {
	Name  string   `json:"name" yaml:"name"`
	Paths []string `json:"paths,omitempty" yaml:"paths,omitempty"` // globs; ** spans directories
	Gates []PRGate `json:"gates,omitempty" yaml:"gates,omitempty"`
	// Reviewers is how many reviewer agents of DISTINCT vendors (none the
	// author's) must agree; 0 = the gates alone decide.
	Reviewers int `json:"reviewers,omitempty" yaml:"reviewers,omitempty"`
	// Shadow records the decision and never merges.
	Shadow bool `json:"shadow,omitempty" yaml:"shadow,omitempty"`
}

// PRGate is one gate: a shell command run in the sandbox at the PR head.
// The PR is described to it only through SDLC_PR_* variables.
type PRGate struct {
	Name string `json:"name" yaml:"name"`
	Run  string `json:"run" yaml:"run"`
	// Network gives the gate the sandbox's proxy network (module downloads
	// through GOPROXY). Without it the gate has no network at all.
	Network bool   `json:"network,omitempty" yaml:"network,omitempty"`
	Timeout string `json:"timeout,omitempty" yaml:"timeout,omitempty"` // default 30m
}

// PRSandbox shapes the bashy oci run every gate goes through.
type PRSandbox struct {
	Bin     string   `json:"bin,omitempty" yaml:"bin,omitempty"`         // launcher (default bashy on PATH)
	Image   string   `json:"image,omitempty" yaml:"image,omitempty"`     // default $BASHY_SANDBOX_IMAGE, then the release image
	Shell   []string `json:"shell,omitempty" yaml:"shell,omitempty"`     // default [sh, -c]
	Network string   `json:"network,omitempty" yaml:"network,omitempty"` // podman network for Network gates (default private)
	GoProxy string   `json:"goproxy,omitempty" yaml:"goproxy,omitempty"` // default https://proxy.golang.org
	Memory  string   `json:"memory,omitempty" yaml:"memory,omitempty"`   // bytes (default 8GiB)
	Pids    int      `json:"pids,omitempty" yaml:"pids,omitempty"`       // default 4096
}

// DefaultPRClasses are the owner's three classes. Paths and gate commands are
// defaults for the dhnt/bashy layout; a repo reshapes them in its sdlc config.
func DefaultPRClasses() []PRClass {
	return []PRClass{
		{
			Name:  "low",
			Paths: []string{"examples/*/**", "optional/*/**"},
			Gates: []PRGate{
				{Name: "build", Run: "go build ./...", Network: true},
				{Name: "verify", Run: `for app in $SDLC_PR_APPS; do [ -f "$app/verify.sh" ] || { echo "missing $app/verify.sh"; exit 1; }; (cd "$app" && sh ./verify.sh) || exit 1; done`},
				{Name: "scrub", Run: "sh script/scrub-gate.sh $SDLC_PR_FILES"},
			},
		},
		{
			Name:  "dispatch",
			Paths: []string{"internal/agentos/**", "**/dispatch/**", "**/dispatch*.go", "commands/**", "cmds/**", "cmd/**"},
			Gates: []PRGate{
				{Name: "six-starters", Run: "sh tests/hosted-starters-e2e/run.sh", Network: true, Timeout: "60m"},
			},
		},
		{
			Name: "engine",
			Paths: []string{
				"yoke/**", "sh/**", "coreutils/**", "**/auth/**", "**/secrets/**", "**/effects*",
				// The evaluator's own inputs: a PR that edits a gate, the CI, the
				// sdlc config or the dependency set must never be judged by itself.
				"script/**", "tests/hosted-starters-e2e/**", ".github/**", ".bashy/**", "go.mod", "go.sum",
			},
			Gates: []PRGate{
				{Name: "bash53-native", Run: "sh script/bash53-gate.sh native", Network: true, Timeout: "60m"},
				{Name: "bash53-posix", Run: "sh script/bash53-gate.sh posix", Network: true, Timeout: "60m"},
				{Name: "unit", Run: "go test ./...", Network: true, Timeout: "90m"},
			},
			Reviewers: 2,
			Shadow:    true,
		},
	}
}

// defaultEffectsMarkers recognise an added effects declaration (YAML key,
// JSON key, or an @effects annotation).
var defaultEffectsMarkers = []string{`^\s*effects\s*:`, `"effects"\s*:`, `@effects\b`}

func (pc PRConfig) classes() []PRClass {
	if len(pc.Classes) > 0 {
		return pc.Classes
	}
	return DefaultPRClasses()
}

func (pc PRConfig) base() string {
	if b := strings.TrimSpace(pc.Base); b != "" {
		return b
	}
	return "main"
}

func (pc PRConfig) mergeMethod() string {
	if m := strings.ToLower(strings.TrimSpace(pc.MergeMethod)); m != "" {
		return m
	}
	return "merge"
}

// classIndex finds a class by name; missing names fall to the HIGHEST class,
// so a typo in the config can only make evaluation stricter.
func classIndex(classes []PRClass, name, fallback string) int {
	if name = strings.TrimSpace(name); name == "" {
		name = fallback
	}
	for i, c := range classes {
		if c.Name == name {
			return i
		}
	}
	return len(classes) - 1
}

// gatesUpTo is the gate set of the class at idx: every lower class's gates,
// then its own (cumulative).
func (pc PRConfig) gatesUpTo(idx int) []PRGate {
	var gates []PRGate
	for _, c := range pc.classes()[:idx+1] {
		gates = append(gates, c.Gates...)
	}
	return gates
}

// GatesFor returns the gate set of a risk class by name (empty: the default
// class; unknown: the highest class). It is the one gate set a class runs,
// pre-merge and post-merge.
func (pc PRConfig) GatesFor(class string) ([]PRGate, error) {
	def := pc.DefaultClass
	if strings.TrimSpace(def) == "" {
		def = "dispatch"
	}
	classes := pc.classes()
	idx := classIndex(classes, class, def)
	gates := pc.gatesUpTo(idx)
	if len(gates) == 0 {
		return nil, fmt.Errorf("sdlc: pull_requests class %q has no gates (its own or a lower class's); fix: add `gates: [{name: ..., run: ...}]` to that class under pull_requests.classes in .bashy/sdlc.yaml, then run `bashy sdlc doctor`", classes[idx].Name)
	}
	return gates, nil
}

// ValidatePRConfig rejects a config the evaluator could only misread.
func ValidatePRConfig(pc PRConfig) error {
	classes := pc.classes()
	seen := map[string]bool{}
	for _, c := range classes {
		if strings.TrimSpace(c.Name) == "" {
			return errors.New("sdlc: pull_requests.classes: a class has no name; fix: add `name:` to every class in .bashy/sdlc.yaml, then run `bashy sdlc doctor`")
		}
		if seen[c.Name] {
			return fmt.Errorf("sdlc: pull_requests.classes: class %q is listed twice; fix: keep one entry in .bashy/sdlc.yaml, then run `bashy sdlc doctor`", c.Name)
		}
		seen[c.Name] = true
		for _, g := range c.Gates {
			if strings.TrimSpace(g.Name) == "" || strings.TrimSpace(g.Run) == "" {
				return fmt.Errorf("sdlc: pull_requests class %q: every gate needs a name and a run command; fix: edit .bashy/sdlc.yaml, then run `bashy sdlc doctor`", c.Name)
			}
			if g.Timeout != "" {
				if _, err := time.ParseDuration(g.Timeout); err != nil {
					return fmt.Errorf("sdlc: pull_requests class %q gate %q: bad timeout %q; fix: use a Go duration such as 30m in .bashy/sdlc.yaml, then run `bashy sdlc doctor`", c.Name, g.Name, g.Timeout)
				}
			}
		}
		if c.Reviewers < 0 {
			return fmt.Errorf("sdlc: pull_requests class %q: reviewers must be >= 0; fix: edit .bashy/sdlc.yaml, then run `bashy sdlc doctor`", c.Name)
		}
	}
	for _, m := range append(append([]string(nil), pc.EffectsMarkers...), defaultEffectsMarkers...) {
		if _, err := regexp.Compile(m); err != nil {
			return fmt.Errorf("sdlc: pull_requests.effects_markers: %q is not a regexp (%v); fix: correct it in .bashy/sdlc.yaml, then run `bashy sdlc doctor`", m, err)
		}
	}
	switch pc.mergeMethod() {
	case "merge", "squash", "rebase":
	default:
		return fmt.Errorf("sdlc: pull_requests.merge_method %q is not merge, squash or rebase; fix: set one of them in .bashy/sdlc.yaml, then run `bashy sdlc doctor`", pc.MergeMethod)
	}
	return nil
}

// --- GitHub reads -----------------------------------------------------------

type githubPR struct {
	Number  int    `json:"number"`
	State   string `json:"state"`
	Draft   bool   `json:"draft"`
	Title   string `json:"title"`
	Body    string `json:"body"`
	HTMLURL string `json:"html_url"`
	User    struct {
		Login string `json:"login"`
	} `json:"user"`
	Head struct {
		SHA string `json:"sha"`
		Ref string `json:"ref"`
	} `json:"head"`
	Base struct {
		Ref  string `json:"ref"`
		Repo struct {
			CloneURL string `json:"clone_url"`
		} `json:"repo"`
	} `json:"base"`
}

type githubPRCommit struct {
	SHA    string `json:"sha"`
	Commit struct {
		Message string `json:"message"`
	} `json:"commit"`
}

type githubPRFile struct {
	Filename         string `json:"filename"`
	PreviousFilename string `json:"previous_filename,omitempty"`
	Status           string `json:"status"`
	Patch            string `json:"patch,omitempty"`
}

// githubPages GETs a list endpoint page by page (100 per page, at most 30
// pages — GitHub's own caps are 250 commits and 3000 files per PR).
func githubPages[T any](ctx context.Context, path, token string) ([]T, error) {
	var all []T
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	for page := 1; page <= 30; page++ {
		var batch []T
		if err := githubJSON(ctx, http.MethodGet, fmt.Sprintf("%s%sper_page=100&page=%d", path, sep, page), token, nil, &batch); err != nil {
			return nil, err
		}
		all = append(all, batch...)
		if len(batch) < 100 {
			break
		}
	}
	return all, nil
}

func listOpenPRs(ctx context.Context, repo, base, token string) ([]githubPR, error) {
	q := url.Values{}
	q.Set("state", "open")
	q.Set("sort", "created")
	q.Set("direction", "asc")
	q.Set("base", base)
	return githubPages[githubPR](ctx, "/repos/"+repo+"/pulls?"+q.Encode(), token)
}

// --- DCO ----------------------------------------------------------------------

var (
	signedOffRe  = regexp.MustCompile(`(?mi)^Signed-off-by:[ \t]*\S.*<[^<>@\s]+@[^<>\s]+>[ \t]*$`)
	agentTrailer = regexp.MustCompile(`(?mi)^Agent:[ \t]*(\S+)[ \t]*$`)
)

// PRDCO is the Developer Certificate of Origin check.
type PRDCO struct {
	OK      bool     `json:"ok"`
	Commits int      `json:"commits"`
	Missing []string `json:"missing,omitempty"` // short SHAs without Signed-off-by
}

func checkDCO(commits []githubPRCommit) PRDCO {
	d := PRDCO{Commits: len(commits)}
	for _, c := range commits {
		if !signedOffRe.MatchString(c.Commit.Message) {
			d.Missing = append(d.Missing, shortSHA(c.SHA))
		}
	}
	d.OK = len(commits) > 0 && len(d.Missing) == 0
	return d
}

// dcoFix is the runnable repair for unsigned commits.
func dcoFix(base string, missing int) string {
	if missing == 1 {
		return fmt.Sprintf("sign the commit and force-push: `git commit -s --amend --no-edit && git push --force-with-lease` (if it is not the last commit: `git rebase --signoff origin/%s && git push --force-with-lease`)", base)
	}
	return fmt.Sprintf("sign every commit and force-push: `git fetch origin && git rebase --signoff origin/%s && git push --force-with-lease`", base)
}

// authorAgents reads the Agent: trailers. They are the PR's CLAIM about who
// wrote it; they only steer reviewer selection AWAY from those vendors.
func authorAgents(commits []githubPRCommit) []string {
	seen := map[string]bool{}
	var out []string
	for i := len(commits) - 1; i >= 0; i-- {
		for _, m := range agentTrailer.FindAllStringSubmatch(commits[i].Commit.Message, -1) {
			if a := strings.TrimSpace(m[1]); a != "" && !seen[a] {
				seen[a] = true
				out = append(out, a)
			}
		}
	}
	return out
}

func shortSHA(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	return s
}

// --- risk classification -------------------------------------------------------

// PRClassification is the risk class and why.
type PRClassification struct {
	Class   string   `json:"class"`
	Index   int      `json:"-"`
	Reasons []string `json:"reasons,omitempty"` // "path -> class", capped
	Apps    []string `json:"apps,omitempty"`    // examples/<app>, optional/<app> touched
}

func globRegexp(pat string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(pat); i++ {
		switch c := pat[i]; c {
		case '*':
			if i+1 < len(pat) && pat[i+1] == '*' {
				i++
				if i+1 < len(pat) && pat[i+1] == '/' {
					i++
					b.WriteString("(?:.*/)?") // **/ matches zero or more directories
				} else {
					b.WriteString(".*")
				}
			} else {
				b.WriteString("[^/]*")
			}
		case '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}

func matchGlob(pat, name string) bool {
	re, err := globRegexp(strings.TrimPrefix(strings.TrimSpace(pat), "/"))
	return err == nil && re.MatchString(name)
}

// ClassifyPR places the PR in a risk class from its changed paths (old and new
// names of a rename both count) and its added effects declarations.
func ClassifyPR(pc PRConfig, files []githubPRFile) PRClassification {
	classes := pc.classes()
	def := classIndex(classes, pc.DefaultClass, "dispatch")
	effIdx := classIndex(classes, pc.EffectsClass, "engine")
	var markers []*regexp.Regexp
	for _, m := range append(append([]string(nil), pc.EffectsMarkers...), defaultEffectsMarkers...) {
		if re, err := regexp.Compile(m); err == nil {
			markers = append(markers, re)
		}
	}
	best := -1
	var reasons []string
	apps := map[string]bool{}
	note := func(idx int, why string) {
		if idx > best {
			best, reasons = idx, nil
		}
		if idx == best && len(reasons) < 10 {
			reasons = append(reasons, why)
		}
	}
	for _, f := range files {
		for _, name := range []string{f.Filename, f.PreviousFilename} {
			if name == "" {
				continue
			}
			ci := -1
			for i, c := range classes {
				for _, p := range c.Paths {
					if i > ci && matchGlob(p, name) {
						ci = i
					}
				}
			}
			if ci < 0 {
				ci = def
			}
			note(ci, name+" -> "+classes[ci].Name)
			if parts := strings.SplitN(name, "/", 3); len(parts) == 3 && (parts[0] == "examples" || parts[0] == "optional") {
				apps[parts[0]+"/"+parts[1]] = true
			}
		}
		if hit := addedLineMatch(f.Patch, markers); hit {
			note(effIdx, f.Filename+" declares effects -> "+classes[effIdx].Name)
		}
	}
	if best < 0 {
		best = def
		reasons = []string{"no changed files reported -> " + classes[def].Name}
	}
	out := PRClassification{Class: classes[best].Name, Index: best, Reasons: reasons}
	for a := range apps {
		out.Apps = append(out.Apps, a)
	}
	sort.Strings(out.Apps)
	return out
}

func addedLineMatch(patch string, markers []*regexp.Regexp) bool {
	for _, line := range strings.Split(patch, "\n") {
		if !strings.HasPrefix(line, "+") || strings.HasPrefix(line, "+++") {
			continue
		}
		for _, re := range markers {
			if re.MatchString(line[1:]) {
				return true
			}
		}
	}
	return false
}

// --- the evaluation -------------------------------------------------------------

// PREvaluation is the evidence of one PR evaluation: what the comment says and
// what sdlc state records.
type PREvaluation struct {
	SchemaVersion string   `json:"schema_version"`
	Repo          string   `json:"repo"`
	Number        int      `json:"number"`
	URL           string   `json:"url,omitempty"`
	HeadSHA       string   `json:"head_sha,omitempty"`
	Base          string   `json:"base,omitempty"`
	Author        string   `json:"author,omitempty"`
	AuthorAgents  []string `json:"author_agents,omitempty"`
	AuthorVendors []string `json:"author_vendors,omitempty"`
	Files         int      `json:"files,omitempty"`
	// ChangedFiles are the PR's non-removed paths: the SDLC_PR_FILES value the
	// gates see, pre-merge and post-merge alike.
	ChangedFiles []string         `json:"changed_files,omitempty"`
	CloneURL     string           `json:"clone_url,omitempty"`
	DCO          *PRDCO           `json:"dco,omitempty"`
	Class        PRClassification `json:"classification"`
	Gates        []PRGateResult   `json:"gates,omitempty"`
	Review       *PRReview        `json:"review,omitempty"`
	// Decision is what the agents decided: merge | refuse | undecided | skip.
	Decision string `json:"decision"`
	// Mode is how the decision was applied: merge | shadow | dry-run.
	Mode        string    `json:"mode"`
	Status      string    `json:"status"`
	Cause       string    `json:"cause,omitempty"`
	Fix         string    `json:"fix,omitempty"`
	Merged      bool      `json:"merged,omitempty"`
	MergeSHA    string    `json:"merge_sha,omitempty"`
	PostMerge   string    `json:"post_merge,omitempty"`
	Commented   bool      `json:"commented,omitempty"`
	RunID       string    `json:"run_id,omitempty"`
	RunPath     string    `json:"run_path,omitempty"`
	EvaluatedAt time.Time `json:"evaluated_at"`
}

// PRTickOptions carries the per-tick knobs that are not config.
type PRTickOptions struct {
	Number  int    // evaluate this PR; 0 = the oldest undecided open PR
	DryRun  bool   // evaluate and record locally; no comment, no merge
	RunsDir string // sdlc state
	Token   string // defaults to GitHubToken()
}

// PRPostMerge is the post-merge step: it runs after a merge the evaluator
// performed, with the full evidence and the evaluator's token. The default is
// PostMergeCheck (postmerge.go): the class's gates again, in the sandbox, on
// the merge commit; an attributed regression is reverted. Its error is
// recorded on the evaluation and never undoes the merge by itself. Tests
// replace it.
type PRPostMerge func(ctx context.Context, cfg Config, ev PREvaluation, token string) (PostMergeResult, error)

// AfterPRMerge is the installed post-merge step.
var AfterPRMerge PRPostMerge = func(ctx context.Context, cfg Config, ev PREvaluation, token string) (PostMergeResult, error) {
	return PostMergeCheck(ctx, cfg, ev.pullRequest(), ev.MergeSHA, ev.Class.Class, PostMergeOptions{Token: token, PreMerge: ev.Gates})
}

// pullRequest is the merged PR as PostMergeCheck takes it. It carries no PR
// text (title, body): only numbers, names and paths.
func (ev PREvaluation) pullRequest() PullRequest {
	pr := PullRequest{
		Repo: ev.Repo, Number: ev.Number, URL: ev.URL, Author: ev.Author, BaseBranch: ev.Base,
		RiskClass: ev.Class.Class, CloneURL: ev.CloneURL, Files: ev.ChangedFiles, Apps: ev.Class.Apps,
	}
	if len(ev.AuthorAgents) > 0 {
		pr.AuthorAgent = ev.AuthorAgents[0]
	}
	return pr
}

// prCheckout materialises the PR head in a fresh directory for the sandbox.
// A variable so tests use a fake.
var prCheckout = checkoutPRHead

// resolveDelegateConfig loads the config (or the defaults), applies the CLI
// overrides and validates it — the one config path of delegate and tick.
func resolveDelegateConfig(opt DelegateOptions) (Config, bool, error) {
	var cfg Config
	usedDefault := true
	if opt.Config.NoConfig {
		cfg = DefaultConfig()
	} else {
		var err error
		if cfg, usedDefault, err = LoadConfigOrDefault(opt.ConfigPath); err != nil {
			return cfg, usedDefault, err
		}
	}
	cfg = ApplyConfigOverrides(cfg, opt.Config)
	return cfg, usedDefault, cfg.Validate()
}

// delegatePullRequest is tick/delegate for intake.kind pull_request. A
// specific PR is named with --issue-id (N, #N or owner/name#N); otherwise the
// oldest open PR not yet decided at its current head is taken.
func delegatePullRequest(ctx context.Context, cfg Config, usedDefault bool, opt DelegateOptions) (DelegateResult, error) {
	res := DelegateResult{SchemaVersion: schemaVersion, Status: "idle", ConfigPath: opt.ConfigPath, DefaultConfig: usedDefault, Conductor: "sdlc-pr-intake",
		AutoMergePaused: cfg.AutoMergePaused(), AutoMergeNote: KillSwitchNote(cfg)}
	number := 0
	if id := strings.TrimSpace(opt.Issue.ID); id != "" {
		if _, n, ok := parseIssueRef(id); ok {
			number = n
		} else if n, err := strconv.Atoi(strings.TrimPrefix(id, "#")); err == nil && n > 0 {
			number = n
		} else {
			res.Status = "error"
			return res, fmt.Errorf("sdlc: --issue-id %q is not a PR number; fix: `bashy sdlc tick --intake-kind pull_request --issue-id 42` (or owner/name#42)", id)
		}
	}
	ev, err := TickPullRequests(ctx, cfg, PRTickOptions{Number: number, DryRun: opt.DryRun, RunsDir: opt.RunsDir})
	res.PullRequest = ev
	if ev != nil {
		res.Status, res.RunID, res.RunPath = ev.Status, ev.RunID, ev.RunPath
		res.Issue = Issue{ID: prKey(ev.Repo, ev.Number), URL: ev.URL, Title: fmt.Sprintf("PR #%d", ev.Number)}
	}
	if err != nil {
		res.Status = "error"
	}
	return res, err
}

// printPREvaluation is the human line of a PR tick.
func printPREvaluation(out io.Writer, ev *PREvaluation) {
	if ev == nil {
		fmt.Fprintln(out, "sdlc: no open pull request awaits a decision")
		return
	}
	fmt.Fprintf(out, "pr %s#%d head=%s class=%s decision=%s status=%s mode=%s\n", ev.Repo, ev.Number, shortSHA(ev.HeadSHA), ev.Class.Class, ev.Decision, ev.Status, ev.Mode)
	for _, g := range ev.Gates {
		fmt.Fprintf(out, "  gate %s: %s (exit %d, %s)\n", g.Name, g.Status, g.ExitCode, g.Sandbox)
	}
	if ev.Cause != "" {
		fmt.Fprintf(out, "  cause: %s\n", ev.Cause)
	}
	if ev.Fix != "" {
		fmt.Fprintf(out, "  fix: %s\n", ev.Fix)
	}
}

// TickPullRequests runs one PR-intake cycle: pick (or take) one PR, evaluate
// it, apply the decision, record the evidence. A nil evaluation with a nil
// error is an empty queue.
func TickPullRequests(ctx context.Context, cfg Config, opt PRTickOptions) (*PREvaluation, error) {
	repo := strings.TrimSpace(cfg.Intake.Repository)
	if repo == "" {
		return nil, errors.New("sdlc: pull-request intake needs a repository; fix: `bashy sdlc tick --intake-provider github --intake-kind pull_request --intake-repo OWNER/NAME`")
	}
	if !strings.EqualFold(strings.TrimSpace(cfg.Intake.Provider), "github") {
		return nil, fmt.Errorf("sdlc: pull-request intake supports provider github, not %q; fix: `bashy sdlc tick --intake-provider github --intake-kind pull_request --intake-repo %s`", cfg.Intake.Provider, repo)
	}
	pc := cfg.PullRequests
	if err := ValidatePRConfig(pc); err != nil {
		return nil, err
	}
	token := strings.TrimSpace(opt.Token)
	if token == "" {
		token = GitHubToken()
	}
	if token == "" && !opt.DryRun {
		return nil, fmt.Errorf("sdlc: pull-request intake comments and merges, so it needs a GitHub token; fix: `export GITHUB_TOKEN=<token with pull-requests:write and contents:write on %s>` or preview with `bashy sdlc tick --intake-kind pull_request --dry-run`", repo)
	}
	statePath := filepath.Join(runsDirForOption(opt.RunsDir), "pr-decisions.json")
	state, err := loadPRDecisions(statePath)
	if err != nil {
		return nil, err
	}
	var pr githubPR
	if opt.Number > 0 {
		if err := githubJSON(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, opt.Number), token, nil, &pr); err != nil {
			return nil, fmt.Errorf("sdlc: read PR %s#%d: %w\nfix: check the number and the token's read access: `bashy sdlc tick --intake-kind pull_request --intake-repo %s --issue-id <open PR number>`", repo, opt.Number, err, repo)
		}
	} else {
		open, err := listOpenPRs(ctx, repo, pc.base(), token)
		if err != nil {
			return nil, fmt.Errorf("sdlc: list open PRs on %s: %w\nfix: check the repository name and that GITHUB_TOKEN can read it", repo, err)
		}
		found := false
		for _, p := range open {
			if p.Draft || state.decided(repo, p, cfg.AutoMergePaused()) {
				continue
			}
			pr, found = p, true
			break
		}
		if !found {
			return nil, nil
		}
	}
	ev := evaluatePR(ctx, cfg, repo, pr, token, opt.DryRun)
	if err := recordPREvaluation(&ev, opt.RunsDir); err != nil {
		return &ev, err
	}
	state.put(repo, ev)
	if err := savePRDecisions(statePath, state); err != nil {
		return &ev, err
	}
	return &ev, nil
}

// evaluatePR decides one PR, then applies the decision. It never returns an
// error: every failure is an outcome with a cause and a fix, recorded like any
// other.
func evaluatePR(ctx context.Context, cfg Config, repo string, pr githubPR, token string, dryRun bool) PREvaluation {
	ev := decidePR(ctx, cfg, repo, pr, token, dryRun)
	applyPRDecision(ctx, cfg, token, &ev)
	return ev
}

// decidePR is the agents' decision with no effect on GitHub.
func decidePR(ctx context.Context, cfg Config, repo string, pr githubPR, token string, dryRun bool) PREvaluation {
	pc := cfg.PullRequests
	ev := PREvaluation{
		SchemaVersion: schemaVersion, Repo: repo, Number: pr.Number, URL: pr.HTMLURL,
		HeadSHA: pr.Head.SHA, Base: pr.Base.Ref, Author: pr.User.Login, CloneURL: pr.Base.Repo.CloneURL,
		Mode: "merge", EvaluatedAt: time.Now().UTC(),
	}
	if dryRun {
		ev.Mode = "dry-run"
	}
	finish := func(decision, status, cause, fix string) PREvaluation {
		ev.Decision, ev.Status, ev.Cause, ev.Fix = decision, status, cause, fix
		if dryRun && status != PRError && status != PRSkipped {
			ev.Status = PRDryRun
		}
		return ev
	}
	switch {
	case pr.State != "" && pr.State != "open":
		return finish("skip", PRSkipped, "the PR is "+pr.State, "")
	case pr.Draft:
		return finish("skip", PRSkipped, "the PR is a draft", fmt.Sprintf("mark it ready: `gh pr ready %d --repo %s`", pr.Number, repo))
	case pr.Base.Ref != "" && pr.Base.Ref != pc.base():
		return finish("skip", PRSkipped, fmt.Sprintf("the PR targets %s, not %s", pr.Base.Ref, pc.base()),
			fmt.Sprintf("retarget it: `gh pr edit %d --repo %s --base %s`", pr.Number, repo, pc.base()))
	}

	if requiresRootCause(repo, pr) && !hasRootCause(pr.Body) {
		return finish("refuse", PRRefused, missingRootCause, "add a Markdown Root cause heading and explain what caused the problem in the PR description")
	}

	commits, err := githubPages[githubPRCommit](ctx, fmt.Sprintf("/repos/%s/pulls/%d/commits", repo, pr.Number), token)
	if err != nil {
		return finish("undecided", PRError, "could not read the PR's commits: "+err.Error(), "check GITHUB_TOKEN's read access; the next `bashy sdlc tick` retries")
	}
	dco := checkDCO(commits)
	ev.DCO = &dco
	ev.AuthorAgents = authorAgents(commits)
	for _, a := range ev.AuthorAgents {
		if v := agentVendor(a); v != "" && !containsString(ev.AuthorVendors, v) {
			ev.AuthorVendors = append(ev.AuthorVendors, v)
		}
	}
	files, err := githubPages[githubPRFile](ctx, fmt.Sprintf("/repos/%s/pulls/%d/files", repo, pr.Number), token)
	if err != nil {
		return finish("undecided", PRError, "could not read the PR's files: "+err.Error(), "check GITHUB_TOKEN's read access; the next `bashy sdlc tick` retries")
	}
	ev.Files = len(files)
	for _, f := range files {
		if f.Status != "removed" {
			ev.ChangedFiles = append(ev.ChangedFiles, f.Filename)
		}
	}
	ev.Class = ClassifyPR(pc, files)
	class := pc.classes()[ev.Class.Index]
	if class.Shadow && !dryRun {
		ev.Mode = "shadow"
	}

	// DCO first: refusing costs nothing and needs no sandbox.
	if !dco.OK {
		cause := fmt.Sprintf("DCO: %d of %d commit(s) carry no Signed-off-by: %s", len(dco.Missing), dco.Commits, strings.Join(dco.Missing, ", "))
		if dco.Commits == 0 {
			cause = "DCO: the PR has no commits to check"
		}
		return finish("refuse", PRRefused, cause, dcoFix(pc.base(), len(dco.Missing)))
	}

	// Gates, cumulative up to the class, in the sandbox at the PR head.
	dir, cleanup, err := prCheckout(ctx, repo, pr)
	if err != nil {
		return finish("undecided", PRError, "could not check out the PR head: "+err.Error(), "check the gate host's git and network; the next `bashy sdlc tick` retries")
	}
	if cleanup != nil {
		defer cleanup()
	}
	env := prGateEnv(pr.Number, pr.Base.Ref, pr.Head.SHA, ev.Class.Class, ev.ChangedFiles, ev.Class.Apps)
	ev.Gates = runPRGates(ctx, pc, dir, env, pc.gatesUpTo(ev.Class.Index), false)
	for _, g := range ev.Gates {
		if g.Status == gateError {
			return finish("undecided", PRError, fmt.Sprintf("gate %s could not run: %s", g.Name, g.Error), "make `bashy oci run` work on the gate host (`bashy oci info`); the next `bashy sdlc tick` retries")
		}
		if g.Status != gatePass {
			return finish("refuse", PRRefused, fmt.Sprintf("gate %s is red (exit %d)", g.Name, g.ExitCode),
				fmt.Sprintf("reproduce it at the PR head: `%s`, fix, commit with `git commit -s`, push; the next tick re-evaluates", g.Run))
		}
	}

	// Reviewer agents, where the class requires them.
	if class.Reviewers > 0 {
		rv := reviewPR(ctx, cfg, ev, pr, files)
		ev.Review = &rv
		switch rv.Decision {
		case reviewApprove:
		case reviewRefuse:
			return finish("refuse", PRRefused, "reviewers refused: "+rv.Reason, "address the reviewers' findings in this comment, commit with `git commit -s`, push; the next tick re-evaluates")
		default:
			return finish("undecided", PRUndecided, "reviewers did not agree: "+rv.Reason, rv.Fix)
		}
	}
	return finish("merge", PRMerged, "", "")
}

const missingRootCause = "Bashy repair brief requires a Root cause section"

func requiresRootCause(repo string, pr githubPR) bool {
	return strings.EqualFold(repo, "dhnt/bashy") && strings.HasPrefix(pr.Head.Ref, issue.BashyRepairBranchPrefix)
}

var rootCauseHeading = regexp.MustCompile(`(?i)^ {0,3}#{1,6}[ 	]+Root cause([ 	]+#+)?[ 	]*$`)

// hasRootCause recognizes an actual heading, outside fenced examples.
func hasRootCause(body string) bool {
	var fence byte
	var fenceWidth int
	for _, raw := range strings.Split(body, "\n") {
		line := strings.TrimSuffix(raw, "\r")
		trimmed := strings.TrimLeft(line, " ")
		if len(line)-len(trimmed) <= 3 && len(trimmed) >= 3 && (trimmed[0] == '`' || trimmed[0] == '~') {
			width := len(trimmed) - len(strings.TrimLeft(trimmed, string(trimmed[0])))
			if width >= 3 {
				switch {
				case fence == 0:
					fence, fenceWidth = trimmed[0], width
				case fence == trimmed[0] && width >= fenceWidth && strings.TrimSpace(trimmed[width:]) == "":
					fence = 0
				}
				continue
			}
		}
		if fence == 0 && rootCauseHeading.MatchString(line) {
			return true
		}
	}
	return false
}

// applyPRDecision is the one merge decision point. It turns the decision into
// its effects: the merge (merge mode only, never while the kill switch is
// set, pinned to the evaluated head SHA so a later push cannot ride along),
// the evidence comment (never in dry-run), and the post-merge step. Skips and
// infrastructure errors stay local: they are retried, not announced.
func applyPRDecision(ctx context.Context, cfg Config, token string, ev *PREvaluation) {
	if ev.Mode == "dry-run" || ev.Status == PRSkipped || ev.Status == PRError {
		return
	}
	if ev.Decision == "merge" {
		switch {
		case ev.Mode == "shadow":
			ev.Status = PRShadow
			ev.Cause = fmt.Sprintf("class %s is in shadow mode: the agents decided to merge; the merge was not performed", ev.Class.Class)
			ev.Fix = "the owner reviews shadow outcomes; to let this class merge, set `shadow: false` on it in .bashy/sdlc.yaml"
		case cfg.AutoMergePaused():
			ev.Status = PRHeld
			ev.Cause = KillSwitchNote(cfg)
			ev.Fix = "nothing to change in the PR; once " + PauseAutoMergeSetting + " is false the next `bashy sdlc tick` evaluates it again"
		default:
			sha, err := mergeGitHubPR(ctx, ev.Repo, ev.Number, ev.HeadSHA, cfg.PullRequests.mergeMethod(), token)
			if err != nil {
				ev.Status = PRMergeFailed
				ev.Cause = "GitHub refused the merge: " + err.Error()
				ev.Fix = fmt.Sprintf("bring the PR up to date and push; the next tick re-evaluates the new head: `git fetch origin && git rebase --signoff origin/%s && git push --force-with-lease`", cfg.PullRequests.base())
			} else {
				ev.Merged, ev.MergeSHA = true, sha
			}
		}
	} else if ev.Mode == "shadow" {
		// Shadow records every decision the same way: Decision says what the
		// agents decided, Status says it was not applied. The author still
		// gets the cause and the fix.
		ev.Status = PRShadow
	}
	if err := commentGitHubIssue(ctx, ev.Repo, ev.Number, prEvidenceComment(*ev, cfg.PullRequests.Notify), token); err == nil && token != "" {
		ev.Commented = true
	}
	if ev.Merged {
		pm, err := AfterPRMerge(ctx, cfg, *ev, token)
		switch {
		case err != nil:
			ev.PostMerge = "post-merge step failed: " + err.Error()
		case pm.RevertCommit != "":
			ev.PostMerge = pm.Status + " by " + shortSHA(pm.RevertCommit)
		default:
			ev.PostMerge = pm.Status
		}
	}
}

// mergeGitHubPR merges through the API. sha pins the merge to the evaluated
// head: GitHub answers 409 when the head moved after the gates ran.
func mergeGitHubPR(ctx context.Context, repo string, number int, sha, method, token string) (string, error) {
	var out struct {
		SHA     string `json:"sha"`
		Merged  bool   `json:"merged"`
		Message string `json:"message"`
	}
	body := map[string]string{"sha": sha, "merge_method": method}
	if err := githubJSON(ctx, http.MethodPut, fmt.Sprintf("/repos/%s/pulls/%d/merge", repo, number), token, body, &out); err != nil {
		return "", err
	}
	if !out.Merged {
		return "", fmt.Errorf("merge not performed: %s", out.Message)
	}
	return out.SHA, nil
}

// prEvidenceComment renders the evidence. It names the PR only by number and
// head SHA and quotes no PR text: the comment must not become a channel for
// the PR's own words.
func prEvidenceComment(ev PREvaluation, notify []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<!-- bashy-sdlc-pr-evidence head=%s -->\n", ev.HeadSHA)
	fmt.Fprintf(&b, "**bashy sdlc** evaluated this PR at `%s`: decision **%s**, outcome **%s**, risk class `%s`, mode `%s`.\n\n",
		shortSHA(ev.HeadSHA), ev.Decision, ev.Status, ev.Class.Class, ev.Mode)
	if len(ev.Class.Reasons) > 0 {
		b.WriteString("Class from: ")
		for i, r := range ev.Class.Reasons {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "`%s`", sanitizeInline(r))
		}
		b.WriteString("\n\n")
	}
	if ev.DCO != nil {
		if ev.DCO.OK {
			fmt.Fprintf(&b, "DCO: ok (%d commit(s) signed off)\n\n", ev.DCO.Commits)
		} else {
			fmt.Fprintf(&b, "DCO: missing on %s\n\n", strings.Join(ev.DCO.Missing, ", "))
		}
	}
	if len(ev.Gates) > 0 {
		b.WriteString("| gate | status | exit | time | sandbox |\n|---|---|---|---|---|\n")
		for _, g := range ev.Gates {
			fmt.Fprintf(&b, "| %s | %s | %d | %s | %s |\n", g.Name, g.Status, g.ExitCode, g.Took, g.Sandbox)
		}
		b.WriteString("\n")
	}
	if ev.Review != nil {
		fmt.Fprintf(&b, "Reviewers (%d of distinct vendors required, author vendor(s): %s): **%s**\n", ev.Review.Required, orNone(ev.AuthorVendors), ev.Review.Decision)
		for i, r := range ev.Review.Rounds {
			fmt.Fprintf(&b, "- round %d:", i+1)
			for _, o := range r.Opinions {
				fmt.Fprintf(&b, " %s (%s, L%d): %s;", o.Agent, o.Vendor, o.Band, o.Verdict)
			}
			b.WriteString("\n")
		}
		for _, f := range ev.Review.Findings {
			fmt.Fprintf(&b, "  - %s `%s`: %s\n", f.Severity, sanitizeInline(f.File), sanitizeInline(f.Summary))
		}
		b.WriteString("\n")
	}
	if ev.Cause != "" {
		fmt.Fprintf(&b, "Cause: %s\n\n", ev.Cause)
	}
	if ev.Fix != "" {
		fmt.Fprintf(&b, "Fix: %s\n\n", ev.Fix)
	}
	if ev.Merged {
		fmt.Fprintf(&b, "Merged as `%s`.\n\n", shortSHA(ev.MergeSHA))
	}
	for _, g := range ev.Gates {
		if g.Status != gatePass && g.Output != "" {
			fmt.Fprintf(&b, "<details><summary>%s output (tail)</summary>\n\n```text\n%s\n```\n</details>\n\n", g.Name, strings.ReplaceAll(g.Output, "```", "'''"))
		}
	}
	if len(notify) > 0 {
		b.WriteString("Notified:")
		for _, n := range notify {
			if n = strings.TrimPrefix(strings.TrimSpace(n), "@"); n != "" {
				b.WriteString(" @" + n)
			}
		}
		b.WriteString(" (for information; no action is requested)\n")
	}
	return b.String()
}

func sanitizeInline(s string) string {
	s = strings.NewReplacer("`", "'", "\n", " ", "\r", " ", "@", "(at)").Replace(s)
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

func orNone(ss []string) string {
	if len(ss) == 0 {
		return "unknown"
	}
	return strings.Join(ss, ", ")
}

func containsString(ss []string, s string) bool {
	for _, v := range ss {
		if v == s {
			return true
		}
	}
	return false
}

// --- sdlc state -------------------------------------------------------------------

// prDecisions remembers the head SHA each PR was decided at so a tick can
// move to the next PR. Infrastructure errors and corrected briefs can retry
// at the same head.
type prDecisions struct {
	SchemaVersion string                      `json:"schema_version"`
	PRs           map[string]prDecisionRecord `json:"pull_requests"`
}

type prDecisionRecord struct {
	BriefRefused bool      `json:"brief_refused,omitempty"`
	HeadSHA      string    `json:"head_sha"`
	Status       string    `json:"status"`
	RunID        string    `json:"run_id,omitempty"`
	At           time.Time `json:"at"`
}

func prKey(repo string, n int) string { return repo + "#" + strconv.Itoa(n) }

// decided reports whether the PR was decided at this head. A held PR stays
// decided only while the kill switch is set, so clearing it re-evaluates.
func (s prDecisions) decided(repo string, pr githubPR, paused bool) bool {
	r, ok := s.PRs[prKey(repo, pr.Number)]
	if !ok || r.HeadSHA != pr.Head.SHA {
		return false
	}
	if r.BriefRefused && hasRootCause(pr.Body) {
		return false
	}
	if r.Status == PRHeld {
		return paused
	}
	return r.Status != PRError && r.Status != PRDryRun
}

func (s *prDecisions) put(repo string, ev PREvaluation) {
	if s.PRs == nil {
		s.PRs = map[string]prDecisionRecord{}
	}
	s.PRs[prKey(repo, ev.Number)] = prDecisionRecord{
		HeadSHA: ev.HeadSHA, Status: ev.Status, RunID: ev.RunID, At: ev.EvaluatedAt,
		BriefRefused: ev.Cause == missingRootCause,
	}
}

func loadPRDecisions(path string) (prDecisions, error) {
	s := prDecisions{SchemaVersion: schemaVersion, PRs: map[string]prDecisionRecord{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return s, fmt.Errorf("sdlc: read %s: %w\nfix: move the damaged file aside and let the next tick rebuild it: `mv %s %s.bad`", path, err, path, path)
	}
	if s.PRs == nil {
		s.PRs = map[string]prDecisionRecord{}
	}
	return s, nil
}

func savePRDecisions(path string, s prDecisions) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	s.SchemaVersion = schemaVersion
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o600)
}

// recordPREvaluation stores the evaluation as an sdlc run (so `bashy sdlc
// runs` lists it): gates as the QA review, the reviewer agreement as the
// approval, the outcome as the resolution, and the full evidence beside it.
func recordPREvaluation(ev *PREvaluation, runsDir string) error {
	res := DelegateResult{
		Issue:     Issue{ID: prKey(ev.Repo, ev.Number), URL: ev.URL, Title: fmt.Sprintf("PR %d %s", ev.Number, ev.Status)},
		Conductor: "sdlc-pr-intake",
		Brief:     prEvidenceComment(*ev, nil),
	}
	run, err := NewRunRecord(res, DelegateOptions{RunsDir: runsDirForOption(runsDir)}, chat.Result{})
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	run.Status, run.FinishedAt = ev.Status, now
	run.LogPath = filepath.Join(filepath.Dir(run.RunPath), "pr-evidence.json")
	if len(ev.Gates) > 0 {
		qa := "passed"
		for _, g := range ev.Gates {
			if g.Status != gatePass {
				qa = "failed"
			}
		}
		run.QA = &GateReview{Status: qa, ReviewedAt: now, ReviewedBy: "sdlc-gates (sandboxed)", Note: ev.Class.Class}
	}
	if ev.Review != nil && ev.Review.Decision == reviewApprove {
		run.Approval = &Approval{Status: "approved", ApprovedAt: now, ApprovedBy: strings.Join(ev.Review.agreeing(), ","), Note: "reviewer agents agreed"}
	}
	run.Resolution = &Resolution{Status: ev.Status, ResolvedAt: now, ResolvedBy: "sdlc-pr-intake", Note: strings.TrimSpace(ev.Cause + " " + ev.Fix)}
	ev.RunID, ev.RunPath = run.ID, run.RunPath
	b, err := json.MarshalIndent(ev, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(run.LogPath, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return SaveRunRecord(*run)
}
