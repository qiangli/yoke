package kb

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUpdateRulePreservesExistingRepoPage(t *testing.T) {
	host := t.TempDir()
	t.Setenv("BASHY_KB_DIR", host)
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	store := OpenRepo(filepath.Join(root, RepoSub))
	key := strings.Repeat("a", 64)
	original := &Page{Slug: "ask-route-example", Type: "rule", RuleKey: key,
		Status: StatusCandidate, Title: "An existing candidate", Body: "yes: owner approval"}
	if err := store.Write(original, "add"); err != nil {
		t.Fatal(err)
	}

	if err := UpdateRule(root, key, func(p *Page, draft bool) (bool, error) {
		if draft || p.ID != original.ID {
			t.Fatalf("update received %+v, draft %v", p, draft)
		}
		p.Status = StatusValidated
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	got, err := FindRule(root, key)
	if err != nil || got == nil || got.ID != original.ID || strings.TrimSpace(got.Body) != original.Body {
		t.Fatalf("validated repo rule = %+v, %v", got, err)
	}
	pages, err := Open(host).List()
	if err != nil || len(pages) != 0 {
		t.Fatalf("host ring contains a duplicate: %v, %v", pages, err)
	}
}
