package standing

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/feed"
)

func TestBenchmarkReaderRerunsCardTask(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	bench := filepath.Join("..", "..", "..", "agent-bench")
	task := "l1/arithmetic"
	answer, err := os.ReadFile(filepath.Join(bench, "packs", task, "reference", "ANSWER.txt"))
	if os.IsNotExist(err) {
		// Standalone yoke checkout, without the sibling task pack.
		bench = t.TempDir()
		answer = []byte("42")
		for path, data := range map[string]string{
			"packs/l1/arithmetic/fixture/TASK.md": "Compute 6 times 7.",
			"packs/l1/grader/answers.json":        "{}",
			"packs/l1/grader/grade.py": `import json
ok = open("ANSWER.txt").read() == "42"
print(json.dumps({"points": 2 if ok else 0, "fail": not ok}))`,
		} {
			file := filepath.Join(bench, path)
			if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
		}
	} else if err != nil {
		t.Fatal(err)
	} else {
		t.Log("using sibling agent-bench L1 grader")
	}
	profile := filepath.Join(t.TempDir(), "profile.json")
	const view = `{"profile":{"id":"author","card":{"agents":[{"name":"agent:desk",
	"skills":[{"sentence":"bashy help","benchmark":"l1/average"},{"sentence":"bashy help","benchmark":"l1/arithmetic"}],
	"terms":{"autonomous":"read","approval":"write","response":"hourly"}}]}}}`
	if err := os.WriteFile(profile, []byte(view), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(task string, stdin []byte) ([]byte, error) {
		cmd := BenchmarkCommand()
		args := []string{profile, task, "--bench", bench, "--reader", "third", "--seat", "agent:desk"}
		if stdin != nil {
			args = append(args, "--grade", "--vendor", "fixture", "--model", "v1")
		}
		var out bytes.Buffer
		cmd.SetArgs(args)
		cmd.SetIn(bytes.NewReader(stdin))
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		err := cmd.Execute()
		return out.Bytes(), err
	}
	for _, bad := range []string{"l1/../grader", "l1/not-offered", ""} {
		if _, err := run(bad, nil); err == nil {
			t.Fatalf("accepted unselected task %q", bad)
		}
	}
	key, err := feed.LoadOrCreateKey(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var records []Record
	for _, response := range [][]byte{answer, answer, []byte("$(exit 1)")} {
		prompt, err := run(task, nil)
		var challenge struct{ Artifact, Prompt string }
		if err != nil || json.Unmarshal(prompt, &challenge) != nil || challenge.Prompt == "" || !strings.HasPrefix(challenge.Artifact, task+"@sha256:") {
			t.Fatalf("invalid challenge: %v", err)
		}
		raw, err := run(task, response)
		var r Record
		if err != nil || json.Unmarshal(raw, &r) != nil || r.Work.Artifact != challenge.Artifact || r.Work.Peer != "third" || r.Work.Vendor != "fixture" || r.Work.Model != "v1" {
			t.Fatalf("invalid measurement: %v", err)
		}
		if err := r.Sign("author", key); err != nil {
			t.Fatal(err)
		}
		if err := r.Verify(); err != nil {
			t.Fatal(err)
		}
		records = append(records, r)
	}
	a, b, c := records[0].Work, records[1].Work, records[2].Work
	if a.ID == b.ID || a.Artifact != b.Artifact || a.Score != 2 || b.Score != a.Score || c.Score != 0 {
		t.Fatalf("noncomparable runs: %+v %+v %+v", a, b, c)
	}
}
