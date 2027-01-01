package src

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/qiangli/coreutils/pkg/lockfile"
	ygit "github.com/qiangli/yoke/git"
	"github.com/qiangli/yoke/pkg/shape/contain"
	"github.com/qiangli/yoke/pkg/shape/verify"
)

// PR states: a record is open until merged into local or closed unmerged.
const (
	PRStateOpen   = "open"
	PRStateMerged = "merged"
	PRStateClosed = "closed"
	PRStateUndone = "undone"
)

// ErrNothingToUndo reports that no approved source proposal remains on local to undo.
var ErrNothingToUndo = errors.New("src: no approved source proposal on local to undo")

// PR is one local pull request: a topic branch proposed against `local`.
// Records live as JSON under $BASHY_HOME/src/.prs/<id>.json so hosts can
// exchange them by file (see patch export/apply). Merges only ever touch
// `local` — never `pristine` and never any remote.
// ShapePR records submission provenance without changing normal merge gates.
type ShapePR struct {
	Kind            string `json:"kind,omitempty"`
	SubmittedBy     string `json:"submitted_by"`
	Submission      string `json:"submission"`
	SourceRevision  string `json:"source_revision"`
	Candidate       string `json:"candidate"`
	Actor           string `json:"actor"`
	RepresentedUser string `json:"represented_user"`
	Item            string `json:"item"`
	TrackingRoot    string `json:"tracking_root"`
	Evidence        string `json:"evidence"`
	Run             int64  `json:"run"`
	RunRepo         string `json:"run_repo"`
}

type PR struct {
	Shape            *ShapePR      `json:"shape,omitempty"`
	ID               string        `json:"id"`
	Repo             string        `json:"repo"`
	Title            string        `json:"title"`
	Author           string        `json:"author"`
	AuthorVendor     string        `json:"author_vendor,omitempty"`
	Profile          string        `json:"profile,omitempty"`
	Suites           []SuiteResult `json:"suites,omitempty"`
	SuiteComplete    bool          `json:"suite_complete,omitempty"`
	CoreRepair       bool          `json:"core_repair,omitempty"`
	Trigger          string        `json:"trigger,omitempty"`
	Reviewer         string        `json:"reviewer,omitempty"`
	ReviewVerdict    string        `json:"review_verdict,omitempty"`
	ReviewEvidence   string        `json:"review_evidence,omitempty"`
	BaseSHA          string        `json:"base_sha,omitempty"`
	Base             string        `json:"base"`
	Head             string        `json:"head"`
	HeadSHA          string        `json:"head_sha"`
	TestCmd          string        `json:"test_cmd,omitempty"`
	TestResult       string        `json:"test_result,omitempty"`
	TestOutput       string        `json:"test_output,omitempty"`
	State            string        `json:"state"`
	TouchedProtected bool          `json:"touched_protected,omitempty"`
	CreatedAt        string        `json:"created_at"`
	MergedSHA        string        `json:"merged_sha,omitempty"`
	MergedAt         string        `json:"merged_at,omitempty"`
	UndoneBy         string        `json:"undone_by,omitempty"`
	UndoneAt         string        `json:"undone_at,omitempty"`
	UndoSHA          string        `json:"undo_sha,omitempty"`
	ClosedAt         string        `json:"closed_at,omitempty"`
}

// prsDir is $BASHY_HOME/src/.prs/.
func prsDir(home string) string {
	if home == "" {
		home = Home()
	}
	return filepath.Join(SrcDir(home), ".prs")
}

func prPath(home, id string) string { return filepath.Join(prsDir(home), id+".json") }

func savePR(home string, pr PR) error {
	if err := os.MkdirAll(prsDir(home), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(pr, "", "  ")
	if err != nil {
		return err
	}
	// A crash while persisting a proposal must not leave a truncated record
	// that prevents idempotent submission recovery or blinds ListPRs.
	f, err := os.CreateTemp(prsDir(home), ".pr-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0644); err == nil {
		_, err = f.Write(append(raw, '\n'))
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), prPath(home, pr.ID))
}

// nextPRID allocates the next integer id for home.
func nextPRID(home string) (string, error) {
	list, err := ListPRs(home, "")
	if err != nil {
		return "", err
	}
	max := 0
	for _, pr := range list {
		if n, err := strconv.Atoi(pr.ID); err == nil && n > max {
			max = n
		}
	}
	return strconv.Itoa(max + 1), nil
}

