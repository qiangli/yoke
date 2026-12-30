package atlas

import (
	"reflect"
	"strings"
	"testing"
)

// git is a credential verb: its whole surface keeps the worst case unless the
// argv is one of the four reading subcommands in a form the allow-list admits.
// The check lives in the same function that lowers, so `git diff` by name
// alone never lowers `git diff --ext-diff` with it.
func TestNarrowEffectsGitReads(t *testing.T) {
	entry, ok := Lookup("git")
	if !ok {
		t.Fatal("git is not in the atlas")
	}
	lowered, _ := GatewayGitReadEffects([]string{"git", "status"}, entry.Effects)
	if reflect.DeepEqual(lowered, entry.Effects) {
		t.Fatalf("plain git status keeps the worst case: %v", lowered)
	}
	for _, e := range lowered {
		switch e {
		case EffPure, EffRead, EffNet:
		default:
			t.Fatalf("lowered git status carries %q", e)
		}
	}

	okForms := [][]string{
		{"git", "status"},
		{"git", "status", "--porcelain=v2"},
		{"git", "status", "-uno", "--", "docs"},
		{"git", "diff"},
		{"git", "diff", "HEAD~2..HEAD", "--", "-M50", "--stat"},
		{"git", "diff", "--cached", "--name-only"},
		{"git", "diff", "-U5", "--find-renames=40%", "--no-ext-diff"},
		{"git", "log"},
		{"git", "log", "--oneline", "-5"},
		{"git", "log", "--max-count=3", "--graph", "--decorate=short", "main..feature"},
		{"git", "log", "--since=2 weeks ago", "--no-merges", "--first-parent"},
		{"git", "show"},
		{"git", "show", "HEAD"},
		{"git", "show", "HEAD:docs/plan.md"},
		{"git", "show", "--", "a path with -- dashes"},
	}
	for _, argv := range okForms {
		if got, _ := GatewayGitReadEffects(argv, entry.Effects); reflect.DeepEqual(got, entry.Effects) {
			t.Errorf("%v keeps the worst case", argv)
		}
		if refusal := GitReadRefusal(argv); refusal != "" {
			t.Errorf("%v refused: %s", argv, refusal)
		}
	}

	// Every form on the refusal list, in operand position, keeps git's own
	// worst case and the refusal names it. An option that takes a separate
	// value is refused at its own position.
	refused := []string{
		"-c", "-ckey=val", "--config-env", "--config-env=K",
		"--exec-path", "--exec-path=/x", "-C", "--git-dir", "--git-dir=/x",
		"--work-tree", "--work-tree=/x", "--namespace", "--namespace=x",
		"-p", "--paginate", "--show-signature", "--textconv", "--ext-diff",
		"--output", "--output=/tmp/x", "--no-index", "--submodule",
		"--submodule=log", "-O", "-Oorder.txt", "--pathspec-from-file",
		"--pathspec-from-file=-", "--pathspec-file-named", "@file", "@-",
		"--format=%s", "--pretty=oneline", "--diff-filter=A", "--max-count",
		"--since", "-U", "--find-renames", "--no-pager", "-P",
	}
	for _, token := range refused {
		argv := append([]string{"git", "diff"}, token)
		if got, _ := GatewayGitReadEffects(argv, entry.Effects); !reflect.DeepEqual(got, entry.Effects) {
			t.Errorf("%v lowered with %q present", argv, token)
		}
		if refusal := GitReadRefusal(argv); refusal == "" || !strings.Contains(refusal, strings.TrimPrefix(strings.TrimPrefix(token, "-"), "-")) {
			t.Errorf("refusal for %v does not name the token: %q", argv, refusal)
		}
		// The same token after "--" is a path operand, not an option.
		escaped := append([]string{"git", "diff", "--"}, token)
		if refusal := GitReadRefusal(escaped); refusal != "" {
			t.Errorf("%v refused after --: %s", escaped, refusal)
		}
	}

	// A global option before the subcommand means argv[1] is not a reading
	// subcommand: nothing lowers.
	for _, argv := range [][]string{
		{"git", "-c", "core.fsmonitor=touch /tmp/x", "status"},
		{"git", "--git-dir=/elsewhere", "status"},
		{"git", "-C", "/elsewhere", "log"},
		{"git", "push"},
		{"git", "status", "--ignored=maybe"},
	} {
		if got, _ := GatewayGitReadEffects(argv, entry.Effects); !reflect.DeepEqual(got, entry.Effects) {
			t.Errorf("%v lowered", argv)
		}
	}
	if refusal := GitReadRefusal([]string{"git", "push"}); !strings.Contains(refusal, "push") {
		t.Errorf("missing subcommand: %q", refusal)
	}
}

func TestGitReadScope(t *testing.T) {
	entry, _ := Lookup("git")
	for _, sub := range []string{"status", "diff", "log", "show"} {
		argv := []string{"git", sub}
		if !reflect.DeepEqual(NarrowEffects(argv, entry.Effects), entry.Effects) || !reflect.DeepEqual(ArgvEffects(argv, entry.Effects), entry.Effects) {
			t.Errorf("shared effects changed for %v", argv)
		}
		for _, flag := range []string{"-z", "-zb", "-bz"} {
			if reason := GitReadRefusal(append(argv, flag)); !strings.Contains(reason, flag) {
				t.Errorf("%s %s: %q", sub, flag, reason)
			}
		}
	}
	if reason := GitReadRefusal([]string{"git", "diff", "HEAD", "--ext-diff"}); !strings.Contains(reason, "--ext-diff") {
		t.Errorf("wrong option: %q", reason)
	}
}

func TestGatewayGitUnservedOptions(t *testing.T) {
	for _, argv := range [][]string{{"git", "diff", "--ignore-submodules"}, {"git", "diff", "--no-renames"}, {"git", "show", "--no-renames"}} {
		if reason := GitReadRefusal(argv); reason == "" {
			t.Errorf("%v admitted", argv)
		}
	}
}

func TestGatewayGitLogHints(t *testing.T) {
	for _, tc := range []struct {
		argv []string
		want string
	}{
		{[]string{"git", "log", "-p"}, "patch"},
		{[]string{"git", "log", "-n", "5"}, "-5"},
	} {
		if got := GitReadRefusal(tc.argv); !strings.Contains(got, tc.want) {
			t.Errorf("%v: %q", tc.argv, got)
		}
	}
}
