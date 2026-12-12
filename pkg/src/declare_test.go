package src_test

// Sprint 845: the user's own repositories in src (`src fetch NAME --from
// SRC`). Local fixtures only — a bare repo stands in for the private remote
// and a clone of it for the user's seed checkout. No network.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	gogit "github.com/go-git/go-git/v5"
	ygit "github.com/qiangli/yoke/git"
	"github.com/qiangli/yoke/pkg/src"
)

// privateRemote builds a one-commit bare repository: the fake private remote.
func privateRemote(t *testing.T) (remote, tip string) {
	t.Helper()
	root := t.TempDir()
	work := filepath.Join(root, "author")
	writeWork(t, work, "app.txt", "v1\n")
	writeWork(t, work, "README.md", "# private app\n")
	if _, err := ygit.Init(ygit.InitOptions{Path: work}); err != nil {
		t.Fatalf("init: %v", err)
	}
	tip = commitWork(t, work, "first")
	remote = filepath.Join(root, "private.git")
	if _, err := gogit.PlainClone(remote, true, &gogit.CloneOptions{URL: work}); err != nil {
		t.Fatalf("bare clone: %v", err)
	}
	return remote, tip
}

// seedCheckout clones remote into a plain checkout: the user's own working
// copy, whose origin is the private remote.
func seedCheckout(t *testing.T, remote string) string {
	t.Helper()
	seed := filepath.Join(t.TempDir(), "checkout")
	if _, err := gogit.PlainClone(seed, false, &gogit.CloneOptions{URL: remote}); err != nil {
		t.Fatalf("seed clone: %v", err)
	}
	return seed
}

// pushRemote lands one more commit on the fake remote and returns its SHA.
func pushRemote(t *testing.T, remote string, files map[string]string, msg string) string {
	t.Helper()
	work := filepath.Join(t.TempDir(), "push")
	if _, err := gogit.PlainClone(work, false, &gogit.CloneOptions{URL: remote}); err != nil {
		t.Fatalf("clone remote: %v", err)
	}
	for rel, body := range files {
		writeWork(t, work, rel, body)
	}
	sha := commitWork(t, work, msg)
	if _, err := ygit.Push(ygit.PushOptions{RepoPath: work}); err != nil {
		t.Fatalf("push: %v", err)
	}
	return sha
}

func branchesOf(t *testing.T, dir string) []string {
	t.Helper()
	_, lines, err := ygit.Branch(ygit.BranchOptions{RepoPath: dir})
	if err != nil {
		t.Fatalf("branches: %v", err)
	}
	var out []string
	for _, l := range lines {
		out = append(out, strings.TrimPrefix(strings.TrimPrefix(l, "* "), "  "))
	}
	return out
}

// onlyUpstream asserts dir carries exactly one remote, `upstream`, at url.
func onlyUpstream(t *testing.T, dir, url string) {
	t.Helper()
	_, remotes, err := ygit.Remotes(dir)
	if err != nil {
		t.Fatalf("remotes: %v", err)
	}
	if len(remotes) != 1 || remotes[0].Name != "upstream" || len(remotes[0].URLs) != 1 || remotes[0].URLs[0] != url {
		t.Fatalf("remotes = %+v, want exactly upstream -> %s", remotes, url)
	}
}