// OpenPR records branch as a pull request against `local`. When testCmd is
// given it runs now, at the recorded head SHA in an isolated clone, and
// the pass/fail result is stored on the record; MergePR refuses a PR whose
// recorded test failed. A PR with no test command carries no result and is
// gated on verification evidence and policy alone.
func OpenPR(home, repo, branch, title, testCmd string) (PR, error) {
	return OpenPRBy(home, repo, branch, title, testCmd, "")
}

// OpenPRBy opens a PR on behalf of a named author, for a caller that knows
// which agent wrote the change (a shaping delegate) when $BASHY_AGENT does
// not. An empty author keeps OpenPR's own resolution.
func OpenPRBy(home, repo, branch, title, testCmd, author string) (PR, error) {
	lock, err := lockfile.AcquireWithin(filepath.Join(prsDir(home), ".open.lock"), 30*time.Second, lockfile.Holder{Name: agentName(), Intent: "open source proposal"})
	if err != nil {
		return PR{}, err
	}
	defer lock.Release()
	return openPRUnlocked(home, repo, branch, title, testCmd, author, nil)
}

// OpenShapePR records one idempotent proposal for a shaping submission.
// It does not grant review approval, waive checks or merge the proposal.
func OpenShapePR(home, repo, branch, title string, shape ShapePR) (PR, error) {
	if shape.Submission == "" {
		return PR{}, fmt.Errorf("src: shaping proposal requires a submission identity")
	}
	lock, err := lockfile.AcquireWithin(filepath.Join(prsDir(home), ".open.lock"), 30*time.Second, lockfile.Holder{Name: shape.Actor, Intent: "open shaped source proposal"})
	if err != nil {
		return PR{}, err
	}
	defer lock.Release()
	existing, err := ListPRs(home, repo)
	if err != nil {
		return PR{}, err
	}
	for _, pr := range existing {
		if pr.Shape != nil && pr.Shape.Submission == shape.Submission {
			return pr, nil
		}
	}
	pr, err := openPRUnlocked(home, repo, branch, title, "", "", &shape)
	if err != nil {
		return pr, err
	}
	return pr, nil
}

