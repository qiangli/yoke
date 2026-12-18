package weave

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWeaveReviewSize(t *testing.T) {
	for _, tc := range []struct {
		name                                       string
		points, lines                              int
		file, body, allow, reason, want, dimension string
	}{
		{"minimal", 1, 1, "main.go", "", "", "", "just enough", ""},
		{"boundary", 1, 15, "main.go", "", "", "", "just enough", ""},
		{"double", 1, 20, "main.go", "", "", "", "a bit much", "one-line"},
		{"reason", 1, 30, "main.go", "", "", "include parsing", "a bit much", ""},
		{"fourfold", 1, 40, "main.go", "", "", "", "spree", "3x"},
		{"dependency", 1, 0, "go.mod", "", "", "", "spree", "new dependency"},
		// Item text is report text from outside; it never allows a module.
		{"named in text", 1, 0, "go.mod", "Use example.org/lib", "", "", "spree", "new dependency"},
		{"allowed", 1, 0, "go.mod", "", "example.org/lib", "", "just enough", ""},
		{"other allowed", 1, 0, "go.mod", "", "example.org/else", "", "spree", "new dependency"},
		{"cap", 80, 500, "main.go", "", "", "", "spree", "400"},
		{"tests", 1, 500, "main_test.go", "", "", "", "just enough", ""},
		{"docs", 1, 500, "README.md", "", "", "", "just enough", ""},
		{"unestimated", 0, 500, "main.go", "", "", "", "not gated: no points", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := weaveTestRepo(t)
			data := strings.Repeat("line\n", tc.lines)
			if tc.file == "go.mod" {
				data = "module example.org/app\nrequire (\nexample.org/lib v1.0.0\n)\n"
			}
			if err := os.WriteFile(filepath.Join(dir, tc.file), []byte(data), 0644); err != nil {
				t.Fatal(err)
			}
			weaveTestGit(t, dir, "add", ".")
			weaveTestGit(t, dir, "commit", "-qm", "fixture")
			var allow []string
			if tc.allow != "" {
				allow = []string{tc.allow}
			}
			r, err := reviewSize(dir, "HEAD^", &weaveItem{Points: tc.points, Title: tc.body, Body: tc.body}, 10, tc.reason, allow)
			if err != nil || r.Verdict != tc.want || !strings.Contains(r.Dimension, tc.dimension) || (tc.dimension == "" && r.Dimension != "") || r.Reason != tc.reason {
				t.Fatalf("%+v %v", r, err)
			}
		})
	}
}

func TestWeaveReviewSizeRecorded(t *testing.T) {
	root, dir := weaveReviewFixture(t, "true", true)
	q, err := loadWeaveQueue(dir)
	if err != nil {
		t.Fatal(err)
	}
	it := q.Items[0]
	it.Points = 1
	if err := saveWeaveQueue(dir, q); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(it.Workspace, "added.go"), []byte(strings.Repeat("line\n", 20)), 0644); err != nil {
		t.Fatal(err)
	}
	weaveTestGit(t, it.Workspace, "add", "added.go")
	weaveTestGit(t, it.Workspace, "commit", "-qm", "extend fix")
	t.Chdir(root)
	for _, reason := range []string{"", "cover both cases"} {
		cmd := newWeaveReviewCmd()
		cmd.SetArgs([]string{"1", "--lines-per-point", "10", "--reason", reason})
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		saved, err := loadWeaveQueue(dir)
		if err != nil {
			t.Fatal(err)
		}
		got := saved.Items[0]
		if got.ReviewBlocking != (reason == "") || got.ReviewSize == nil || got.ReviewSize.Schema != "bashy-size-v1" || got.ReviewSize.Reason != reason || got.ReviewSize.Net != 20 {
			t.Fatalf("blocking %v, size %+v", got.ReviewBlocking, got.ReviewSize)
		}
	}
}
