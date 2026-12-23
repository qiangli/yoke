package agentlaunch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestZcodeExitUsesTUIShutdown(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "apps/zcode-cli/packages/tui/dist/index.js")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	const fixture = markdownFactory + `const slashCommands = options2.slashCommands ?? [];
const submitValue = useSubmitValue({turnRef:abortControllerRef});
const text4 = input2.resolveSubmittedText(submittedValue).trim();`
	if err := os.WriteFile(path, []byte(fixture), 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := installZcodeTUI(root); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{`const bashyMarkdownStyles = new Map();`, `name:"exit"`, `useSubmitValue({onExit,`, `text4 === "/exit"`, `input2.onExit(0)`} {
		if strings.Count(string(data), s) != 1 {
			t.Fatalf("expected one %s", s)
		}
	}
	if err := os.WriteFile(path, []byte("unrecognized build"), 0600); err != nil {
		t.Fatal(err)
	}
	if installZcodeTUI(root) == nil {
		t.Fatal("accepted unexpected TUI")
	}
}

const markdownFactory = `function createMarkdownSyntaxStyle(theme) {
  try {
    return SyntaxStyle.fromTheme(markdownSyntaxRules(theme));
  } catch {
    return void 0;
  }
}
`

func TestZcodeCachedExitGetsMarkdownCache(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "apps/zcode-cli/packages/tui/dist/index.js")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	for _, factory := range []string{"", markdownFactory + markdownFactory, markdownFactory} {
		if err := os.WriteFile(path, []byte("// bashy: zcode /exit\n"+factory), 0600); err != nil {
			t.Fatal(err)
		}
		err := installZcodeTUI(root)
		if factory != markdownFactory {
			if err == nil {
				t.Fatal("accepted missing or ambiguous Markdown factory")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "return bashyMarkdownStyles.get(theme);") {
			t.Fatal("existing /exit patch skipped Markdown cache")
		}
	}
}