func openPRUnlocked(home, repo, branch, title, testCmd, author string, shape *ShapePR) (PR, error) {
	if strings.TrimSpace(title) == "" {
		return PR{}, fmt.Errorf("src: pr open needs --title")
	}
	dir, err := ResolveCheckout(home, repo)
	if err != nil {
		return PR{}, err
	}
	if err := EnsureLocal(home, repo); err != nil {
		return PR{}, err
	}
	if ok, err := branchExists(dir, branch); err != nil {
		return PR{}, err
	} else if !ok {
		return PR{}, fmt.Errorf("src: branch %q does not exist in %s", branch, repo)
	}
	headSHA, err := ygit.ResolveCommit(dir, branch)
	if err != nil {
		return PR{}, err
	}
	baseSHA, err := mergeBase(dir, localBranch, headSHA)
	if err != nil {
		return PR{}, fmt.Errorf("src: merge base of %s and %s: %w", localBranch, shortSHA(headSHA), err)
	}
	hasDiff := false
	if baseSHA != headSHA {
		text, err := diffText(dir, baseSHA, headSHA)
		if err != nil {
			return PR{}, err
		}
		if strings.TrimSpace(text) != "" {
			hasDiff = true
		}
	}
	if !hasDiff {
		return PR{}, fmt.Errorf("src: branch %q has no diff against base %s", branch, localBranch)
	}
	id, err := nextPRID(home)
	if err != nil {
		return PR{}, err
	}
	pr := PR{
		Shape: shape,
		ID:    id, Repo: repo, Title: title, Author: agentName(), AuthorVendor: vendor(agentName()),
		Base: localBranch, Head: branch, HeadSHA: headSHA,
		State: PRStateOpen, CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if shape != nil && shape.SubmittedBy != "" {
		pr.Author = shape.SubmittedBy
		pr.AuthorVendor = vendor(pr.Author)
	}
	if author = strings.TrimSpace(author); author != "" {
		pr.Author = author
		pr.AuthorVendor = vendor(author)
	}
	return testAndSavePR(home, dir, pr, testCmd)
}

// UpdatePRHead refreshes an open proposal at its topic branch tip and reruns its test.
func UpdatePRHead(home, id, headSHA, testCmd string) (PR, error) {
	lock, err := lockfile.AcquireWithin(filepath.Join(prsDir(home), ".open.lock"), 30*time.Second, lockfile.Holder{Name: agentName(), Intent: "update source proposal"})
	if err != nil {
		return PR{}, err
	}
	defer lock.Release()
	pr, err := GetPR(home, id)
	if err != nil {
		return PR{}, err
	}
	if pr.State != PRStateOpen {
		return PR{}, fmt.Errorf("src: PR %s is %s, not open. Try 'bashy shape wish src/%s REQUEST' or 'bashy shape status src/%s'", id, pr.State, pr.Repo, pr.Repo)
	}
	dir, err := ResolveCheckout(home, pr.Repo)
	if err != nil {
		return PR{}, err
	}
	tip, err := ygit.ResolveCommit(dir, plumbing.NewBranchReferenceName(pr.Head).String())
	if err != nil {
		return PR{}, err
	}
	if tip != headSHA {
		return PR{}, fmt.Errorf("src: branch %q is at %s, expected %s", pr.Head, tip, headSHA)
	}
	pr.HeadSHA = headSHA
	if files, err := prDiffFiles(dir, pr); err != nil {
		return PR{}, err
	} else if len(files) == 0 {
		return PR{}, fmt.Errorf("src: branch %q has no diff against base %s", pr.Head, localBranch)
	}
	pr.Suites, pr.SuiteComplete = nil, false
	pr.Reviewer, pr.ReviewVerdict, pr.ReviewEvidence = "", "", ""
	if strings.TrimSpace(testCmd) == "" {
		testCmd = pr.TestCmd
	}
	return testAndSavePR(home, dir, pr, testCmd)
}

func testAndSavePR(home, dir string, pr PR, testCmd string) (PR, error) {
	if testCmd != "" {
		pr.TestCmd = testCmd
		out, ok := runPRTest(dir, pr.HeadSHA, testCmd)
		pr.TestOutput = out
		if ok {
			pr.TestResult = "pass"
		} else {
			pr.TestResult = "fail"
		}
	}
	if err := savePR(home, pr); err != nil {
		return PR{}, err
	}
	return pr, nil
}

// runPRTest executes the author's own test command at headSHA and reports
// pass/fail with truncated combined output.
//
// It runs in an isolated clone detached at that commit, never in the live
// checkout: the checkout is the version the user is running, and a test
// that can edit it is not a test of the candidate. The environment is
// scrubbed the same way a contained run's is, so the command sees a
// minimal PATH and a HOME inside the clone rather than the operator's.
// A clone that cannot be made is a failed test, not a skipped one.
func runPRTest(dir, headSHA, cmd string) (string, bool) {
	clone, err := verify.IsolatedClone(dir, headSHA)
	if err != nil {
		return "src: could not isolate the candidate for testing: " + err.Error(), false
	}
	defer os.RemoveAll(clone)
	ctx, cancel := context.WithTimeout(context.Background(), prTestTimeout)
	defer cancel()
	var c *exec.Cmd
	if runtime.GOOS == "windows" {
		c = exec.CommandContext(ctx, "cmd", "/C", cmd)
	} else {
		c = exec.CommandContext(ctx, "sh", "-c", cmd)
	}
	c.Dir = clone
	if runtime.GOOS != "windows" {
		// The scrub builds a POSIX PATH/HOME/TMPDIR. Imposing that on
		// cmd.exe would break the shell rather than contain it, so on
		// Windows the command keeps the parent environment for now.
		set, cleanup, err := prTestEnv()
		if err != nil {
			return "src: could not prepare the test environment: " + err.Error(), false
		}
		defer cleanup()
		c.Env = contain.Scrub(clone, nil, set)
	}
	var buf bytes.Buffer
	c.Stdout = &buf
	c.Stderr = &buf
	err = c.Run()
	out := buf.String()
	const maxOutput = 4000
	if len(out) > maxOutput {
		out = out[:maxOutput] + "\n…(truncated)"
	}
	return out, err == nil
}

// prTestTimeout bounds one PR test. A Go repository's gate is a build at
// least; two minutes did not cover one even with warm caches.
const prTestTimeout = 20 * time.Minute

// prTestEnv is what the PR test sees beyond the scrubbed floor. TMPDIR lives
// outside the clone: Go ignores a go.mod in the system temp root ("ignoring
// go.mod in system temp root"), so a clone that is its own TMPDIR fails
// every Go gate with "go.mod file not found". The Go build and module caches
// are the operator's: both are content-addressed, and an empty cache in the
// clone turns every gate into a full download and rebuild.
func prTestEnv() (map[string]string, func(), error) {
	tmp, err := os.MkdirTemp("", "src-pr-tmp-")
	if err != nil {
		return nil, func() {}, err
	}
	set := map[string]string{"TMPDIR": tmp}
	if out, err := exec.Command("go", "env", "GOCACHE", "GOMODCACHE").Output(); err == nil {
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		if len(lines) == 2 && filepath.IsAbs(lines[0]) && filepath.IsAbs(lines[1]) {
			set["GOCACHE"], set["GOMODCACHE"] = lines[0], lines[1]
		}
	}
	return set, func() { os.RemoveAll(tmp) }, nil
}

// GetPR reads one PR record by id.
func GetPR(home, id string) (PR, error) {
	raw, err := os.ReadFile(prPath(home, id))
	if err != nil {
		if os.IsNotExist(err) {
			return PR{}, fmt.Errorf("src: no PR %q", id)
		}
		return PR{}, err
	}
	var pr PR
	if err := json.Unmarshal(raw, &pr); err != nil {
		return PR{}, fmt.Errorf("src: corrupt PR %s: %w", id, err)
	}
	return pr, nil
}

// ListPRs reads every PR record, oldest first, optionally filtered to one
// repo.
func ListPRs(home, repo string) ([]PR, error) {
	entries, err := os.ReadDir(prsDir(home))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []PR
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		if _, err := strconv.Atoi(id); err != nil {
			continue
		}
		pr, err := GetPR(home, id)
		if err != nil {
			return nil, err
		}
		if repo != "" && pr.Repo != repo {
			continue
		}
		out = append(out, pr)
	}
	sort.Slice(out, func(i, j int) bool {
		ii, _ := strconv.Atoi(out[i].ID)
		jj, _ := strconv.Atoi(out[j].ID)
		return ii < jj
	})
	return out, nil
}

