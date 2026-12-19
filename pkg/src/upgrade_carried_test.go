package src_test

import (
	"fmt"
	"strings"
	"testing"

	ygit "github.com/qiangli/yoke/git"
	"github.com/qiangli/yoke/pkg/src"
)

func TestUpgradeDropsCarriedCommitModifiedUpstream(t *testing.T) {
	const file = "functions.go"
	const first = "func first() {\n\talpha()\n}\n"
	const second = "func second() {\n\tbeta()\n}\n"
	const base = "package example\n\n" + first + "\n" + second
	fixture := func(t *testing.T) (home, dir, pristine string) {
		t.Helper()
		home = t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("BASHY_HOME", home)
		seedFixture(t, home)
		pristine = pushSeedCommit(t, home, map[string]string{file: base}, "add functions")
		fetchAt(t, home, pristine)
		dir = destOf(home)
		if err := src.EnsureLocal(home, "yoke"); err != nil {
			t.Fatal(err)
		}
		if _, err := ygit.Checkout(ygit.CheckoutOptions{RepoPath: dir, Branch: "local"}); err != nil {
			t.Fatal(err)
		}
		return home, dir, pristine
	}

	for _, mode := range []string{"report", "cli"} {
		t.Run(mode, func(t *testing.T) {
			home, dir, _ := fixture(t)
			carried := strings.Replace(base, "beta()", "improved()", 1)
			writeWork(t, dir, file, carried)
			dropped := commitWork(t, dir, "improve second\n\nLocal details")
			writeWork(t, dir, "local.txt", "keep me\n")
			commitWork(t, dir, "keep local")

			const prefix = "// example\n"
			pushSeedCommit(t, home, map[string]string{file: prefix + base}, "shift lines")
			pushSeedCommit(t, home, map[string]string{file: prefix + carried}, "land improvement")
			final := prefix + strings.Replace(carried, "improved()", "revised()", 1)
			release := pushSeedCommit(t, home, map[string]string{file: final}, "revise improvement")

			if mode == "cli" {
				got := runSrc(t, "upgrade", "yoke", release)
				want := fmt.Sprintf("upgraded yoke: pristine at %s, local rebased\ndropped %s (already upstream): improve second\n", release[:12], dropped[:12])
				if got != want {
					t.Fatalf("upgrade output = %q, want %q", got, want)
				}
			} else {
				result, err := src.UpgradeWithReport(home, "yoke", release)
				want := src.DroppedCommit{Hash: dropped, Subject: "improve second"}
				if err != nil || len(result.Conflicts) != 0 || len(result.Dropped) != 1 || result.Dropped[0] != want {
					t.Fatalf("upgrade = %+v, %v, want only %+v dropped", result, err, want)
				}
			}
			if resolve(t, dir, "pristine") != release || resolve(t, dir, "local^") != release {
				t.Fatalf("want exactly one local commit above release %s", release)
			}
			if resolve(t, dir, "HEAD") != resolve(t, dir, "local") {
				t.Fatal("checkout did not return to local")
			}
			if readWork(t, dir, file) != final || readWork(t, dir, "local.txt") != "keep me\n" {
				t.Fatal("expected upstream revision and local addition")
			}
		})
	}

	t.Run("conflict", func(t *testing.T) {
		home, dir, pristine := fixture(t)
		writeWork(t, dir, "shared.txt", "shared\n")
		commitWork(t, dir, "already carried")
		mine := strings.Replace(base, "beta()", "mine()", 1)
		writeWork(t, dir, file, mine)
		local := commitWork(t, dir, "different change")
		release := pushSeedCommit(t, home, map[string]string{
			file:         strings.Replace(base, "beta()", "theirs()", 1),
			"shared.txt": "shared\n",
		}, "upstream change")
		result, err := src.UpgradeWithReport(home, "yoke", release)
		if err == nil || len(result.Conflicts) != 1 || result.Conflicts[0] != file || len(result.Dropped) != 0 {
			t.Fatalf("expected conflict on %s and no drops, got %+v, %v", file, result, err)
		}
		if resolve(t, dir, "local") != local || resolve(t, dir, "pristine") != pristine || resolve(t, dir, "HEAD") != local || readWork(t, dir, file) != mine {
			t.Fatal("aborted upgrade changed checkout")
		}
		if _, entries, err := ygit.Status(dir); err != nil || len(entries) != 0 {
			t.Fatalf("expected clean worktree, got %v, %v", entries, err)
		}
	})

	t.Run("different context", func(t *testing.T) {
		home, dir, _ := fixture(t)
		addReturn := func(body, call string) string {
			return strings.Replace(body, call, call+"\n\treturn", 1)
		}
		writeWork(t, dir, file, addReturn(base, "alpha()"))
		commitWork(t, dir, "return from first")
		upstream := addReturn(base, "beta()")
		release := pushSeedCommit(t, home, map[string]string{file: upstream}, "return from second")
		result, err := src.UpgradeWithReport(home, "yoke", release)
		if err != nil || len(result.Dropped) != 0 || readWork(t, dir, file) != addReturn(upstream, "alpha()") {
			t.Fatalf("expected both returns, got %+v, %v, %q", result, err, readWork(t, dir, file))
		}
	})

	t.Run("carried then reverted upstream", func(t *testing.T) {
		home, dir, _ := fixture(t)
		carried := strings.Replace(base, "beta()", "improved()", 1)
		writeWork(t, dir, file, carried)
		commitWork(t, dir, "improve second")

		pushSeedCommit(t, home, map[string]string{file: carried}, "land improvement")
		release := pushSeedCommit(t, home, map[string]string{file: base}, "revert improvement")

		result, err := src.UpgradeWithReport(home, "yoke", release)
		if err != nil || len(result.Conflicts) != 0 || len(result.Dropped) != 0 {
			t.Fatalf("expected clean replay and no drops, got %+v, %v", result, err)
		}
		if resolve(t, dir, "pristine") != release || resolve(t, dir, "local^") != release || resolve(t, dir, "local") == release {
			t.Fatalf("expected local commit replayed above release %s", release)
		}
		if readWork(t, dir, file) != carried {
			t.Fatalf("expected replayed local change, got %q", readWork(t, dir, file))
		}
	})
}
