package shape

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	ygit "github.com/qiangli/yoke/git"
	"github.com/qiangli/yoke/pkg/src"
)

func forkFixtureRepo(t *testing.T, dir string, bare bool) *gogit.Repository {
	t.Helper()
	repo, err := gogit.PlainInit(dir, bare)
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

func commitForkFixture(t *testing.T, repo *gogit.Repository, msg string, files map[string]string) plumbing.Hash {
	t.Helper()
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		loc := filepath.Join(wt.Filesystem.Root(), filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(loc), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(loc, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := wt.Add(name); err != nil {
			t.Fatal(err)
		}
	}
	sig := &object.Signature{Name: "Fixture Developer", Email: "fixture@example.invalid", When: time.Now()}
	commit, err := wt.Commit(msg, &gogit.CommitOptions{Author: sig, Committer: sig})
	if err != nil {
		t.Fatal(err)
	}
	return commit
}

func TestForkPromotionReviewedStarter(t *testing.T) {
	ctx := context.Background()
	t.Setenv("GH_TOKEN", "fixture-token")
	home := t.TempDir()
	targetDir := filepath.Join(t.TempDir(), "target.git")
	targetWork := forkFixtureRepo(t, t.TempDir(), false)
	original := "title: Club\n\nsection one\n\nsection two\n"
	origin := commitForkFixture(t, targetWork, "target base", map[string]string{"examples/club/club.bsh": original})
	targetHead := commitForkFixture(t, targetWork, "new upstream change", map[string]string{
		"examples/club/club.bsh": "title: Club\n\nsection one\n\nsection two upstream\n",
	})
	target := forkFixtureRepo(t, targetDir, true)
	forkDir := filepath.Join(t.TempDir(), "contributor", "bashy.git")
	fork := forkFixtureRepo(t, forkDir, true)
	head, err := targetWork.Head()
	if err != nil {
		t.Fatal(err)
	}
	if err := pushBranch(ctx, targetWork, targetDir, head.Name().Short()); err != nil {
		t.Fatal(err)
	}
	if err := target.Storer.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, head.Name())); err != nil {
		t.Fatal(err)
	}

	localDir := filepath.Join(src.SrcDir(home), "local", "club")
	local := forkFixtureRepo(t, localDir, false)
	base := commitForkFixture(t, local, fmt.Sprintf("Import club\n\nUpstream-Repo: qiangli/bashy\nUpstream-Path: examples/club\nUpstream-Commit: %s\n", origin),
		map[string]string{"club.bsh": original})
	for _, name := range []string{"pristine", "local"} {
		if err := local.Storer.SetReference(plumbing.NewHashReference(plumbing.NewBranchReferenceName(name), base)); err != nil {
			t.Fatal(err)
		}
	}
	for k, v := range map[string]string{"user.name": "Fixture Developer", "user.email": "fixture@example.invalid"} {
		if _, err := ygit.ConfigSet(localDir, k, v, false, false); err != nil {
			t.Fatal(err)
		}
	}
	wt, err := local.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if err := wt.Checkout(&gogit.CheckoutOptions{Branch: plumbing.NewBranchReferenceName("change"), Create: true}); err != nil {
		t.Fatal(err)
	}
	commitForkFixture(t, local, "shape club", map[string]string{"club.bsh": "title: Club\n\nsection one shaped\n\nsection two\n"})
	pr, err := src.OpenPR(home, "club", "change", "Shape club", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.WriteApproval(home, src.ApprovalRecord{Repo: "club", Paths: []string{""}, Approver: "reviewer", Reason: "fixture review"}); err != nil {
		t.Fatal(err)
	}

	svc := Service{App: App{Name: "club", SourceDir: localDir}, Options: Options{Home: home}}
	if _, err := svc.Push(ctx, "fork", pr.ID, false); err == nil || !strings.Contains(err.Error(), "bashy src pr merge") {
		t.Fatalf("open PR push returned %v", err)
	}
	pr, err = src.MergePR(home, pr.ID)
	if err != nil {
		t.Fatal(err)
	}
	if patch, err := src.ExportPatch(home, pr.ID); err != nil || !strings.Contains(patch, "+section one shaped") {
		t.Fatalf("merged PR export = %q, %v", patch, err)
	}
	if list, err := svc.Outgoing(ctx, "fork"); err != nil || len(list) != 1 || list[0].ID != pr.ID {
		t.Fatalf("fork outgoing = %+v, %v", list, err)
	}
	privateData := filepath.Join(localDir, "data", "members.json")
	if err := os.MkdirAll(filepath.Dir(privateData), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(privateData, []byte("local-only fixture"), 0600); err != nil {
		t.Fatal(err)
	}

	const prURL = "https://github.example.invalid/owner/bashy/pull/42"
	var posted map[string]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-token" {
			t.Error("missing fixture token")
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/repos/qiangli/bashy":
			_ = json.NewEncoder(w).Encode(forkRepository{Name: "qiangli/bashy", Base: head.Name().Short(), Clone: targetDir})
		case r.Method == "GET" && r.URL.Path == "/repos/contributor/bashy":
			_ = json.NewEncoder(w).Encode(forkRepository{Name: "contributor/bashy", Fork: true, Parent: &forkRepository{Name: "qiangli/bashy"}})
		case r.Method == "GET" && r.URL.Path == "/user":
			_ = json.NewEncoder(w).Encode(map[string]string{"login": "QIANGli"})
		case r.Method == "GET" && r.URL.Path == "/repos/qiangli/bashy/pulls":
			if posted == nil {
				_, _ = w.Write([]byte("[]"))
			} else {
				hit := forkPullRequest{URL: prURL}
				hit.Head.Repo.Name = "contributor/bashy"
				_ = json.NewEncoder(w).Encode([]forkPullRequest{hit})
			}
		case r.Method == "POST" && r.URL.Path == "/repos/qiangli/bashy/pulls":
			if err := json.NewDecoder(r.Body).Decode(&posted); err != nil {
				t.Error(err)
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"html_url": prURL})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	svc.Options.forkAPI = server.URL
	if _, err := svc.Push(ctx, "fork", pr.ID, true); err == nil || !strings.Contains(err.Error(), "another account or organization") {
		t.Fatalf("same-account promotion returned %v", err)
	}
	if err := src.SetTier(home, "bashy", "fork", forkDir); err != nil {
		t.Fatal(err)
	}
	var workDir string
	svc.Options.forkGenerate = func(_ context.Context, dir string) error {
		workDir = dir
		if dir == localDir {
			t.Fatal("mirror generation ran in the user's source tree")
		}
		mirror := filepath.Join(dir, "internal/agentos/adapterembed/examples/club/club.bsh")
		if err := os.MkdirAll(filepath.Dir(mirror), 0755); err != nil {
			return err
		}
		data, err := os.ReadFile(filepath.Join(dir, "examples/club/club.bsh"))
		if err != nil {
			return err
		}
		return os.WriteFile(mirror, data, 0644)
	}
	res, err := svc.Push(ctx, "fork", pr.ID, false)
	if err != nil || res.PR != prURL || workDir == "" || res.Scrub == "" {
		t.Fatalf("fork promotion = %+v, %v (mirror generation in %q)", res, err, workDir)
	}
	if _, err := os.Stat(workDir); !os.IsNotExist(err) {
		t.Fatalf("temporary checkout still present: %v", err)
	}
	if posted["head"] != "contributor:"+res.Branch || posted["base"] != head.Name().Short() {
		t.Fatalf("PR payload = %+v", posted)
	}
	ref, err := fork.Reference(plumbing.NewBranchReferenceName(res.Branch), true)
	if err != nil {
		t.Fatal(err)
	}
	commit, err := fork.CommitObject(ref.Hash())
	if err != nil {
		t.Fatal(err)
	}
	if len(commit.ParentHashes) != 1 || commit.ParentHashes[0] != targetHead ||
		!strings.Contains(commit.Message, "Signed-off-by: Fixture Developer <fixture@example.invalid>") {
		t.Fatalf("unexpected proposed commit: %v", commit)
	}
	for _, name := range []string{"examples/club/club.bsh", "internal/agentos/adapterembed/examples/club/club.bsh"} {
		f, err := commit.File(name)
		if err != nil {
			t.Fatal(err)
		}
		got, err := f.Contents()
		if err != nil || !strings.Contains(got, "section one shaped") || !strings.Contains(got, "section two upstream") {
			t.Fatalf("%s = %q, %v", name, got, err)
		}
	}
	if _, err := commit.File("examples/club/data/members.json"); err != object.ErrFileNotFound {
		t.Fatalf("private data present in proposed commit or lookup failed: %v", err)
	}
	if retry, err := svc.Push(ctx, "fork", pr.ID, false); err != nil || retry.PR != res.PR {
		t.Fatalf("retry = %+v, %v", retry, err)
	}
	if remotes, err := local.Remotes(); err != nil || len(remotes) != 0 {
		t.Fatalf("source remotes = %v, %v", remotes, err)
	}

	if err := os.WriteFile(filepath.Join(src.SrcDir(home), "upstreams.json"), []byte(`{"club":{"private":"true","upstream":"fixture"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Push(ctx, "fork", pr.ID, true); err == nil || !strings.Contains(err.Error(), "private tree") {
		t.Fatalf("private tree promotion returned %v", err)
	}
}

func TestForkRejectsPersonalDataAndUnmappedPaths(t *testing.T) {
	for _, p := range []string{"data/members.json", "private/secrets/token", "views/personal/card.html", ".env.local", "../outside", "foo/../../outside"} {
		if err := validForkPath(p); err == nil {
			t.Errorf("fork accepted %q", p)
		}
	}
}

func TestForkAPIBaseFromEnvironment(t *testing.T) {
	t.Setenv("GITHUB_API_URL", "")
	if api, custom := forkAPIBase(""); api != "https://api.github.com" || custom {
		t.Fatalf("default = %q, %v", api, custom)
	}
	t.Setenv("GITHUB_API_URL", "https://ghe.example.invalid/api/v3/")
	if api, custom := forkAPIBase(""); api != "https://ghe.example.invalid/api/v3" || !custom {
		t.Fatalf("environment = %q, %v", api, custom)
	}
	if api, custom := forkAPIBase("http://127.0.0.1:1"); api != "http://127.0.0.1:1" || !custom {
		t.Fatalf("option = %q, %v", api, custom)
	}
}