// prDiffFiles returns the repo-relative paths the PR introduces: the diff
// from the merge base of local and the recorded head SHA to that SHA.
// Pinning the recorded SHA (not the moving branch tip) keeps the recorded
// test result meaningful.
func prDiffFiles(dir string, pr PR) ([]string, error) {
	base, err := mergeBase(dir, localBranch, pr.HeadSHA)
	if err != nil {
		return nil, fmt.Errorf("src: PR %s head %s: %w", pr.ID, shortSHA(pr.HeadSHA), err)
	}
	if base == pr.HeadSHA {
		return nil, nil
	}
	return changedFiles(dir, base, pr.HeadSHA)
}

// ClosePR closes an open PR without merging.
func ClosePR(home, id string) (PR, error) {
	pr, err := GetPR(home, id)
	if err != nil {
		return PR{}, err
	}
	if pr.State != PRStateOpen {
		return PR{}, fmt.Errorf("src: PR %s is %s, not open", id, pr.State)
	}
	pr.State = PRStateClosed
	pr.ClosedAt = time.Now().UTC().Format(time.RFC3339)
	if err := savePR(home, pr); err != nil {
		return PR{}, err
	}
	return pr, nil
}

// MergePR merges the recorded candidate into local. Core path changes require
// a complete passing suite, independent different-vendor review, and sealed
// verification. Other paths retain the established protected-path policy.
func MergePR(home, id string) (PR, error) {
	return MergePRForPrincipal(home, id, "")
}

