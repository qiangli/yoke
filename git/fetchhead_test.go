package git

import (
	"context"
	"errors"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
)

// FETCH_HEAD per git-fetch(1): every fetch writes .git/FETCH_HEAD, one
// line per fetched ref, "<oid>\t[not-for-merge]\t<note> of <url>". The
// expected bytes below were captured from git 2.50 on the same shapes
// (TestFetchHeadMatchesHostGit re-checks them against a host git).

func fhExec(t *testing.T, dir string, args ...string) string {
	t.Helper()
	res, err := Exec(context.Background(), dir, args)
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(res.Stdout)
}

func fhRead(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, ".git", "FETCH_HEAD"))
	if err != nil {
		t.Fatalf("FETCH_HEAD: %v", err)
	}
	return string(b)
}

func fhHash(t *testing.T, dir, rev string) string {
	t.Helper()
	r, err := gogit.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	h, err := r.ResolveRevision(plumbing.Revision(rev))
	if err != nil {
		t.Fatalf("resolve %s in %s: %v", rev, dir, err)
	}
	return h.String()
}

// fhFixture: origin with branches <main> and feat plus tag v1, cloned;
// then origin advances <main> and gains tag v3 on the new tip.
func fhFixture(t *testing.T) (origin, clone, mainBranch string) {
	t.Helper()
	origin = filepath.Join(t.TempDir(), "up")
	seedOrigin(t, origin, map[string]string{"a.txt": "a\n"})
	if _, err := TagCreate(TagOptions{RepoPath: origin, Name: "v1"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Branch(BranchOptions{RepoPath: origin, Name: "feat"}); err != nil {
		t.Fatal(err)
	}
	clone = cloneTo(t, origin)
	commitFiles(t, origin, map[string]string{"b.txt": "b\n"}, "second")
	if _, err := TagCreate(TagOptions{RepoPath: origin, Name: "v3"}); err != nil {
		t.Fatal(err)
	}
	mainBranch = strings.TrimPrefix(fhExec(t, origin, "symbolic-ref", "HEAD"), "refs/heads/")
	return origin, clone, mainBranch
}

func TestFetchHeadDefaultAndNoop(t *testing.T) {
	origin, clone, mb := fhFixture(t)
	url := fetchHeadURL(origin)
	tip, feat := fhHash(t, origin, "HEAD"), fhHash(t, origin, "feat")

	fhExec(t, clone, "fetch", "origin")
	want := tip + "\t\tbranch '" + mb + "' of " + url + "\n" +
		feat + "\tnot-for-merge\tbranch 'feat' of " + url + "\n" +
		tip + "\tnot-for-merge\ttag 'v3' of " + url + "\n"
	if got := fhRead(t, clone); got != want {
		t.Errorf("default fetch FETCH_HEAD:\n got %q\nwant %q", got, want)
	}

	// A no-op fetch still (re)writes FETCH_HEAD; tags already present
	// locally are no longer listed.
	os.Remove(filepath.Join(clone, ".git", "FETCH_HEAD"))
	if res, err := Fetch(FetchOptions{RepoPath: clone}); err != nil || res.Message != "Already up to date." {
		t.Fatalf("no-op fetch: %v %+v", err, res)
	}
	want = tip + "\t\tbranch '" + mb + "' of " + url + "\n" +
		feat + "\tnot-for-merge\tbranch 'feat' of " + url + "\n"
	if got := fhRead(t, clone); got != want {
		t.Errorf("no-op fetch FETCH_HEAD:\n got %q\nwant %q", got, want)
	}
	if got := fhExec(t, clone, "rev-parse", "FETCH_HEAD"); got != tip {
		t.Errorf("rev-parse FETCH_HEAD = %q, want %s", got, tip)
	}
}

func TestFetchHeadBranchDoesNotWriteLocalBranch(t *testing.T) {
	origin, clone, _ := fhFixture(t)
	feat := fhHash(t, origin, "feat")
	// The literal shape scripts/verify-local-release-gate.sh relies on.
	fhExec(t, clone, "fetch", "origin", "feat")
	want := feat + "\t\tbranch 'feat' of " + fetchHeadURL(origin) + "\n"
	if got := fhRead(t, clone); got != want {
		t.Errorf("FETCH_HEAD:\n got %q\nwant %q", got, want)
	}
	if got := fhExec(t, clone, "rev-parse", "FETCH_HEAD"); got != feat {
		t.Errorf("rev-parse FETCH_HEAD = %q, want %s", got, feat)
	}
	r, _ := gogit.PlainOpen(clone)
	if _, err := r.Reference(plumbing.NewBranchReferenceName("feat"), false); err == nil {
		t.Error("git fetch origin feat created refs/heads/feat; git only updates FETCH_HEAD and the tracking ref")
	}
	if ref, err := r.Reference(plumbing.NewRemoteReferenceName("origin", "feat"), false); err != nil || ref.Hash().String() != feat {
		t.Errorf("refs/remotes/origin/feat not updated opportunistically: %v", err)
	}
	if _, err := r.Reference(plumbing.NewTagReferenceName("v3"), false); err == nil {
		t.Error("a destination-less refspec must not auto-follow tags")
	}
	iter, _ := r.References()
	_ = iter.ForEach(func(ref *plumbing.Reference) error {
		if strings.HasPrefix(ref.Name().String(), fetchTempNamespace) {
			t.Errorf("leftover temp ref %s", ref.Name())
		}
		return nil
	})
}

func TestFetchHeadRefspecAndPath(t *testing.T) {
	origin, clone, mb := fhFixture(t)
	tip := fhHash(t, origin, "HEAD")

	fhExec(t, clone, "fetch", "origin", mb+":refs/heads/x")
	want := tip + "\t\tbranch '" + mb + "' of " + fetchHeadURL(origin) + "\n"
	if got := fhRead(t, clone); !strings.HasPrefix(got, want) {
		t.Errorf("refspec FETCH_HEAD:\n got %q\nwant prefix %q", got, want)
	}
	if fhHash(t, clone, "refs/heads/x") != tip {
		t.Error("refs/heads/x not written by explicit refspec")
	}

	// A path remote with no refspec fetches its HEAD: the note is just the URL.
	rel, err := filepath.Rel(clone, origin)
	if err != nil {
		t.Fatal(err)
	}
	fhExec(t, clone, "fetch", filepath.ToSlash(rel)+"/")
	if got, want := fhRead(t, clone), tip+"\t\t"+filepath.ToSlash(rel)+"\n"; got != want {
		t.Errorf("path fetch FETCH_HEAD:\n got %q\nwant %q", got, want)
	}

	// Tags and HEAD on the command line, in order, all for-merge.
	v1 := fhHash(t, origin, "refs/tags/v1")
	fhExec(t, clone, "fetch", "origin", "v3", "refs/tags/v1", "HEAD")
	url := fetchHeadURL(origin)
	want = tip + "\t\ttag 'v3' of " + url + "\n" + v1 + "\t\ttag 'v1' of " + url + "\n" + tip + "\t\t" + url + "\n"
	if got := fhRead(t, clone); got != want {
		t.Errorf("tag fetch FETCH_HEAD:\n got %q\nwant %q", got, want)
	}

	if _, err := Fetch(FetchOptions{RepoPath: clone, RefSpecs: []string{"nope"}}); err == nil {
		t.Error("fetching a missing remote ref must fail")
	}
}

func TestFetchHeadAppendAndAll(t *testing.T) {
	origin, clone, _ := fhFixture(t)
	fhExec(t, clone, "fetch", "origin", "feat")
	first := fhRead(t, clone)
	fhExec(t, clone, "fetch", "--append", "origin", "refs/tags/v1")
	got := fhRead(t, clone)
	if !strings.HasPrefix(got, first) || strings.Count(got, "\n") != 2 {
		t.Errorf("--append FETCH_HEAD = %q", got)
	}
	fhExec(t, clone, "fetch", "--all")
	if got := fhRead(t, clone); !strings.Contains(got, "branch 'feat' of "+fetchHeadURL(origin)) {
		t.Errorf("--all FETCH_HEAD = %q", got)
	}
}

// git rev-parse / log / show / merge all read FETCH_HEAD's first line.
func TestFetchHeadResolves(t *testing.T) {
	origin, clone, _ := fhFixture(t)
	tip := fhHash(t, origin, "HEAD")
	// Run from a subdirectory: FETCH_HEAD still lands in the repo's git dir.
	sub := filepath.Join(clone, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	fhExec(t, sub, "fetch", "-q", "origin")
	if got := fhExec(t, clone, "rev-parse", "FETCH_HEAD"); got != tip {
		t.Errorf("rev-parse FETCH_HEAD = %q, want %s", got, tip)
	}
	if got := fhExec(t, clone, "log", "-1", "--format=%H", "FETCH_HEAD"); got != tip {
		t.Errorf("log FETCH_HEAD = %q, want %s", got, tip)
	}
	if got := fhExec(t, clone, "show", "-s", "--format=%H", "FETCH_HEAD"); got != tip {
		t.Errorf("show FETCH_HEAD = %q, want %s", got, tip)
	}
	if _, err := Merge(MergeOptions{RepoPath: clone, Ref: "FETCH_HEAD"}); err != nil {
		t.Fatalf("merge FETCH_HEAD: %v", err)
	}
	if got := fhHash(t, clone, "HEAD"); got != tip {
		t.Errorf("after merge FETCH_HEAD, HEAD = %s, want %s", got, tip)
	}
}

func TestFetchHeadURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://user:tok@example.com/o/r.git": "https://example.com/o/r",
		"https://example.com/o/r.git/":         "https://example.com/o/r",
		"../up/":                               "../up",
		"/srv/x":                               "/srv/x",
	} {
		if got := fetchHeadURL(in); got != want {
			t.Errorf("fetchHeadURL(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestFetchHeadMatchesHostGit fetches the same shapes with a host git and
// natively into two identical clones and compares FETCH_HEAD byte for byte.
func TestFetchHeadMatchesHostGit(t *testing.T) {
	if _, err := osexec.LookPath("git"); err != nil {
		t.Skip("no host git on PATH")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, kv := range [][2]string{{"GIT_AUTHOR_NAME", "t"}, {"GIT_AUTHOR_EMAIL", "t@e"}, {"GIT_COMMITTER_NAME", "t"}, {"GIT_COMMITTER_EMAIL", "t@e"}} {
		t.Setenv(kv[0], kv[1])
	}
	for _, argv := range [][]string{
		{"fetch", "origin"},
		{"fetch", "origin", "feat"},
		{"fetch", "origin", "main:refs/heads/x"},
		{"fetch", "origin", "v2", "refs/tags/v1", "HEAD"},
		{"fetch", "../up"},
	} {
		t.Run(strings.Join(argv, " "), func(t *testing.T) {
			root := t.TempDir()
			up := filepath.Join(root, "up")
			pgit(t, root, "init", "-q", "-b", "main", up)
			pgit(t, up, "commit", "-q", "--allow-empty", "-m", "a")
			pgit(t, up, "tag", "v1")
			pgit(t, up, "tag", "-a", "v2", "-m", "t")
			pgit(t, up, "branch", "feat")
			pgit(t, root, "clone", "-q", "up", "host")
			pgit(t, root, "clone", "-q", "up", "native")
			pgit(t, up, "commit", "-q", "--allow-empty", "-m", "b")
			pgit(t, up, "tag", "v3")
			for _, round := range []string{"fetch", "no-op"} {
				pgit(t, filepath.Join(root, "host"), argv...)
				if _, err := Exec(context.Background(), filepath.Join(root, "native"), argv); err != nil && !errors.Is(err, ErrUnsupported) {
					t.Fatal(err)
				} else if err != nil {
					t.Fatalf("%v declined natively", argv)
				}
				if h, n := fhRead(t, filepath.Join(root, "host")), fhRead(t, filepath.Join(root, "native")); h != n {
					t.Errorf("%s FETCH_HEAD differs\nhost   %q\nnative %q", round, h, n)
				}
			}
		})
	}
}

func TestFetchTagsMatchesHost(t *testing.T) {
	for _, mode := range []string{"default", "explicit", "glob", "mapped", "all", "conflict", "forced", "tag"} {
		t.Run(mode, func(t *testing.T) {
			src := setupTestRepo(t)
			runHostApply(t, src, "tag", "old")
			clone := func() string {
				d := filepath.Join(t.TempDir(), "copy")
				runHostApply(t, src, "clone", "-q", src, d)
				runHostApply(t, d, "tag", "mine")
				runHostApply(t, d, "update-ref", "refs/remotes/origin/stale", "HEAD")
				runHostApply(t, d, "config", "fetch.prune", "true")
				if mode == "mapped" || mode == "forced" {
					runHostApply(t, d, "config", "--add", "remote.origin.fetch", "+refs/tags/*:refs/tags/*")
				}
				return d
			}
			got, want := clone(), clone()
			commitFiles(t, src, map[string]string{"new": "new"}, "advance")
			runHostApply(t, src, "-c", "user.name=T", "-c", "user.email=t@example.org", "tag", "-am", "tag", "new")
			args := []string{"fetch", "--tags"}
			switch mode {
			case "explicit":
				args = append(args, "origin", "master")
			case "glob":
				args = append(args, "origin", "+refs/heads/*:refs/remotes/origin/*")
			case "tag":
				args = append(args, "origin", "refs/tags/new:refs/tags/new")
			case "all":
				other := setupTestRepo(t)
				for _, d := range []string{got, want} {
					runHostApply(t, d, "remote", "add", "backup", other)
					runHostApply(t, d, "fetch", "-q", "backup")
				}
				runHostApply(t, other, "tag", "second")
				args = append(args, "--all")
			case "conflict", "forced":
				runHostApply(t, src, "tag", "-f", "old")
			}
			for range 2 {
				cmd := osexec.Command(realGitBin(t), args...)
				cmd.Dir = want
				out, err := cmd.CombinedOutput()
				if err != nil && (mode != "conflict" || !strings.Contains(string(out), "would clobber existing tag")) {
					t.Fatalf("host fetch: %v %s", err, out)
				}
				res, err := Exec(t.Context(), got, args)
				if err != nil || res.ExitCode != cmd.ProcessState.ExitCode() {
					t.Fatalf("fetch: %+v %v, host %s", res, err, out)
				}
				if a, b := fhRead(t, got), fhRead(t, want); a != b {
					t.Errorf("FETCH_HEAD got %q want %q", a, b)
				}
				compareCleanup(t, got, want)
			}
		})
	}
}

func TestFetchTagsResult(t *testing.T) {
	src, d, _ := fhFixture(t)
	if _, err := Fetch(FetchOptions{RepoPath: d, Tags: true, NoTags: true}); err == nil {
		t.Fatal("accepted incompatible tag options")
	}
	if res, err := Exec(t.Context(), d, []string{"fetch", "--all", "--no-tags", "--tags"}); err != nil || res.ExitCode == 0 {
		t.Fatal(res, err)
	}
	if _, err := os.Stat(filepath.Join(d, ".git", "FETCH_HEAD")); !os.IsNotExist(err) {
		t.Fatalf("unexpected FETCH_HEAD: %v", err)
	}
	for _, want := range []string{"Fetched from origin", "Already up to date.", "Fetched from origin"} {
		res, err := Fetch(FetchOptions{RepoPath: d, Tags: true})
		if err != nil || res.Message != want {
			t.Fatalf("got %+v %v want %q", res, err, want)
		}
		if want == "Already up to date." {
			runHostApply(t, src, "tag", "tag-only")
		}
	}
}
