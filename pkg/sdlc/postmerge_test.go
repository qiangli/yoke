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

func postMergeTestConfig() Config {
	cfg := DefaultConfig()
	cfg.Gates = map[string][]string{"low": {"check-a", "check-b"}}
	return cfg
}

func postMergeTestPR() PullRequest {
	return PullRequest{Repo: "acme/app", Number: 7, Title: "add widget", Author: "octo", AuthorAgent: "muse-wonder", BaseBranch: "main", RiskClass: "low"}
}

// Acceptance: a merged PR that breaks a gate is reverted with a revert
// commit and reopened with evidence.
func TestPostMergeCheck_RevertsAndReopensWithEvidence(t *testing.T) {
	reqs := fakeMergeGitHub(t, false)
	var notified string
	res, err := PostMergeCheck(context.Background(), postMergeTestConfig(), postMergeTestPR(), "mergesha", "low", PostMergeOptions{
		Token:    "tok",
		PreMerge: []GateResult{{Command: "check-a", Status: "ok"}, {Command: "check-b", Status: "ok"}},
		RunGate: func(dir, command string) GateResult {
			if command == "check-b" {
				return GateResult{Command: command, Status: "failed", Output: "boom: widget broken"}
			}
			return GateResult{Command: command, Status: "ok"}
		},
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
	if comment == nil || !strings.Contains(comment.body["body"].(string), "check-b") || !strings.Contains(comment.body["body"].(string), "boom: widget broken") {
		t.Fatalf("evidence comment = %+v, want failing gate + output", comment)
	}
}

func TestPostMergeCheck_ReopenFallbackOpensFollowUp(t *testing.T) {
	reqs := fakeMergeGitHub(t, true)
	res, err := PostMergeCheck(context.Background(), postMergeTestConfig(), postMergeTestPR(), "mergesha", "low", PostMergeOptions{
		Token: "tok",
		RunGate: func(dir, command string) GateResult {
			return GateResult{Command: command, Status: "failed", Output: "boom"}
		},
	})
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
	res, err := PostMergeCheck(context.Background(), postMergeTestConfig(), postMergeTestPR(), "mergesha", "low", PostMergeOptions{
		Token: "tok",
		RunGate: func(dir, command string) GateResult {
			return GateResult{Command: command, Status: "ok"}
		},
	})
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
	res, err := PostMergeCheck(context.Background(), postMergeTestConfig(), postMergeTestPR(), "mergesha", "low", PostMergeOptions{
		Token:    "tok",
		PreMerge: []GateResult{{Command: "check-a", Status: "failed"}, {Command: "check-b", Status: "ok"}},
		RunGate: func(dir, command string) GateResult {
			return GateResult{Command: command, Status: "failed", Output: "same failure as pre-merge"}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// check-a was already red pre-merge (not attributed); check-b is new.
	if res.Status != "reverted" || len(res.Regressions) != 1 || res.Regressions[0].Command != "check-b" {
		t.Fatalf("result = %+v, want only check-b attributed", res)
	}
}

func TestPostMergeCheck_AllRedsPreExistingStaysMerged(t *testing.T) {
	reqs := fakeMergeGitHub(t, false)
	pre := []GateResult{{Command: "check-a", Status: "failed"}, {Command: "check-b", Status: "failed"}}
	res, err := PostMergeCheck(context.Background(), postMergeTestConfig(), postMergeTestPR(), "mergesha", "low", PostMergeOptions{
		Token:    "tok",
		PreMerge: pre,
		RunGate: func(dir, command string) GateResult {
			return GateResult{Command: command, Status: "failed", Output: "known"}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "ok" || pmFind(*reqs, http.MethodPost, "/repos/acme/app/git/commits") != nil {
		t.Fatalf("result = %+v, want ok and no revert for pre-existing reds", res)
	}
}

func TestPostMergeCheck_MissingGatesErrorNamesFix(t *testing.T) {
	cfg := DefaultConfig() // no gates configured
	_, err := PostMergeCheck(context.Background(), cfg, postMergeTestPR(), "mergesha", "low", PostMergeOptions{Token: "tok"})
	if err == nil || !strings.Contains(err.Error(), "gates") || !strings.Contains(err.Error(), "bashy sdlc doctor") {
		t.Fatalf("err = %v, want missing-gates error naming the fix command", err)
	}
}

// Acceptance: with the kill switch set, a green PR is evaluated but not
// merged and the report says why.
func TestEvaluateMerge_KillSwitchHoldsGreenPR(t *testing.T) {
	cfg := postMergeTestConfig()
	cfg.Merge.PauseAutoMerge = true
	green := []GateResult{{Command: "check-a", Status: "ok"}, {Command: "check-b", Status: "ok"}}
	dec := EvaluateMerge(cfg, postMergeTestPR(), green)
	if dec.Action != "held" {
		t.Fatalf("decision = %+v, want held under kill switch", dec)
	}
	if !strings.Contains(dec.Reason, PauseAutoMergeSetting) || !strings.Contains(dec.Reason, "bashy sdlc doctor") {
		t.Fatalf("held reason = %q, want switch name + how to clear it", dec.Reason)
	}
	if len(dec.Gates) != 2 {
		t.Fatalf("decision must record the evaluated gates, got %+v", dec)
	}

	cfg.Merge.PauseAutoMerge = false
	if dec := EvaluateMerge(cfg, postMergeTestPR(), green); dec.Action != "merge" {
		t.Fatalf("decision = %+v, want merge when switch is clear and gates green", dec)
	}
	red := []GateResult{{Command: "check-a", Status: "failed", Output: "boom"}}
	if dec := EvaluateMerge(cfg, postMergeTestPR(), red); dec.Action != "blocked" {
		t.Fatalf("decision = %+v, want blocked on red gate", dec)
	}
}

func TestKillSwitchDefaultsOffAndConfigParses(t *testing.T) {
	cfg, err := LoadConfig(writeTempConfig(t, "conductor:\n  agent: codex\nintake:\n  provider: local\ndeployment:\n  staging: {name: staging}\n  production: {name: production}\nmerge:\n  pause_auto_merge: true\ngates:\n  low: [\"go vet ./...\"]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.AutoMergePaused() {
		t.Fatal("merge.pause_auto_merge: true must pause auto-merge")
	}
	cmds, err := cfg.GatesFor("low")
	if err != nil || len(cmds) != 1 || cmds[0] != "go vet ./..." {
		t.Fatalf("GatesFor(low) = %v, %v", cmds, err)
	}
	if DefaultConfig().AutoMergePaused() {
		t.Fatal("kill switch must default off")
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