// MergePRForPrincipal checks the verification evidence for the caller's resolved
// principal. An empty principal uses the configured Principal fallback.
func MergePRForPrincipal(home, id, principal string) (PR, error) {
	pr, err := GetPR(home, id)
	if err != nil {
		return PR{}, err
	}
	if pr.State != PRStateOpen {
		return PR{}, fmt.Errorf("src: PR %s is %s, not open", id, pr.State)
	}
	if pr.TestResult == "fail" {
		return PR{}, fmt.Errorf("src: refusing PR %s: recorded test failed (%s)", id, pr.TestCmd)
	}
	dir, policyRepo, err := resolveCheckout(home, pr.Repo, true)
	if err != nil {
		return PR{}, err
	}
	if err := requireClean(dir); err != nil {
		return PR{}, err
	}
	baseSHA, err := mergeBase(dir, localBranch, pr.HeadSHA)
	if err != nil {
		return PR{}, err
	}
	files, err := changedFiles(dir, baseSHA, pr.HeadSHA)
	if err != nil {
		return PR{}, err
	}
	covered, core, err := approvalsCoverProtected(home, pr.Repo, policyRepo, files)
	if err != nil {
		return PR{}, err
	}
	if len(core) > 0 {
		var missing []string
		if !suitePass(pr) {
			missing = append(missing, "full-suite pass")
		}
		if pr.ReviewVerdict != "pass" || pr.Reviewer == "" || pr.AuthorVendor == "" || vendor(pr.Reviewer) == pr.AuthorVendor {
			missing = append(missing, "different-vendor pass review")
		}
		if e := requireEvidence(home, dir, pr, baseSHA, principal); e != nil {
			missing = append(missing, "sealed verify: "+e.Error())
		}
		if len(missing) > 0 {
			return PR{}, fmt.Errorf("src: refusing core PR %s: missing %s", id, strings.Join(missing, "; "))
		}
	}
	var prot []string
	for _, f := range files {
		if PathClass(policyRepo, f) == ClassProtected {
			prot = append(prot, f)
		}
	}
	if !covered && len(core) == 0 {
		return PR{}, fmt.Errorf("src: refusing PR %s: protected path(s) %s need an approval record (see the approve verb)",
			id, strings.Join(prot, ", "))
	}
	// Policy said yes; evidence still has to. The override is checked
	// first only so an operator who already reviewed the whole change is
	// not sent to re-verify something they have signed off.
	waived, err := approvalsCoverAll(home, pr.Repo, files)
	if err != nil {
		return PR{}, err
	}
	if !waived && len(core) == 0 {
		if err := requireEvidence(home, dir, pr, baseSHA, principal); err != nil {
			return PR{}, err
		}
	}

	cur, err := currentBranch(dir)
	if err != nil {
		return PR{}, err
	}
	if err := unlockRepo(dir, pr.Repo); err != nil {
		return PR{}, err
	}
	restore := func() {
		if cur != "" {
			_, _ = ygit.Checkout(ygit.CheckoutOptions{RepoPath: dir, Branch: cur})
		}
		_ = relockRepo(dir, policyRepo)
	}
	if err := checkoutUnlocked(home, dir, pr.Repo, localBranch); err != nil {
		restore()
		return PR{}, err
	}
	if _, err := ygit.Merge(ygit.MergeOptions{RepoPath: dir, Ref: pr.HeadSHA}); err != nil {
		restore()
		var ce *ygit.ConflictError
		if errors.As(err, &ce) && len(ce.Files) > 0 {
			return PR{}, fmt.Errorf("src: PR %s conflicts on %s: %w", id, strings.Join(ce.Files, ", "), err)
		}
		return PR{}, fmt.Errorf("src: merge PR %s: %w", id, err)
	}
	mergedSHA, err := ygit.ResolveCommit(dir, localBranch)
	if err != nil {
		restore()
		return PR{}, err
	}
	pr.BaseSHA = baseSHA
	pr.State = PRStateMerged
	pr.MergedSHA = mergedSHA
	pr.MergedAt = time.Now().UTC().Format(time.RFC3339)
	pr.TouchedProtected = len(prot) > 0
	pr.CoreRepair = len(core) > 0
	if err := savePR(home, pr); err != nil {
		restore()
		return PR{}, err
	}
	restore()
	return pr, nil
}

// prBeforeSHA returns the commit local was at immediately before p was merged.
// A 3-way merge commit records [ours, theirs], so its first parent preserves
// earlier approvals on local; a fast-forward merge returns p.BaseSHA.
func prBeforeSHA(r *gogit.Repository, p PR) (string, error) {
	c, err := r.CommitObject(plumbing.NewHash(p.MergedSHA))
	if err != nil {
		return "", err
	}
	if p.MergedSHA != p.HeadSHA && c.NumParents() > 0 {
		return c.ParentHashes[0].String(), nil
	}
	if p.BaseSHA != "" {
		return p.BaseSHA, nil
	}
	parent, err := c.Parent(0)
	if err != nil {
		return "", err
	}
	return parent.Hash.String(), nil
}

