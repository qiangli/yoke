package src_test

import (
	"runtime"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/src"
)

func TestUpdatePRHead(t *testing.T) {
	open := func(t *testing.T) (string, src.PR) {
		t.Helper()
		home := t.TempDir()
		t.Setenv("BASHY_AGENT", "original-author")
		_, seed := seedFixture(t, home)
		fetchAt(t, home, seed)
		reviewWaiver(t, home)
		pr := openSkillPR(t, home, "topic", "Improve skill", "echo initial")
		if pr.TestResult != "pass" {
			t.Fatalf("initial test: %+v", pr)
		}
		t.Setenv("BASHY_AGENT", "reworker")
		return home, pr
	}
	checkRefusal := func(t *testing.T, home string, pr src.PR, state string) {
		t.Helper()
		_, err := src.UpdatePRHead(home, pr.ID, pr.HeadSHA, "")
		if err == nil || !strings.Contains(err.Error(), state) || strings.Contains(err.Error(), "--apply") ||
			!strings.Contains(err.Error(), "bashy shape wish src/yoke REQUEST") || !strings.Contains(err.Error(), "bashy shape status src/yoke") {
			t.Fatalf("unexpected refusal for %s PR: %v", state, err)
		}
	}
	t.Run("closed", func(t *testing.T) {
		home, pr := open(t)
		if _, err := src.ClosePR(home, pr.ID); err != nil {
			t.Fatal(err)
		}
		checkRefusal(t, home, pr, src.PRStateClosed)
	})
	t.Run("rework and merge", func(t *testing.T) {
		home, pr := open(t)
		dir := destOf(home)
		cmd := "cat result && grep -q fixed result"
		if runtime.GOOS == "windows" {
			cmd = "type result && findstr fixed result >nul"
		}
		for _, step := range []struct{ body, command, want string }{
			{"broken", cmd, "fail"},
			{"fixed", "  ", "pass"},
		} {
			writeWork(t, dir, "result", step.body+"\n")
			sha := commitWork(t, dir, step.body)
			if _, err := src.UpdatePRHead(home, pr.ID, pr.HeadSHA, ""); err == nil {
				t.Fatal("accepted a stale branch tip")
			}
			got, err := src.UpdatePRHead(home, pr.ID, sha, step.command)
			if err != nil {
				t.Fatal(err)
			}
			if got.ID != pr.ID || got.Title != pr.Title || got.Author != pr.Author || got.AuthorVendor != pr.AuthorVendor ||
				got.Repo != pr.Repo || got.Base != pr.Base || got.Head != pr.Head || got.CreatedAt != pr.CreatedAt || got.State != pr.State {
				t.Fatalf("metadata changed: %+v -> %+v", pr, got)
			}
			if got.HeadSHA != sha || got.TestCmd != cmd || got.TestResult != step.want || strings.TrimSpace(got.TestOutput) != step.body {
				t.Fatalf("want %s at %s, got %+v", step.want, sha, got)
			}
			_, err = src.MergePR(home, pr.ID)
			if step.want == "fail" {
				if err == nil || !strings.Contains(err.Error(), "recorded test failed") {
					t.Fatalf("expected failed test to block merge, got %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		}
		checkRefusal(t, home, pr, src.PRStateMerged)
	})
}
