package sdlc

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

type pmReq struct {
	method string
	path   string
	body   map[string]any
}

// fakeMergeGitHub is an httptest fake of the GitHub endpoints the post-merge
// safety net uses. failReopen makes PATCH /pulls/{n} refuse, exercising the
// follow-up-issue path for merged PRs that cannot be reopened.
func fakeMergeGitHub(t *testing.T, failReopen bool) *[]pmReq {
	t.Helper()
	var reqs []pmReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cr := pmReq{method: r.Method, path: r.URL.Path}
		if b, _ := io.ReadAll(r.Body); len(b) > 0 {
			_ = json.Unmarshal(b, &cr.body)
		}
		reqs = append(reqs, cr)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/git/commits/mergesha":
			_, _ = w.Write([]byte(`{"sha":"mergesha","tree":{"sha":"tree-merged"},"parents":[{"sha":"parentsha"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/git/commits/parentsha":
			_, _ = w.Write([]byte(`{"sha":"parentsha","tree":{"sha":"tree-parent"},"parents":[]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/git/ref/heads/main":
			_, _ = w.Write([]byte(`{"ref":"refs/heads/main","object":{"sha":"mergesha"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/app/git/commits":
			_, _ = w.Write([]byte(`{"sha":"revertsha"}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/acme/app/git/refs/heads/main":
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/acme/app/pulls/7":
			if failReopen {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"message":"Cannot reopen a merged pull request"}`))
				return
			}
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/app/issues/7/comments":
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/app/issues/7/labels":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/app/issues":
			_, _ = w.Write([]byte(`{"number":99,"html_url":"https://example.invalid/acme/app/issues/99"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"unexpected fake route"}`))
		}
	}))
	t.Cleanup(srv.Close)
	old := githubAPIBase
	githubAPIBase = srv.URL
	t.Cleanup(func() { githubAPIBase = old })
	return &reqs
}

func pmFind(reqs []pmReq, method, path string) *pmReq {
	for i := range reqs {
		if reqs[i].method == method && reqs[i].path == path {
			return &reqs[i]
		}
	}
	return nil
}

// postMergeTestConfig has one class whose gates are check-a and check-b:
// the same pull_requests: schema the PR lane reads pre-merge.
func postMergeTestConfig() Config {
	cfg := DefaultConfig()
	cfg.PullRequests = PRConfig{
		Sandbox: PRSandbox{Image: "example.invalid/sandbox:test"},
		Classes: []PRClass{{Name: "low", Paths: []string{"examples/*/**"}, Gates: []PRGate{
			{Name: "check-a", Run: "check-a"},
			{Name: "check-b", Run: "check-b"},
		}}},
	}
	return cfg
}

func postMergeTestPR() PullRequest {
	return PullRequest{Repo: "acme/app", Number: 7, Author: "octo", AuthorAgent: "muse-wonder", BaseBranch: "main", RiskClass: "low",
		Files: []string{"examples/widget/main.go"}, Apps: []string{"examples/widget"}}
}

func pmGate(run, status string) PRGateResult {
	return PRGateResult{Name: run, Run: run, Status: status}
}

// Acceptance: a merged PR that breaks a gate is reverted with a revert
// commit and reopened with evidence. The gates are the class's gates, run in
// the sandbox on the merge commit.
func TestPostMergeCheck_RevertsAndReopensWithEvidence(t *testing.T) {
	reqs := fakeMergeGitHub(t, false)
	calls := fakeGates(t, map[string]int{"check-b": 1})
	var notified string
	res, err := PostMergeCheck(context.Background(), postMergeTestConfig(), postMergeTestPR(), "mergesha", "low", PostMergeOptions{
		Token:    "tok",
		PreMerge: []PRGateResult{pmGate("check-a", gatePass), pmGate("check-b", gatePass)},
		Notify: func(ctx context.Context, pr PullRequest, evidence string) error {
			notified = pr.AuthorAgent
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "reverted" || res.RevertCommit != "revertsha" || !res.Reopened {
		t.Fatalf("result = %+v, want reverted/revertsha/reopened", res)
	}
	if notified != "muse-wonder" {
		t.Fatalf("author agent notified = %q, want muse-wonder", notified)
	}
	if len(*calls) != 2 {
		t.Fatalf("want both class gates run post-merge, got %d", len(*calls))
	}
	for _, c := range *calls {
		if c.spec.EnvSet["SDLC_PR_HEAD"] != "mergesha" || c.spec.EnvSet["SDLC_PR_APPS"] != "examples/widget" || !strings.Contains(strings.Join(c.argv, " "), "--network=none") {
			t.Fatalf("post-merge gate must run sandboxed on the merge commit: env=%v argv=%v", c.spec.EnvSet, c.argv)
		}
	}
	create := pmFind(*reqs, http.MethodPost, "/repos/acme/app/git/commits")
	if create == nil || create.body["tree"] != "tree-parent" {
		t.Fatalf("revert commit create = %+v, want tree of merge parent", create)
	}
	parents, _ := create.body["parents"].([]any)
	if len(parents) != 1 || parents[0] != "mergesha" {
		t.Fatalf("revert commit parents = %v, want [mergesha]", create.body["parents"])
	}
	ref := pmFind(*reqs, http.MethodPatch, "/repos/acme/app/git/refs/heads/main")
	if ref == nil || ref.body["sha"] != "revertsha" || ref.body["force"] != false {
		t.Fatalf("ref update = %+v, want non-force update to revertsha", ref)
	}
	if pmFind(*reqs, http.MethodPatch, "/repos/acme/app/pulls/7") == nil {
		t.Fatal("expected PR reopen PATCH")
	}
	comment := pmFind(*reqs, http.MethodPost, "/repos/acme/app/issues/7/comments")
	if comment == nil || !strings.Contains(comment.body["body"].(string), "check-b") || !strings.Contains(comment.body["body"].(string), "check-b failed") {
		t.Fatalf("evidence comment = %+v, want failing gate + output", comment)
	}
}

func TestPostMergeCheck_ReopenFallbackOpensFollowUp(t *testing.T) {
	reqs := fakeMergeGitHub(t, true)
	fakeGates(t, map[string]int{"check-a": 1, "check-b": 1})
	res, err := PostMergeCheck(context.Background(), postMergeTestConfig(), postMergeTestPR(), "mergesha", "low", PostMergeOptions{Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "reverted" || res.Reopened || !strings.Contains(res.FollowUpURL, "/issues/99") {
		t.Fatalf("result = %+v, want reverted with follow-up issue", res)
	}
	if pmFind(*reqs, http.MethodPost, "/repos/acme/app/issues") == nil {
		t.Fatal("expected follow-up issue POST")
	}
}

func TestPostMergeCheck_GreenStaysMerged(t *testing.T) {
	reqs := fakeMergeGitHub(t, false)
	fakeGates(t, nil)
	res, err := PostMergeCheck(context.Background(), postMergeTestConfig(), postMergeTestPR(), "mergesha", "low", PostMergeOptions{Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "ok" || res.RevertCommit != "" {
		t.Fatalf("result = %+v, want ok with no revert", res)
	}
	if pmFind(*reqs, http.MethodPost, "/repos/acme/app/git/commits") != nil {
		t.Fatal("green post-merge gates must not create a revert commit")
	}
}

func TestPostMergeCheck_PreExistingRedNotAttributed(t *testing.T) {
	fakeMergeGitHub(t, false)
	fakeGates(t, map[string]int{"check-a": 1, "check-b": 1})
	res, err := PostMergeCheck(context.Background(), postMergeTestConfig(), postMergeTestPR(), "mergesha", "low", PostMergeOptions{
		Token:    "tok",
		PreMerge: []PRGateResult{pmGate("check-a", gateFail), pmGate("check-b", gatePass)},
	})
	if err != nil {
		t.Fatal(err)
	}
	// check-a was already red pre-merge (not attributed); check-b is new.
	// Post-merge runs every gate, so the red check-a does not hide check-b.
	if res.Status != "reverted" || len(res.Regressions) != 1 || res.Regressions[0].Run != "check-b" {
		t.Fatalf("result = %+v, want only check-b attributed", res)
	}
}

func TestPostMergeCheck_AllRedsPreExistingStaysMerged(t *testing.T) {
	reqs := fakeMergeGitHub(t, false)
	fakeGates(t, map[string]int{"check-a": 1, "check-b": 1})
	res, err := PostMergeCheck(context.Background(), postMergeTestConfig(), postMergeTestPR(), "mergesha", "low", PostMergeOptions{
		Token:    "tok",
		PreMerge: []PRGateResult{pmGate("check-a", gateFail), pmGate("check-b", gateFail)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "ok" || pmFind(*reqs, http.MethodPost, "/repos/acme/app/git/commits") != nil {
		t.Fatalf("result = %+v, want ok and no revert for pre-existing reds", res)
	}
}

func TestPostMergeCheck_MissingGatesErrorNamesFix(t *testing.T) {
	fakeGates(t, nil)
	cfg := DefaultConfig()
	cfg.PullRequests.Classes = []PRClass{{Name: "low"}} // a class with no gates
	_, err := PostMergeCheck(context.Background(), cfg, postMergeTestPR(), "mergesha", "low", PostMergeOptions{Token: "tok"})
	if err == nil || !strings.Contains(err.Error(), "gates") || !strings.Contains(err.Error(), "bashy sdlc doctor") {
		t.Fatalf("err = %v, want missing-gates error naming the fix command", err)
	}
}

func TestKillSwitchDefaultsOffAndConfigParses(t *testing.T) {
	cfg, err := LoadConfig(writeTempConfig(t, "conductor:\n  agent: codex\nintake:\n  provider: local\ndeployment:\n  staging: {name: staging}\n  production: {name: production}\nmerge:\n  pause_auto_merge: true\npull_requests:\n  classes:\n    - name: low\n      gates: [{name: vet, run: \"go vet ./...\"}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.AutoMergePaused() || !strings.Contains(KillSwitchNote(cfg), PauseAutoMergeSetting) {
		t.Fatal("merge.pause_auto_merge: true must pause auto-merge and name the switch")
	}
	gates, err := cfg.PullRequests.GatesFor("low")
	if err != nil || len(gates) != 1 || gates[0].Run != "go vet ./..." {
		t.Fatalf("GatesFor(low) = %v, %v", gates, err)
	}
	if DefaultConfig().AutoMergePaused() || KillSwitchNote(DefaultConfig()) != "" {
		t.Fatal("kill switch must default off")
	}
	// The retired top-level gates: map fails loudly instead of being ignored.
	_, err = LoadConfig(writeTempConfig(t, "conductor:\n  agent: codex\nintake:\n  provider: local\ndeployment:\n  staging: {name: staging}\n  production: {name: production}\ngates:\n  low: [\"go vet ./...\"]\n"))
	if err == nil || !strings.Contains(err.Error(), "pull_requests.classes") || !strings.Contains(err.Error(), "bashy sdlc doctor") {
		t.Fatalf("top-level gates: must be rejected with the fix, got %v", err)
	}
}

func writeTempConfig(t *testing.T, content string) string {
	t.Helper()
	path := t.TempDir() + "/sdlc.yaml"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}