// latestMergedPR selects the topologically latest merged proposal on local.
// ListPRs supplies numeric ID order, so equal timestamps favor the larger ID.
func latestMergedPR(dir string, active []PR) (PR, error) {
	sort.SliceStable(active, func(i, j int) bool { return active[i].MergedAt < active[j].MergedAt })
next:
	for i := len(active) - 1; i >= 0; i-- {
		p := active[i]
		for _, other := range active {
			if p.MergedSHA == other.MergedSHA {
				continue
			}
			ancestor, err := ygit.IsAncestor(dir, p.MergedSHA, other.MergedSHA)
			if err != nil {
				return PR{}, err
			}
			if ancestor {
				continue next
			}
		}
		return p, nil
	}
	return PR{}, ErrNothingToUndo
}

// undoTarget finds the latest active approval on local above pristine and
// refuses when un-undone commits sit above it.
func undoTarget(r *gogit.Repository, home, repo, dir, pristineSHA, localTip string) (PR, error) {
	prs, err := ListPRs(home, "")
	if err != nil {
		return PR{}, err
	}
	var active []PR
	undone := make(map[string]string)
	for _, p := range prs {
		if p.MergedSHA == "" || (p.State != PRStateMerged && p.State != PRStateUndone) {
			continue
		}
		if pDir, err := ResolveCheckout(home, p.Repo); err != nil || pDir != dir {
			continue
		}
		if p.State == PRStateUndone {
			if p.UndoSHA != "" {
				if before, berr := prBeforeSHA(r, p); berr == nil {
					undone[p.UndoSHA] = before
				}
			}
			continue
		}
		if p.MergedSHA == pristineSHA {
			continue
		}
		above, err := ygit.IsAncestor(dir, pristineSHA, p.MergedSHA)
		if err != nil {
			return PR{}, err
		}
		if !above {
			continue
		}
		onLocal, err := ygit.IsAncestor(dir, p.MergedSHA, localTip)
		if err != nil {
			return PR{}, err
		}
		if onLocal {
			active = append(active, p)
		}
	}
	target, err := latestMergedPR(dir, active)
	if err != nil {
		return PR{}, err
	}
	// Skip balanced proposal/undo spans; any intervening commit would be
	// overwritten by restoring target's pre-merge tree.
	var later []string
	for cur := localTip; cur != target.MergedSHA; {
		if before, ok := undone[cur]; ok {
			delete(undone, cur)
			skip, err := ygit.IsAncestor(dir, target.MergedSHA, before)
			if err != nil {
				return PR{}, err
			}
			if skip {
				cur = before
				continue
			}
		}
		c, err := r.CommitObject(plumbing.NewHash(cur))
		if err != nil {
			return PR{}, err
		}
		subject, _, _ := strings.Cut(strings.TrimSpace(c.Message), "\n")
		later = append(later, shortSHA(cur)+" "+subject)
		if c.NumParents() == 0 {
			break
		}
		cur = c.ParentHashes[0].String()
	}
	if len(later) > 0 {
		for i, j := 0, len(later)-1; i < j; i, j = i+1, j-1 {
			later[i], later[j] = later[j], later[i]
		}
		return PR{}, fmt.Errorf("later commits on local after PR %s: %s — inspect them with bashy src log %s or preview a reset with bashy src revert %s", target.ID, strings.Join(later, "; "), repo, repo)
	}
	return target, nil
}

// pruneDeletedParents removes empty directories left behind after a reset deletes files.
func pruneDeletedParents(dir string, changes object.Changes) {
	for _, change := range changes {
		if change.To.Name != "" || !filepath.IsLocal(change.From.Name) {
			continue
		}
		for parent := filepath.Dir(change.From.Name); parent != "."; parent = filepath.Dir(parent) {
			path := filepath.Join(dir, parent)
			entries, err := os.ReadDir(path)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil || len(entries) != 0 || os.Remove(path) != nil {
				break
			}
		}
	}
}

