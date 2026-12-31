package recall

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/kb"
)

func TestRecallCommandDefaultsIsolationAndShadowing(t *testing.T) {
	root := isolateRecallStores(t)
	defaults := filepath.Join(root, "defaults")
	t.Setenv(kb.DefaultsDirEnv, defaults)
	page := &kb.Page{Slug: "team-setup", Form: kb.FormPage, Type: kb.TypeRunbook, Title: "outpost team setup", Description: "outpost team setup", Status: kb.StatusCandidate}
	if err := kb.OpenRepo(defaults).Write(page, "add"); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (Result, string) {
		t.Helper()
		cmd := NewRecallCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		var result Result
		if contains(args, "--json") {
			if err := json.Unmarshal(out.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
		}
		return result, out.String()
	}
	for _, query := range []string{"outpost team setup", "team setup"} {
		result, _ := run(query, "--json")
		if len(result.Hits) != 1 || result.Hits[0].ID != "kb:team-setup" || result.Hits[0].Ring != RingDefaults {
			t.Fatalf("%q: %+v", query, result)
		}
		_, text := run(query)
		if !strings.Contains(text, "kb:team-setup") {
			t.Fatalf("text missing hit: %s", text)
		}
	}
	result, _ := run("outpost", "--json", "--ring", "host")
	if len(result.Hits) != 0 {
		t.Fatalf("ring filter: %+v", result.Hits)
	}
	result, _ = run("outpost", "--json", "--store", filepath.Join(root, "isolated"))
	if len(result.Hits) != 0 {
		t.Fatalf("explicit store leaked defaults: %+v", result.Hits)
	}
	if _, err := os.Stat(os.Getenv("BASHY_KB_DIR")); !os.IsNotExist(err) {
		t.Fatalf("recall created host store: %v", err)
	}
	if err := kb.Open(os.Getenv("BASHY_KB_DIR")).Write(page, "add"); err != nil {
		t.Fatal(err)
	}
	result, _ = run("outpost", "--json")
	if len(result.Hits) != 1 || result.Hits[0].Ring != RingHost {
		t.Fatalf("local shadow: %+v", result.Hits)
	}
}

func contains(args []string, target string) bool {
	for _, arg := range args {
		if arg == target {
			return true
		}
	}
	return false
}
