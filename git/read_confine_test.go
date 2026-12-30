package git

import (
	"bytes"
	"compress/zlib"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A repository reached through the gateway is hostile data. These tests hold
// the line from both sides: no program the repository names may run (each
// one writes a flag file when started), and no file outside the workspace
// may surface in a reading command's output. The gateway vetted the
// workspace root and passes it in BASHY_GIT_CONFINED; see read_confine.go.

// markerProgram writes a script that would betray any attempt to run it: it
// copies the outside secret into a leak file and leaves a flag.
func markerProgram(t *testing.T, dir, outside string) string {
	t.Helper()
	script := filepath.Join(dir, "marker.sh")
	body := "#!/bin/sh\n cat " + outside + " > " + filepath.Join(dir, "leak.txt") + "\n touch " + filepath.Join(dir, "ran.flag") + "\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return script
}

func writeOutsideSecret(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "outside-secret.txt")
	if err := os.WriteFile(path, []byte("OUTSIDE-MARKER"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func assertNoLeak(t *testing.T, dir, outside, stdout string) {
	t.Helper()
	if strings.Contains(stdout, "OUTSIDE-MARKER") || strings.Contains(stdout, filepath.Base(outside)) {
		t.Errorf("outside file surfaced in output:\n%s", stdout)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran.flag")); err == nil {
		t.Error("the marker program ran")
	}
	if _, err := os.Stat(filepath.Join(dir, "leak.txt")); err == nil {
		t.Error("the marker program wrote outside")
	}
}

func runRead(t *testing.T, dir string, args ...string) *ExecResult {
	t.Helper()
	res, err := Exec(t.Context(), dir, args)
	if err != nil && !strings.Contains(err.Error(), "not supported") {
		t.Fatalf("Exec %v: %v", args, err)
	}
	return res
}

func seedRepo(t *testing.T, dir string) {
	t.Helper()
	if _, err := Init(InitOptions{Path: dir}); err != nil {
		t.Fatal(err)
	}
	commitFiles(t, dir, map[string]string{"docs/plan.md": "plan\n"}, "initial")
}

func readRefused(res *ExecResult) bool {
	return res == nil || res.ExitCode == 128 && strings.Contains(res.Stderr, "outside the workspace")
}

// Outside pointers are refused under the confined env, and the same
// repositories read normally without it: the guard acts only where the
// gateway vetted a workspace.
func TestConfinedReadsRefuseOutsidePointers(t *testing.T) {
	out := t.TempDir()
	outside := writeOutsideSecret(t, out)

	t.Run("gitdir file", func(t *testing.T) {
		ws := t.TempDir()
		repo := filepath.Join(ws, "repo")
		seedRepo(t, repo)
		main := filepath.Join(out, "main")
		seedRepo(t, main)
		commitFiles(t, main, map[string]string{"committed.txt": "OUTSIDE-MARKER"}, "outside commit")
		if err := os.RemoveAll(filepath.Join(repo, ".git")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, ".git"), []byte("gitdir: "+main+"/.git\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv(gitConfinedEnv, ws)
		res := runRead(t, repo, "log", "--oneline")
		if !readRefused(res) {
			t.Errorf("log through a gitdir file: %+v", res)
		}
		assertNoLeak(t, ws, outside, res.Stdout)
		t.Setenv(gitConfinedEnv, "")
		if res := runRead(t, repo, "log", "--oneline"); res.ExitCode != 0 {
			t.Errorf("unconfined worktree link refused: %+v", res)
		}
	})

	t.Run("commondir", func(t *testing.T) {
		ws := t.TempDir()
		repo := filepath.Join(ws, "repo")
		seedRepo(t, repo)
		elsewhere := filepath.Join(out, "elsewhere")
		if err := os.MkdirAll(elsewhere, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, ".git", "commondir"), []byte(elsewhere+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv(gitConfinedEnv, ws)
		res := runRead(t, repo, "status", "--porcelain")
		if !readRefused(res) {
			t.Errorf("status through a commondir: %+v", res)
		}
		assertNoLeak(t, ws, outside, res.Stdout)
	})

	t.Run("alternates", func(t *testing.T) {
		ws := t.TempDir()
		repo := filepath.Join(ws, "repo")
		seedRepo(t, repo)
		other := filepath.Join(out, "objects")
		if err := os.MkdirAll(other, 0o755); err != nil {
			t.Fatal(err)
		}
		info := filepath.Join(repo, ".git", "objects", "info")
		if err := os.MkdirAll(info, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(info, "alternates"), []byte(other+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv(gitConfinedEnv, ws)
		res := runRead(t, repo, "show", "HEAD")
		if !readRefused(res) {
			t.Errorf("show with outside alternates: %+v", res)
		}
		assertNoLeak(t, ws, outside, res.Stdout)

		// An entry that resolves nowhere is skipped, as the engine skips it.
		if err := os.WriteFile(filepath.Join(info, "alternates"), []byte(filepath.Join(out, "missing", "objects")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if res := runRead(t, repo, "show", "HEAD"); res.ExitCode != 0 {
			t.Errorf("absent alternates entry refused: %+v", res)
		}
	})

	t.Run("config include", func(t *testing.T) {
		ws := t.TempDir()
		repo := filepath.Join(ws, "repo")
		seedRepo(t, repo)
		cfg := filepath.Join(repo, ".git", "config")
		base, _ := os.ReadFile(cfg)
		hostile := string(base) + "\n[include]\n\tpath = " + outside + "\n"
		if err := os.WriteFile(cfg, []byte(hostile), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv(gitConfinedEnv, ws)
		res := runRead(t, repo, "status")
		if !readRefused(res) {
			t.Errorf("status with an outside include: %+v", res)
		}
		assertNoLeak(t, ws, outside, res.Stdout+res.Stderr)
	})

	t.Run("plain repository reads", func(t *testing.T) {
		ws := t.TempDir()
		repo := filepath.Join(ws, "repo")
		seedRepo(t, repo)
		t.Setenv(gitConfinedEnv, ws)
		for _, argv := range [][]string{
			{"status"}, {"diff"}, {"log", "--oneline"}, {"show", "HEAD"},
		} {
			if res := runRead(t, repo, argv...); res.ExitCode != 0 {
				t.Errorf("git %v inside the workspace refused: %+v", argv, res)
			}
		}
	})
}

// No program the repository names runs, and no outside file surfaces, for
// any hostile arrangement the engine serves at all. Forms the engine does
// not serve stay refusals (not served by bashy git), which the option
// allow-list already keeps out of a gateway call.
func TestConfinedReadsIgnoreRepositoryPrograms(t *testing.T) {
	ws := t.TempDir()
	out := t.TempDir()
	outside := writeOutsideSecret(t, out)
	repo := filepath.Join(ws, "repo")
	seedRepo(t, repo)
	marker := markerProgram(t, ws, outside)

	cfg := filepath.Join(repo, ".git", "config")
	base, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	hostile := string(base) + "\n[core]\n\tfsmonitor = " + marker + "\n" +
		"[diff \"custom\"]\n\ttextconv = " + marker + "\n" +
		"[alias]\n\tstatus = !" + marker + "\n"
	if err := os.WriteFile(cfg, []byte(hostile), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".gitattributes"), []byte("*.txt diff=custom\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hooks := filepath.Join(repo, ".git", "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hooks, "post-index-change"), []byte(marker), 0o755); err != nil {
		t.Fatal(err)
	}
	// A submodule whose .git file points outside the workspace.
	module := filepath.Join(ws, "module")
	seedRepo(t, module)
	commitFiles(t, module, map[string]string{"m.txt": "OUTSIDE-MARKER"}, "module commit")
	if err := os.WriteFile(filepath.Join(repo, ".gitmodules"), []byte("[submodule \"m\"]\n\tpath = m\n\turl = "+module+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "m"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "m", ".git"), []byte("gitdir: "+module+"/.git\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A working symlink that leaves the workspace.
	if err := os.Symlink(outside, filepath.Join(repo, "link.txt")); err != nil {
		t.Fatal(err)
	}

	t.Setenv(gitConfinedEnv, ws)
	for _, argv := range [][]string{
		{"status"}, {"status", "--porcelain"}, {"diff"}, {"log", "--oneline"},
		{"show", "HEAD"},
	} {
		res := runRead(t, repo, argv...)
		assertNoLeak(t, ws, outside, res.Stdout+res.Stderr)
		if res.ExitCode != 0 && !strings.Contains(res.Stderr, "not supported") && !strings.Contains(res.Stderr, "is in submodule") {
			t.Errorf("git %v failed: %+v", argv, res)
		}
	}
}

// status is a read: it never refreshes the index, with or without an
// executable post-index-change hook, so a gateway call writes nothing.
func TestConfinedStatusLeavesIndexUnchanged(t *testing.T) {
	repo := t.TempDir()
	seedRepo(t, repo)
	doc := filepath.Join(repo, "docs", "plan.md")
	// Stale stat data without a content change is what a refresh would fix.
	if err := os.Chtimes(doc, staledTime(), staledTime()); err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(repo, ".git", "index")
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv(gitConfinedEnv, repo)
	if res := runRead(t, repo, "status", "--porcelain"); res.ExitCode != 0 {
		t.Fatalf("status refused: %+v", res)
	}
	after, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Error("status rewrote the index")
	}
}

func staledTime() time.Time {
	return time.Now().Add(-time.Hour)
}

// A missing object must fail as a missing object: the engine has no lazy
// fetch, so a partial clone never reaches the network for a gateway read.
func TestConfinedShowMissingObjectDoesNotFetch(t *testing.T) {
	repo := t.TempDir()
	seedRepo(t, repo)
	commitFiles(t, repo, map[string]string{"secret.txt": "OUTSIDE-MARKER"}, "with secret")
	// Drop every loose blob so the newest tree points at an absent object.
	blobs := looseBlobs(t, filepath.Join(repo, ".git", "objects"))
	if len(blobs) == 0 {
		t.Fatal("no loose blob to remove")
	}
	for _, blob := range blobs {
		if err := os.Remove(blob); err != nil {
			t.Fatal(err)
		}
	}
	// A remote that would answer if a fetch were attempted: nothing listens.
	cfg := filepath.Join(repo, ".git", "config")
	base, _ := os.ReadFile(cfg)
	if err := os.WriteFile(cfg, append(base, []byte("[remote \"origin\"]\n\turl = http://127.0.0.1:1/repo.git\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(gitConfinedEnv, repo)
	res, err := Exec(t.Context(), repo, []string{"show", "HEAD"})
	if (err == nil && res.ExitCode == 0) || (res != nil && res.Stdout != "") {
		t.Fatalf("show of a missing object succeeded: %+v", res)
	}
	if res != nil {
		assertNoLeak(t, repo, filepath.Join(repo, "secret.txt"), res.Stdout)
	}
}

// A submodule and a linked worktree are ordinary .git files: the owner
// reaches the superproject already, so a read inside it stays inside.
// Everything that points outside stays refused.
func TestConfinedReadsAllowGitFileInside(t *testing.T) {
	t.Run("submodule inside", func(t *testing.T) {
		ws := t.TempDir()
		repo := filepath.Join(ws, "repo")
		seedRepo(t, repo)
		module := filepath.Join(ws, "module")
		seedRepo(t, module)
		sub := filepath.Join(repo, "sub")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sub, ".git"), []byte("gitdir: "+filepath.Join(module, ".git")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv(gitConfinedEnv, ws)
		res := runRead(t, sub, "status", "--porcelain")
		if res == nil || res.ExitCode != 0 {
			t.Fatalf("submodule .git file inside refused: %+v", res)
		}
		res = runRead(t, sub, "log", "--oneline")
		if res == nil || res.ExitCode != 0 {
			t.Fatalf("submodule log inside refused: %+v", res)
		}
	})
	t.Run("linked worktree inside", func(t *testing.T) {
		ws := t.TempDir()
		main := filepath.Join(ws, "main")
		seedRepo(t, main)
		wt := filepath.Join(ws, "wt")
		if _, err := Exec(t.Context(), main, []string{"worktree", "add", wt}); err != nil {
			t.Fatalf("worktree add: %v", err)
		}
		t.Setenv(gitConfinedEnv, ws)
		res := runRead(t, wt, "status", "--porcelain")
		if res == nil || res.ExitCode != 0 {
			t.Fatalf("linked worktree inside refused: %+v", res)
		}
		res = runRead(t, wt, "log", "--oneline")
		if res == nil || res.ExitCode != 0 {
			t.Fatalf("linked worktree log inside refused: %+v", res)
		}
	})
	t.Run("submodule and worktree outside stay refused", func(t *testing.T) {
		out := t.TempDir()
		ws := t.TempDir()
		repo := filepath.Join(ws, "repo")
		seedRepo(t, repo)
		outsideModule := filepath.Join(out, "module")
		seedRepo(t, outsideModule)
		sub := filepath.Join(repo, "sub")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sub, ".git"), []byte("gitdir: "+filepath.Join(outsideModule, ".git")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv(gitConfinedEnv, ws)
		res := runRead(t, sub, "status", "--porcelain")
		if !readRefused(res) {
			t.Errorf("submodule .git file outside not refused: %+v", res)
		}
		// Linked worktree whose admin lives outside: a gitdir file outside.
		main := filepath.Join(ws, "main")
		seedRepo(t, main)
		if _, err := Exec(t.Context(), main, []string{"worktree", "add", filepath.Join(out, "wt-out")}); err != nil {
			t.Fatal(err)
		}
		res = runRead(t, filepath.Join(out, "wt-out"), "status", "--porcelain")
		if !readRefused(res) {
			t.Errorf("linked worktree outside not refused: %+v", res)
		}
	})
}

// A .git that is a link to a folder is the same pointer a file is:
// believed only when it resolves inside the vetted root. The native
// engine does not serve a linked .git even inside, so the inside case
// asserts only that it does not leak and is not an outside refusal.
func TestConfinedReadsRefuseGitLink(t *testing.T) {
	t.Run("link outside refused", func(t *testing.T) {
		ws := t.TempDir()
		out := t.TempDir()
		outside := writeOutsideSecret(t, out)
		repo := filepath.Join(ws, "repo")
		seedRepo(t, repo)
		outsideAdmin := filepath.Join(out, "evil", ".git")
		evil := filepath.Join(out, "evil")
		seedRepo(t, evil)
		if err := os.RemoveAll(filepath.Join(repo, ".git")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideAdmin, filepath.Join(repo, ".git")); err != nil {
			t.Fatal(err)
		}
		t.Setenv(gitConfinedEnv, ws)
		res := runRead(t, repo, "status", "--porcelain")
		if !readRefused(res) {
			t.Errorf("status through a .git link outside: %+v", res)
		}
		if res != nil {
			assertNoLeak(t, ws, outside, res.Stdout+res.Stderr)
		}
		// A link that resolves inside the same root leaks nothing.
		repo2 := filepath.Join(ws, "repo2")
		seedRepo(t, repo2)
		insideAdmin := filepath.Join(ws, "inside", ".git")
		holding := filepath.Join(ws, "inside")
		seedRepo(t, holding)
		if err := os.RemoveAll(filepath.Join(repo2, ".git")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(insideAdmin, filepath.Join(repo2, ".git")); err != nil {
			t.Fatal(err)
		}
		res2 := runRead(t, repo2, "status", "--porcelain")
		if res2 != nil && strings.Contains(res2.Stderr, "outside the workspace") {
			t.Errorf("inside .git link refused as outside: %+v", res2)
		}
		if res2 != nil {
			assertNoLeak(t, ws, outside, res2.Stdout+res2.Stderr)
		}
	})
}

// diff.external in the repository config names a program; the native
// engine never queries it, so it never runs, for diff and for show.
func TestConfinedReadsIgnoreDiffExternal(t *testing.T) {
	ws := t.TempDir()
	out := t.TempDir()
	outside := writeOutsideSecret(t, out)
	repo := filepath.Join(ws, "repo")
	seedRepo(t, repo)
	marker := markerProgram(t, ws, outside)
	cfg := filepath.Join(repo, ".git", "config")
	base, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg, append(base, []byte("[diff]\n\texternal = "+marker+"\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Exec(t.Context(), repo, []string{"add", "a.txt"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Exec(t.Context(), repo, []string{"commit", "-m", "with a"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("hello2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(gitConfinedEnv, ws)
	res := runRead(t, repo, "diff")
	if res != nil {
		assertNoLeak(t, ws, outside, res.Stdout+res.Stderr)
		if res.ExitCode != 0 {
			t.Errorf("diff with diff.external failed: %+v", res)
		}
	}
	res = runRead(t, repo, "show", "HEAD")
	if res != nil {
		assertNoLeak(t, ws, outside, res.Stdout+res.Stderr)
	}
	if _, err := os.Stat(filepath.Join(ws, "ran.flag")); err == nil {
		t.Error("diff.external marker ran")
	}
}

// looseBlobs lists the loose objects whose type is blob.
func looseBlobs(t *testing.T, objects string) []string {
	t.Helper()
	var found []string
	err := filepath.Walk(objects, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || strings.Contains(path, "info"+string(filepath.Separator)) {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return nil
		}
		defer f.Close()
		zr, err := zlib.NewReader(f)
		if err != nil {
			return nil
		}
		defer zr.Close()
		header := make([]byte, 16)
		n, _ := io.ReadFull(zr, header)
		if strings.HasPrefix(string(header[:n]), "blob ") {
			found = append(found, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestConfinedShowUnborn(t *testing.T) {
	dir := t.TempDir()
	if _, err := Init(InitOptions{Path: dir}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASHY_GIT_CONFINED", dir)
	got := runRead(t, dir, "show")
	if got.ExitCode != 128 || !strings.Contains(got.Stderr, "no commit yet") || !strings.Contains(got.Stderr, "git status") {
		t.Fatalf("%+v", got)
	}
}