// UndoLastMergedPR restores local to the tree before the last approved proposal
// by recording a new commit on top, preserving git history and pristine.
func UndoLastMergedPR(home, repo, actor string) (result PR, err error) {
	defer func() {
		if errors.Is(err, ErrNothingToUndo) {
			err = fmt.Errorf("%w for %s: run bashy shape wish src/%s REQUEST or bashy src status %s", err, repo, repo, repo)
		} else if err != nil {
			err = fmt.Errorf("src: undo on %s: %w", repo, err)
		}
	}()
	who := strings.TrimSpace(actor)
	if who == "" {
		who = agentName()
	}
	lock, err := lockfile.AcquireWithin(filepath.Join(prsDir(home), ".open.lock"), 30*time.Second, lockfile.Holder{Name: who, Intent: "undo source proposal"})
	if err != nil {
		return PR{}, err
	}
	defer lock.Release()
	dir, policyRepo, err := resolveCheckout(home, repo, true)
	if err != nil {
		return PR{}, err
	}
	if err := requireClean(dir); err != nil {
		return PR{}, err
	}
	for _, branch := range []string{pristineBranch, localBranch} {
		ok, err := branchExists(dir, branch)
		if err != nil {
			return PR{}, err
		}
		if !ok {
			if branch == localBranch {
				return PR{}, ErrNothingToUndo
			}
			return PR{}, fmt.Errorf("missing pristine branch: run bashy src fetch %s", repo)
		}
	}
	pristineSHA, err := ygit.ResolveCommit(dir, pristineBranch)
	if err != nil {
		return PR{}, err
	}
	localTip, err := ygit.ResolveCommit(dir, localBranch)
	if err != nil {
		return PR{}, err
	}
	if localTip == pristineSHA {
		return PR{}, ErrNothingToUndo
	}
	r, err := gogit.PlainOpen(dir)
	if err != nil {
		return PR{}, err
	}
	target, err := undoTarget(r, home, repo, dir, pristineSHA, localTip)
	if err != nil {
		return PR{}, err
	}
	before, err := prBeforeSHA(r, target)
	if err != nil {
		return PR{}, err
	}
	beforeCommit, err := r.CommitObject(plumbing.NewHash(before))
	if err != nil {
		return PR{}, err
	}
	tip, err := r.CommitObject(plumbing.NewHash(localTip))
	if err != nil {
		return PR{}, err
	}
	from, err := tip.Tree()
	if err != nil {
		return PR{}, err
	}
	to, err := beforeCommit.Tree()
	if err != nil {
		return PR{}, err
	}
	if err := checkForwardOnlyTrees(to, from, target.MergedSHA, fmt.Sprintf("PR %s: %s", target.ID, target.Title),
		fmt.Sprintf("make a new change that repairs it forward (`bashy shape wish src/%s \"...\"`)", repo)); err != nil {
		return PR{}, err
	}
	changes, err := object.DiffTree(from, to)
	if err != nil {
		return PR{}, err
	}
	previous, err := currentBranch(dir)
	if err != nil {
		return PR{}, err
	}
	now := time.Now().UTC()
	undoSHA, err := recordLineCommit(dir, tip.Hash, beforeCommit.TreeHash, fmt.Sprintf("Undo PR %s: %s\n", target.ID, target.Title), who, "bashy@localhost", now)
	if err != nil {
		return PR{}, err
	}
	defer func() {
		if previous != "" && previous != localBranch {
			_, restoreErr := ygit.Checkout(ygit.CheckoutOptions{RepoPath: dir, Branch: previous})
			err = errors.Join(err, restoreErr)
		}
		err = errors.Join(err, relockRepo(dir, policyRepo))
	}()
	if err := checkoutUnlocked(home, dir, policyRepo, localBranch); err != nil {
		return PR{}, err
	}
	if _, err := ygit.Reset(ygit.ResetOpts{RepoPath: dir, Mode: ygit.ResetHard, Commit: undoSHA}); err != nil {
		return PR{}, err
	}
	target.State = PRStateUndone
	target.UndoneBy = who
	target.UndoneAt = now.Format(time.RFC3339)
	target.UndoSHA = undoSHA
	if err := savePR(home, target); err != nil {
		_, _ = ygit.Reset(ygit.ResetOpts{RepoPath: dir, Mode: ygit.ResetHard, Commit: localTip})
		return PR{}, err
	}
	pruneDeletedParents(dir, changes)
	return target, nil
}

// ProposalFiles reports the paths subject to the source merge policy.
func ProposalFiles(dir string, pr PR) ([]string, error) { return prDiffFiles(dir, pr) }
