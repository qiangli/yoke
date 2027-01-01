package weave

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/kb"
)

func TestSprintAcceptOffersKBConfirmOnceWithoutAutoConfirm(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	t.Setenv("BASHY_KB_DIR", filepath.Join(t.TempDir(), "host-kb"))
	t.Setenv("YCODE_DATA_DIR", "")
	t.Setenv(ask.PersonProofEnv, "none")

	repoKB := filepath.Join(f.storyRoot, kb.RepoSub)
	store := kb.OpenRepo(repoKB)
	if err := store.Write(&kb.Page{
		Slug: "sprint-tip", Type: kb.TypeLesson, Title: "Sprint tip",
		Description: "WHEN accepting sprint stories", Status: kb.StatusCandidate, Body: "Check tests.",
	}, "add"); err != nil {
		t.Fatal(err)
	}

	open := addSprintStory(t, f, "story using sprint-tip")
	store.RecordOpen("sprint-tip")

	stdout, stderr, err := f.run(t, "accept", "1", open.ID, "--repo", f.storyRoot, "--no-rating", "-m", "tests pass")
	if err != nil {
		t.Fatalf("sprint accept: %v %s", err, stderr)
	}
	if !strings.Contains(stdout, "sprint-tip") || !strings.Contains(stdout, "bashy kb confirm sprint-tip") {
		t.Fatalf("sprint accept stdout missing kb confirm offer:\n%s", stdout)
	}
	p, err := store.Load("sprint-tip")
	if err != nil {
		t.Fatal(err)
	}
	if kb.Confirmed(p) || p.Status != kb.StatusCandidate {
		t.Fatalf("sprint accept must never auto-confirm: status=%s confirmed=%v", p.Status, kb.Confirmed(p))
	}

	// Second story opening the same unchanged page must NOT be offered again.
	open2 := addSprintStory(t, f, "second story using sprint-tip")
	store.RecordOpen("sprint-tip")
	stdout2, stderr2, err := f.run(t, "accept", "1", open2.ID, "--repo", f.storyRoot, "--no-rating", "-m", "tests pass")
	if err != nil {
		t.Fatalf("sprint accept 2: %v %s", err, stderr2)
	}
	if strings.Contains(stdout2, "sprint-tip") {
		t.Fatalf("sprint accept 2 re-offered unchanged page:\n%s", stdout2)
	}
}