func TestFetchFromSeedBranchPRUpgrade(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_AGENT", "test-agent")
	remote, tip := privateRemote(t)
	seed := seedCheckout(t, remote)

	// The seed step needs no access to the remote: take it away meanwhile.
	away := remote + ".unreachable"
	if err := os.Rename(remote, away); err != nil {
		t.Fatal(err)
	}
	msg, err := src.FetchFrom(home, "myapp", seed, "")
	if rerr := os.Rename(away, remote); rerr != nil {
		t.Fatal(rerr)
	}
	if err != nil {
		t.Fatalf("FetchFrom: %v", err)
	}
	if !strings.Contains(msg, "fetched myapp at") || !strings.Contains(msg, "private") {
		t.Errorf("FetchFrom msg = %q, want a private fetch confirmation", msg)
	}

	// A real clone bashy owns: a directory with its own .git directory, the
	// branch pristine at the remote tip, and the one remote upstream.
	dir := filepath.Join(home, "src", "myapp")
	if st, err := os.Lstat(dir); err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("tree %s: %v, %v; want a real directory", dir, st, err)
	}
	if st, err := os.Lstat(filepath.Join(dir, ".git")); err != nil || !st.IsDir() {
		t.Fatalf(".git: %v, %v; want a directory (a clone, not a worktree)", st, err)
	}
	if got := branchesOf(t, dir); len(got) != 1 || got[0] != "pristine" {
		t.Errorf("branches = %q, want only pristine", got)
	}
	if sha := resolve(t, dir, "pristine"); sha != tip {
		t.Errorf("pristine = %s, want the remote tip %s", sha, tip)
	}
	onlyUpstream(t, dir, remote)
	if body := readWork(t, dir, "app.txt"); body != "v1\n" {
		t.Errorf("app.txt = %q", body)
	}

	// Recorded as declared + private; an OSS sibling and an unknown name are not.
	if !src.IsPrivate(home, "myapp") {
		t.Error("IsPrivate(myapp) = false, want true")
	}
	if src.IsPrivate(home, "yoke") {
		t.Error("IsPrivate(yoke) = true, want false for an OSS sibling")
	}
	if src.IsPrivate(home, "never-declared") {
		t.Error("IsPrivate(never-declared) = true, want false")
	}
	if up, err := src.PromotionUpstream(home, "myapp"); err != nil || up != remote {
		t.Errorf("recorded upstream = %q, %v; want %s", up, err, remote)
	}

	// The seed checkout is untouched.
	if sha := resolve(t, seed, "HEAD"); sha != tip {
		t.Errorf("seed HEAD moved to %s", sha)
	}
	if _, entries, err := ygit.Status(seed); err != nil || len(entries) != 0 {
		t.Errorf("seed status = %v, %v; want clean", entries, err)
	}
	if _, remotes, err := ygit.Remotes(seed); err != nil || len(remotes) != 1 || remotes[0].Name != "origin" {
		t.Errorf("seed remotes = %+v, %v; want its own origin only", remotes, err)
	}

	// A bare fetch of the declared name is a no-op, never a release pin.
	if msg, err := src.Fetch(home, "myapp"); err != nil || !strings.Contains(msg, "private repo") {
		t.Errorf("bare Fetch(myapp) = %q, %v; want a private no-op", msg, err)
	}

	// Branch, a local PR with a test command, merge onto local.
	if err := src.CreateBranch(home, "myapp", "topic"); err != nil {
		t.Fatalf("CreateBranch: %v", err)
	}
	writeWork(t, dir, "app.txt", "v1\nlocal change\n")
	commitWork(t, dir, "local change")
	pr, err := src.OpenPR(home, "myapp", "topic", "Local change", "true")
	if err != nil {
		t.Fatalf("OpenPR: %v", err)
	}
	if pr.Repo != "myapp" || pr.TestResult != "pass" {
		t.Fatalf("PR = %+v, want repo=myapp test=pass", pr)
	}
	if _, err := src.WriteApproval(home, src.ApprovalRecord{
		Repo: "myapp", Paths: []string{""},
		Approver: "test-operator", Reason: "fixture: reviewed in full",
	}); err != nil {
		t.Fatalf("WriteApproval: %v", err)
	}
	if _, err := src.MergePR(home, pr.ID); err != nil {
		t.Fatalf("MergePR: %v", err)
	}
	localBefore := resolve(t, dir, "local")

	// The remote moves; upgrade re-pins pristine and rebases local onto it.
	newTip := pushRemote(t, remote, map[string]string{"UPSTREAM.md": "# upstream\n"}, "upstream moves")
	conflicts, err := src.Upgrade(home, "myapp", newTip)
	if err != nil || len(conflicts) != 0 {
		t.Fatalf("Upgrade = %v, %v; want clean", conflicts, err)
	}
	if sha := resolve(t, dir, "pristine"); sha != newTip {
		t.Errorf("pristine = %s, want %s", sha, newTip)
	}
	localAfter := resolve(t, dir, "local")
	if localAfter == localBefore || localAfter == newTip {
		t.Errorf("local = %s, want a replayed commit past %s", localAfter, newTip)
	}
	if anc, err := ygit.IsAncestor(dir, newTip, localAfter); err != nil || !anc {
		t.Errorf("new pristine is not an ancestor of local: anc=%v err=%v", anc, err)
	}
	if _, err := ygit.Checkout(ygit.CheckoutOptions{RepoPath: dir, Branch: "local"}); err != nil {
		t.Fatal(err)
	}
	if body := readWork(t, dir, "app.txt"); !strings.Contains(body, "local change") {
		t.Errorf("local change lost across upgrade: %q", body)
	}
	if body := readWork(t, dir, "UPSTREAM.md"); !strings.Contains(body, "upstream") {
		t.Errorf("upstream change missing after upgrade: %q", body)
	}
	// Still one remote, still private, nothing pushed to the remote.
	onlyUpstream(t, dir, remote)
	if !src.IsPrivate(home, "myapp") {
		t.Error("IsPrivate(myapp) = false after upgrade")
	}
	if sha := resolve(t, remote, "HEAD"); sha != newTip {
		t.Errorf("remote HEAD = %s, want %s (src must never push)", sha, newTip)
	}
}

