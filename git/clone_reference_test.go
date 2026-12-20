package git

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func refCloneFixture(t *testing.T) (origin, ref string) {
	t.Helper()
	origin = t.TempDir()
	if _, err := Init(InitOptions{Path: origin}); err != nil {
		t.Fatalf("init: %v", err)
	}
	setLocalIdentity(t, origin)
	commitFiles(t, origin, map[string]string{"a.txt": "a\n"}, "one")
	ref = t.TempDir()
	if _, err := nativeClone(context.Background(), t.TempDir(), []string{origin, ref}); err != nil {
		t.Fatalf("clone ref: %v", err)
	}
	return origin, ref
}

func altsOf(t *testing.T, repo string) string {
	b, err := os.ReadFile(filepath.Join(repo, ".git", "objects", "info", "alternates"))
	if err != nil {
		return ""
	}
	return string(b)
}

func TestCloneReference(t *testing.T) {
	origin, ref := refCloneFixture(t)
	for _, spelling := range []string{"split", "equals"} {
		for _, flag := range []string{"--reference", "--reference-if-able"} {
			parent := t.TempDir()
			args := []string{flag, ref, origin, "c"}
			if spelling == "equals" {
				args = []string{flag + "=" + ref, origin, "c"}
			}
			if _, err := nativeClone(context.Background(), parent, args); err != nil {
				t.Fatalf("%s %s: %v", flag, spelling, err)
			}
			dst := filepath.Join(parent, "c")
			if _, err := os.Stat(filepath.Join(dst, "a.txt")); err != nil {
				t.Errorf("%s %s: no checkout: %v", flag, spelling, err)
			}
			want, _ := filepath.Abs(filepath.Join(ref, ".git", "objects"))
			if got := strings.TrimSpace(altsOf(t, dst)); got != want {
				t.Errorf("%s %s: alternates = %q, want %q", flag, spelling, got, want)
			}
		}
	}
}

func TestCloneReferenceNotARepo(t *testing.T) {
	origin, _ := refCloneFixture(t)
	bad := t.TempDir()
	parent := t.TempDir()
	_, err := nativeClone(context.Background(), parent, []string{"--reference", bad, origin, "c"})
	if err == nil || !strings.Contains(err.Error(), bad) {
		t.Fatalf("want error naming %q, got %v", bad, err)
	}
	if _, serr := os.Stat(filepath.Join(parent, "c")); serr == nil {
		t.Errorf("destination created despite error")
	}
}

func TestCloneReferenceIfAbleSkips(t *testing.T) {
	origin, _ := refCloneFixture(t)
	bad := t.TempDir()
	for _, args := range [][]string{
		{"--reference-if-able", bad, origin, "c"},
		{"--reference-if-able=" + bad, origin, "c"},
	} {
		parent := t.TempDir()
		res, err := nativeClone(context.Background(), parent, args)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if !strings.Contains(res.Stderr, bad) {
			t.Errorf("%v: stderr %q should warn naming %q", args, res.Stderr, bad)
		}
		if _, err := os.Stat(filepath.Join(parent, "c", "a.txt")); err != nil {
			t.Errorf("%v: clone not completed: %v", args, err)
		}
		if altsOf(t, filepath.Join(parent, "c")) != "" {
			t.Errorf("%v: alternates written for skipped reference", args)
		}
	}
}

func TestCloneDissociate(t *testing.T) {
	origin, ref := refCloneFixture(t)
	parent := t.TempDir()
	if _, err := nativeClone(context.Background(), parent, []string{"--reference", ref, "--dissociate", origin, "c"}); err != nil {
		t.Fatalf("clone: %v", err)
	}
	dst := filepath.Join(parent, "c")
	if altsOf(t, dst) != "" {
		t.Errorf("alternates remain after --dissociate")
	}
	// Independent of the reference: still fully readable once it is gone.
	if err := os.RemoveAll(ref); err != nil {
		t.Fatal(err)
	}
	if n, err := RevListCount(dst, "HEAD"); err != nil || n != 1 {
		t.Errorf("rev-list after removing reference: n=%d err=%v", n, err)
	}
	// --dissociate alone is accepted.
	if _, err := nativeClone(context.Background(), t.TempDir(), []string{"--dissociate", origin, "d"}); err != nil {
		t.Errorf("--dissociate alone: %v", err)
	}
}
