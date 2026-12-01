package skills

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func writePushSkill(t *testing.T, root, name, extra string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "---\nname: " + name + "\ndescription: test skill\n---\n# " + name + "\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if extra != "" {
		if err := os.WriteFile(filepath.Join(dir, extra), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestSkillPushPrivateByDefault(t *testing.T) {
	var mu sync.Mutex
	got := map[string]map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || !strings.HasPrefix(r.URL.Path, "/api/v1/skills/") || r.Header.Get("Authorization") != "Bearer w-token" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var body map[string]string
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		mu.Lock()
		got[strings.TrimPrefix(r.URL.Path, "/api/v1/skills/")] = body
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	root := t.TempDir()
	a, b := writePushSkill(t, root, "cloudbox-release", ""), writePushSkill(t, root, "satellite-ops", "")
	cmd := newPushCmd()
	var out strings.Builder
	cmd.SetOut(&out)
	cmd.SetArgs([]string{a, b, "--url", srv.URL, "--token", "w-token"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["cloudbox-release"]["mode"] != "private" || got["cloudbox-release"]["status"] != "active" || !strings.Contains(got["satellite-ops"]["content"], "name: satellite-ops") {
		t.Fatalf("server saw %v", got)
	}
	if !strings.Contains(out.String(), "pushed 2 (private)") {
		t.Fatalf("out %q", out.String())
	}
}

func TestSkillPushRefusesMultiFileAndDryRunCallsNothing(t *testing.T) {
	root := t.TempDir()
	cmd := newPushCmd()
	cmd.SetOut(io.Discard)
	cmd.SetArgs([]string{writePushSkill(t, root, "multi", "reference.md"), "--url", "http://127.0.0.1:1", "--token", "x"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "single-file") {
		t.Fatalf("multi-file pushed: %v", err)
	}
	cmd = newPushCmd()
	var out strings.Builder
	cmd.SetOut(&out)
	cmd.SetArgs([]string{writePushSkill(t, root, "ok", ""), "--dry-run"})
	if err := cmd.Execute(); err != nil || !strings.Contains(out.String(), "dry-run: would push 1 (private): ok") {
		t.Fatalf("dry-run: %v %q", err, out.String())
	}
}

func TestSkillPushSkillScript(t *testing.T) {
	var got map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		if r.URL.Path != "/api/v1/skills/cloudbox-release" {
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	dir := filepath.Join(t.TempDir(), "cloudbox-release")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/usr/bin/env -S bashy --bashsharp\n# release\n\n~~~skill as guide\n---\nname: cloudbox-release\ndescription: release\n---\n# guide\n~~~\n\necho step \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "cloudbox-release.bsh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cloudbox_release_test.go"), []byte("package x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := newPushCmd()
	cmd.SetOut(io.Discard)
	cmd.SetArgs([]string{dir, "--url", srv.URL, "--token", "w"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if got["content"] != script || got["mode"] != "private" {
		t.Fatalf("server saw %v", got)
	}
	cmd = newPushCmd()
	cmd.SetOut(io.Discard)
	bad := filepath.Join(t.TempDir(), "plain.bsh")
	_ = os.WriteFile(bad, []byte("echo no guide\n"), 0o644)
	cmd.SetArgs([]string{bad, "--dry-run"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "skill as guide") {
		t.Fatalf("script without a guide accepted: %v", err)
	}
}