func TestFetchFromSeedAheadAndDirty(t *testing.T) {
	home := t.TempDir()
	remote, tip := privateRemote(t)
	seed := seedCheckout(t, remote)
	writeWork(t, seed, "app.txt", "v1\nunpushed\n")
	ahead := commitWork(t, seed, "unpushed work")
	writeWork(t, seed, "scratch.txt", "not committed\n")

	msg, err := src.FetchFrom(home, "mine", seed, "")
	if err != nil {
		t.Fatalf("FetchFrom: %v", err)
	}
	if !strings.Contains(msg, "uncommitted") {
		t.Errorf("msg = %q, want a note about the seed's uncommitted changes", msg)
	}
	dir := filepath.Join(home, "src", "mine")
	// pristine is the upstream tip the seed last saw; the unpushed commit
	// rides on local.
	if sha := resolve(t, dir, "pristine"); sha != tip {
		t.Errorf("pristine = %s, want the upstream tip %s", sha, tip)
	}
	if sha := resolve(t, dir, "local"); sha != ahead {
		t.Errorf("local = %s, want the seed's HEAD %s", sha, ahead)
	}
	if _, err := os.Stat(filepath.Join(dir, "scratch.txt")); err == nil {
		t.Error("the seed's uncommitted file was copied into the clone")
	}
	onlyUpstream(t, dir, remote)
	// The seed keeps its uncommitted work and its HEAD.
	if body := readWork(t, seed, "scratch.txt"); body != "not committed\n" {
		t.Errorf("seed scratch.txt = %q", body)
	}
	if sha := resolve(t, seed, "HEAD"); sha != ahead {
		t.Errorf("seed HEAD moved to %s", sha)
	}
	st, err := src.State(home, "mine")
	if err != nil || st.State != src.StateModified || st.Base != tip || st.Local != ahead {
		t.Errorf("State = %+v, %v; want {modified %s %s}", st, err, tip, ahead)
	}
}

func TestFetchFromSeedWithoutRemoteNeedsUpstream(t *testing.T) {
	home := t.TempDir()
	remote, _ := privateRemote(t)
	seed := filepath.Join(t.TempDir(), "loose")
	writeWork(t, seed, "app.txt", "v1\n")
	if _, err := ygit.Init(ygit.InitOptions{Path: seed}); err != nil {
		t.Fatal(err)
	}
	head := commitWork(t, seed, "first")

	_, err := src.FetchFrom(home, "loose", seed, "")
	if err == nil || !strings.Contains(err.Error(), "no upstream remote") || !strings.Contains(err.Error(), "--upstream") {
		t.Fatalf("FetchFrom without an upstream = %v, want a refusal naming --upstream", err)
	}
	if _, serr := os.Lstat(filepath.Join(home, "src", "loose")); serr == nil {
		t.Error("a refused fetch left a tree behind")
	}
	if src.IsPrivate(home, "loose") {
		t.Error("a refused fetch left a declaration behind")
	}

	if _, err := src.FetchFrom(home, "loose", seed, remote); err != nil {
		t.Fatalf("FetchFrom --upstream: %v", err)
	}
	dir := filepath.Join(home, "src", "loose")
	onlyUpstream(t, dir, remote)
	if sha := resolve(t, dir, "pristine"); sha != head {
		t.Errorf("pristine = %s, want the seed's HEAD %s", sha, head)
	}
	if !src.IsPrivate(home, "loose") {
		t.Error("IsPrivate(loose) = false, want true")
	}
}

