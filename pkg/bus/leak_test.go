package bus

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/secrets"
)

func TestBoardMasksKnownSecretValueAndReportsOnce(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASHY_MB_DIR", dir)
	const value = "leaktest-value-7f3a9c2e5b1d4860-not-a-real-credential"
	if err := secrets.RegisterHostSecret("LEAKTEST_TOKEN", value); err != nil {
		t.Fatal(err)
	}
	var got []LeakReport
	old := LeakReporter
	t.Cleanup(func() { LeakReporter = old })
	LeakReporter = func(r LeakReport) { got = append(got, r) }

	if _, err := PostMessageSeq(Post{From: "worker", To: "peer", Body: "use " + value + " to deploy"}); err != nil {
		t.Fatal(err)
	}
	stored, err := os.ReadFile(filepath.Join(dir, "posts.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(stored), value) {
		t.Fatal("the secret value was written to the board's file")
	}
	if !strings.Contains(string(stored), "[redacted:LEAKTEST_TOKEN]") {
		t.Fatalf("the stored post does not show what was masked: %s", stored)
	}
	if len(got) != 1 {
		t.Fatalf("leak reports = %d, want 1", len(got))
	}
	r := got[0]
	if r.From != "worker" || r.To != "peer" || r.Surface != "board" || r.PostID == "" || len(r.Names) != 1 || r.Names[0] != "LEAKTEST_TOKEN" {
		t.Fatalf("report = %+v", r)
	}
	for _, field := range append([]string{r.From, r.To, r.PostID, r.Surface}, r.Names...) {
		if strings.Contains(field, value) {
			t.Fatal("the report carries the secret value")
		}
	}

	// Ordinary text, a credential-shaped word and an already masked marker
	// are not rewritten and raise nothing.
	got = nil
	plain := "should I ask-or-decide alone? earlier: [redacted:LEAKTEST_TOKEN]; key sk-or-nothing"
	if _, err := PostMessageSeq(Post{From: "worker", Body: plain}); err != nil {
		t.Fatal(err)
	}
	stored, _ = os.ReadFile(filepath.Join(dir, "posts.jsonl"))
	if !strings.Contains(string(stored), "ask-or-decide alone") || !strings.Contains(string(stored), "sk-or-nothing") {
		t.Fatalf("ordinary text was rewritten: %s", stored)
	}
	if len(got) != 0 {
		t.Fatalf("a post with no secret value raised %d report(s): %+v", len(got), got)
	}
}
