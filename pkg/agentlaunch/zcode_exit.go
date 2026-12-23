package agentlaunch

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
)

// Patch the separately built @zcode/tui on fresh builds and cache hits.
// Older caches already have /exit. Apply each change independently.
func installZcodeTUI(root string) error {
	path := filepath.Join(root, "apps/zcode-cli/packages/tui/dist/index.js")
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	original := data
	if !bytes.Contains(data, []byte(exitMarker)) {
		data, err = patchZcodeExit(data)
		if err != nil {
			return err
		}
	}
	// SyntaxStyle owns native memory without a JS finalizer. Keep one for
	// each of the two immutable built-in themes for the TUI lifetime.
	const factory = `function createMarkdownSyntaxStyle(theme) {
  try {
    return SyntaxStyle.fromTheme(markdownSyntaxRules(theme));`
	const cached = `const bashyMarkdownStyles = new Map();
function createMarkdownSyntaxStyle(theme) {
  try {
    if (!bashyMarkdownStyles.has(theme)) {
      bashyMarkdownStyles.set(theme, SyntaxStyle.fromTheme(markdownSyntaxRules(theme)));
    }
    return bashyMarkdownStyles.get(theme);`
	if !bytes.Contains(data, []byte(cached)) {
		if bytes.Count(data, []byte(factory)) != 1 {
			return fmt.Errorf("unexpected ZCode TUI build: check Markdown style factory against the pinned source")
		}
		data = bytes.Replace(data, []byte(factory), []byte(cached), 1)
	}
	if bytes.Equal(original, data) {
		return nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".zcode-tui-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

const exitMarker = "// bashy: zcode /exit"

// Use the same onExit as confirmed Ctrl-C for keyboard input and Session.Quit.
func patchZcodeExit(data []byte) ([]byte, error) {
	for _, edit := range [][2]string{
		{`const slashCommands = options2.slashCommands ?? [];`, exitMarker + "\n" + `  const slashCommands = [...(options2.slashCommands ?? []), {name:"exit", usage:"/exit", summary:"Exit ZCode"}];`},
		{`const submitValue = useSubmitValue({`, `const submitValue = useSubmitValue({onExit,`},
		{`const text4 = input2.resolveSubmittedText(submittedValue).trim();`, `const text4 = input2.resolveSubmittedText(submittedValue).trim();
      if (text4 === "/exit") {
        input2.turnRef.current?.abort();
        return input2.onExit(0);
      }`},
	} {
		if bytes.Count(data, []byte(edit[0])) != 1 {
			return nil, fmt.Errorf("unexpected ZCode TUI build: check /exit integration against the pinned source")
		}
		data = bytes.Replace(data, []byte(edit[0]), []byte(edit[1]), 1)
	}
	return data, nil
}
