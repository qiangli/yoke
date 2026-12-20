package weave

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func wsGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// wsOriginAndCheckout makes a bare origin, a shared checkout of it, and then
// advances origin past the checkout so "origin tip" and "checkout HEAD" differ.
// The shared checkout is left dirty. It returns the checkout and origin's tip.
func wsOriginAndCheckout(t *testing.T, name string) (checkout, origin, tip string) {
	t.Helper()
	base := t.TempDir()
	origin = filepath.Join(base, name+".git")
	wsGit(t, base, "init", "-q", "--bare", "-b", "main", origin)
	seed := filepath.Join(base, "seed")
	wsGit(t, base, "clone", "-q", origin, seed)
	if err := os.WriteFile(filepath.Join(seed, "f"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wsGit(t, seed, "add", "f")
	wsGit(t, seed, "commit", "-qm", "one")
	wsGit(t, seed, "push", "-q", "origin", "HEAD:main")
	checkout = filepath.Join(base, name)
	wsGit(t, base, "clone", "-q", origin, checkout)
	if err := os.WriteFile(filepath.Join(checkout, "f"), []byte("half-done\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, "f"), []byte("2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wsGit(t, seed, "commit", "-qam", "two")
	wsGit(t, seed, "push", "-q", "origin", "HEAD:main")
	return checkout, origin, wsGit(t, seed, "rev-parse", "HEAD")
}

// S936.1: a manager that does story work gets isolated clones on demand.
func TestSprintWorkspaceClonesOriginTipsAndEndKeepsWork(t *testing.T) {
	home := scorecardEndFixture(t)
	yoke, yokeOrigin, yokeTip := wsOriginAndCheckout(t, "yoke")
	bashy, _, bashyTip := wsOriginAndCheckout(t, "bashy")
	yokeHead := wsGit(t, yoke, "rev-parse", "HEAD")
	cwd, _ := os.Getwd()

	// 2. Nothing exists until asked: start and dispatch create no clone.
	wsRoot := filepath.Join(home, ".bashy", "sprint", "workspace")
	if _, err := os.Stat(wsRoot); !os.IsNotExist(err) {
		t.Fatalf("a manager clone exists before the verb ran: %v", err)
	}

	// 1. Two repos -> two independent full clones at origin tips, paths printed.
	out, code := runSprint(t, "workspace", "1", "--repo", yoke, "--repo", bashy)
	if code != 0 {
		t.Fatalf("workspace exit=%d: %s", code, out)
	}
	yc := filepath.Join(wsRoot, "1", "yoke")
	bc := filepath.Join(wsRoot, "1", "bashy")
	for _, p := range []string{yc, bc} {
		if !strings.Contains(out, p) {
			t.Fatalf("path %s not printed:\n%s", p, out)
		}
		if _, err := os.Stat(filepath.Join(p, ".git", "objects", "info", "alternates")); err == nil {
			t.Fatalf("%s borrows objects; want an independent clone", p)
		}
		if wt := wsGit(t, p, "rev-parse", "--git-common-dir"); wt != ".git" {
			t.Fatalf("%s is not a standalone clone (common dir %s)", p, wt)
		}
	}
	if got := wsGit(t, yc, "rev-parse", "HEAD"); got != yokeTip {
		t.Fatalf("yoke clone at %s, want origin tip %s", got, yokeTip)
	}
	if got := wsGit(t, bc, "rev-parse", "HEAD"); got != bashyTip {
		t.Fatalf("bashy clone at %s, want origin tip %s", got, bashyTip)
	}
	if got := wsGit(t, yc, "remote", "get-url", "origin"); got != yokeOrigin {
		t.Fatalf("clone origin %s, want %s", got, yokeOrigin)
	}
	if got := wsGit(t, yc, "rev-parse", "--abbrev-ref", "@{upstream}"); got != "origin/main" {
		t.Fatalf("clone tracks %q, want origin/main", got)
	}
	if wsGit(t, yc, "status", "--porcelain") != "" {
		t.Fatal("the shared checkout's half-done edit leaked into the clone")
	}

	// 3. The shared checkout and the caller's directory are untouched.
	if wsGit(t, yoke, "rev-parse", "HEAD") != yokeHead || wsGit(t, yoke, "status", "--porcelain") == "" {
		t.Fatal("the shared checkout changed")
	}
	if now, _ := os.Getwd(); now != cwd {
		t.Fatalf("cwd moved: %s -> %s", cwd, now)
	}

	// Rerun reuses the clone as is (it may hold work).
	if err := os.WriteFile(filepath.Join(yc, "wip"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, code := runSprint(t, "workspace", "1", "--repo", yoke); code != 0 || !strings.Contains(out, "existing clone") {
		t.Fatalf("rerun exit=%d: %s", code, out)
	}
	if _, err := os.Stat(filepath.Join(yc, "wip")); err != nil {
		t.Fatal("rerun discarded work in the clone")
	}

	// 6. Work from the clone reaches origin, so the umbrella can pin it.
	if err := os.Remove(filepath.Join(yc, "wip")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(yc, "f"), []byte("3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wsGit(t, yc, "commit", "-qam", "story work")
	wsGit(t, yc, "push", "-q", "origin", "HEAD:main")
	pushed := wsGit(t, yc, "rev-parse", "HEAD")
	if got := wsGit(t, filepath.Dir(yokeOrigin), "--git-dir", yokeOrigin, "rev-parse", "main"); got != pushed {
		t.Fatalf("origin main %s, want pushed %s", got, pushed)
	}

	// 4/5. End removes the clean, integrated clone; keeps and names one
	// holding an unpushed commit.
	if err := os.WriteFile(filepath.Join(bc, "f"), []byte("local\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wsGit(t, bc, "commit", "-qam", "not pushed")
	out, code = runSprint(t, "end", "1")
	if code != 0 {
		t.Fatalf("end exit=%d: %s", code, out)
	}
	if _, err := os.Stat(yc); !os.IsNotExist(err) {
		t.Fatalf("clean pushed clone not removed: %v\n%s", err, out)
	}
	if _, err := os.Stat(bc); err != nil {
		t.Fatalf("clone with an unpushed commit was removed: %v", err)
	}
	if !strings.Contains(out, bc) || !strings.Contains(out, "not on origin") {
		t.Fatalf("end did not name the kept clone:\n%s", out)
	}
}

// 5. Every kind of uncertain work keeps the clone.
func TestSprintWorkspaceKeepReasons(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	checkout, _, _ := wsOriginAndCheckout(t, "repo")
	mk := func(id int64) string {
		c, err := sprintWorkspaceMake(id, checkout)
		if err != nil {
			t.Fatal(err)
		}
		return c.Path
	}
	cases := map[string]func(p string){
		"clean": func(string) {},
		"uncommitted": func(p string) {
			_ = os.WriteFile(filepath.Join(p, "f"), []byte("edit\n"), 0o644)
		},
		"untracked": func(p string) {
			_ = os.WriteFile(filepath.Join(p, "new"), []byte("x"), 0o644)
		},
		"stash": func(p string) {
			_ = os.WriteFile(filepath.Join(p, "f"), []byte("edit\n"), 0o644)
			wsGit(t, p, "stash", "-q")
		},
		"unpushed": func(p string) {
			_ = os.WriteFile(filepath.Join(p, "f"), []byte("c\n"), 0o644)
			wsGit(t, p, "commit", "-qam", "c")
		},
		"other branch": func(p string) {
			wsGit(t, p, "checkout", "-qb", "side")
			_ = os.WriteFile(filepath.Join(p, "f"), []byte("c\n"), 0o644)
			wsGit(t, p, "commit", "-qam", "c")
			wsGit(t, p, "checkout", "-q", "main")
		},
		"origin unreachable": func(p string) {
			wsGit(t, p, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone.git"))
		},
	}
	var id int64
	for name, mutate := range cases {
		id++
		p := mk(id)
		mutate(p)
		why := sprintWorkspaceKeepReason(p)
		if (name == "clean") != (why == "") {
			t.Errorf("%s: keep reason %q", name, why)
		}
		acts := reclaimSprintWorkspaces(id)
		_, err := os.Stat(p)
		if name == "clean" {
			if !os.IsNotExist(err) || len(acts) != 1 || !acts[0].Done {
				t.Errorf("clean clone not removed: %v %+v", err, acts)
			}
			continue
		}
		if err != nil || len(acts) != 1 || acts[0].Kept == "" || acts[0].Err != "" {
			t.Errorf("%s: clone not kept and named: %v %+v", name, err, acts)
		}
	}
	// A kept clone is reported, never a cleanup failure that blocks end.
	summary, failures := sprintReclaimSummary([]sprintPruneAction{{Kind: "manager-workspace", Target: "/x", Kept: "1 commit(s) not on origin"}})
	if len(failures) != 0 || !strings.Contains(summary, "kept /x (1 commit(s) not on origin)") {
		t.Fatalf("summary %q failures %v", summary, failures)
	}
}

// 2. A handoff names the verb; it creates nothing.
func TestSprintHandoffNamesWorkspaceVerb(t *testing.T) {
	home := scorecardEndFixture(t)
	runSprint(t, "handoff", "1", "--to", "planner", "-m", "ready")
	s, err := sprintOwnerSnapshot(1)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.Continuity, "bashy sprint workspace 1 --repo PATH") {
		t.Fatalf("handoff brief does not name the verb:\n%s", s.Continuity)
	}
	if _, err := os.Stat(filepath.Join(home, ".bashy", "sprint", "workspace")); !os.IsNotExist(err) {
		t.Fatalf("handoff created a workspace: %v", err)
	}
}