func TestFetchFromRefusals(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	remote, _ := privateRemote(t)
	seed := seedCheckout(t, remote)

	refused := func(name, from, upstream string, wants ...string) {
		t.Helper()
		_, err := src.FetchFrom(home, name, from, upstream)
		if err == nil {
			t.Fatalf("FetchFrom(%q, %q, %q) succeeded, want a refusal", name, from, upstream)
		}
		for _, w := range append(wants, "Fix: ") {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("FetchFrom(%q) error %q is missing %q", name, err, w)
			}
		}
	}

	// A name that collides with an OSS sibling, or a shipped example/app.
	refused("yoke", seed, "", "OSS sibling", "bashy src fetch yoke")
	refused("console", seed, "", "shipped example or app")
	prev := src.ShippedNames
	src.ShippedNames = func() []string { return []string{"club"} }
	t.Cleanup(func() { src.ShippedNames = prev })
	refused("club", seed, "", "shipped example or app")
	// Names that cannot be one directory under src/.
	for _, bad := range []string{"", ".prs", "-x", "a/b", `a\b`, "a b"} {
		refused(bad, seed, "", "invalid repo name")
	}
	// A seed path that is not a git repository.
	plain := filepath.Join(t.TempDir(), "plain")
	writeWork(t, plain, "app.txt", "v1\n")
	refused("plainapp", plain, "", "not a git repository")
	// A public OSS sibling is never recorded as private under another name.
	refused("sneaky", seed, "https://github.com/qiangli/yoke.git", "public OSS sibling")
	// An existing tree is never overwritten — declared or not.
	if err := os.MkdirAll(filepath.Join(home, "src", "taken"), 0o755); err != nil {
		t.Fatal(err)
	}
	refused("taken", seed, "", "already exists")
	if _, err := src.FetchFrom(home, "mine", seed, ""); err != nil {
		t.Fatalf("FetchFrom: %v", err)
	}
	refused("mine", seed, "", "already exists", "bashy src upgrade mine")

	// No refusal left a tree or a declaration behind.
	for _, name := range []string{"yoke", "console", "club", "plainapp", "sneaky"} {
		if _, err := os.Lstat(filepath.Join(home, "src", name)); err == nil {
			t.Errorf("refused name %q left a tree", name)
		}
		if src.IsPrivate(home, name) {
			t.Errorf("refused name %q is recorded private", name)
		}
	}

	// A bare fetch of an undeclared name keeps the allowlist refusal and now
	// names the way in.
	_, err := src.Fetch(home, "plainapp")
	if err == nil || !strings.Contains(err.Error(), "refusing proprietary or unknown repo") || !strings.Contains(err.Error(), "--from") {
		t.Errorf("bare Fetch(plainapp) = %v, want the allowlist refusal naming --from", err)
	}

	// The flag surface: --from needs NAME; --upstream needs --from.
	run := func(args ...string) (string, error) {
		cmd := src.NewSrcCmd()
		var out strings.Builder
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return out.String(), err
	}
	if _, err := run("fetch", "--from", seed); err == nil || !strings.Contains(err.Error(), "NAME") {
		t.Errorf("fetch --from without NAME = %v, want a refusal", err)
	}
	if _, err := run("fetch", "yoke", "--upstream", remote); err == nil || !strings.Contains(err.Error(), "--from") {
		t.Errorf("fetch --upstream without --from = %v, want a refusal", err)
	}
	out, err := run("fetch", "viacli", "--from", seed)
	if err != nil || !strings.Contains(out, "fetched viacli at") {
		t.Errorf("fetch viacli --from = %q, %v", out, err)
	}
	if !src.IsPrivate(home, "viacli") {
		t.Error("IsPrivate(viacli) = false, want true")
	}
}

// An unreadable declaration store must not turn a private tree public.
func TestIsPrivateFailsClosed(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "src", "upstreams.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !src.IsPrivate(home, "myapp") {
		t.Error("IsPrivate(myapp) = false with an unreadable store, want true")
	}
	if src.IsPrivate(home, "yoke") {
		t.Error("IsPrivate(yoke) = true, want false for an OSS sibling")
	}
}

// A promotion upstream configured for a shaped app is not a declaration,
// and setting a tier on a declared repo keeps it private.
func TestPrivateMarkAndPromotionTiers(t *testing.T) {
	home := t.TempDir()
	remote, _ := privateRemote(t)
	seed := seedCheckout(t, remote)
	if err := src.SetPromotionTier(home, "hello-world", "upstream", filepath.Join(home, "up.git")); err != nil {
		t.Fatal(err)
	}
	if src.IsPrivate(home, "hello-world") {
		t.Error("IsPrivate(hello-world) = true for a plain promotion upstream")
	}
	if _, err := src.FetchFrom(home, "hello-world", seed, ""); err == nil || !strings.Contains(err.Error(), "promotion upstream") {
		t.Errorf("FetchFrom over a configured app = %v, want a refusal", err)
	}
	if _, err := src.FetchFrom(home, "mine", seed, ""); err != nil {
		t.Fatal(err)
	}
	if err := src.SetPromotionTier(home, "mine", "org", filepath.Join(home, "org.git")); err != nil {
		t.Fatal(err)
	}
	if !src.IsPrivate(home, "mine") {
		t.Error("setting a tier dropped the private mark")
	}
	if up, err := src.PromotionUpstream(home, "mine"); err != nil || up != remote {
		t.Errorf("upstream after tier set = %q, %v; want %s", up, err, remote)
	}
}
