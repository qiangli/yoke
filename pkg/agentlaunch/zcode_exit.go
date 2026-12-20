package agentlaunch

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
)

// The pinned CLI imports @zcode/tui separately. Extend its slash menu and
// resolved submit handler, so keyboard input and Session.Quit use the same
// onExit as confirmed Ctrl-C. Never intercept raw keystrokes or model text.
func installZcodeExit(root string) error {
	path := filepath.Join(root, "apps/zcode-cli/packages/tui/dist/index.js")
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	const marker = "// bashy: zcode /exit"
	if bytes.Contains(data, []byte(marker)) {
		return nil
	}
	for _, edit := range [][2]string{
		{`const slashCommands = options2.slashCommands ?? [];`, marker + "\n" + `  const slashCommands = [...(options2.slashCommands ?? []), {name:"exit", usage:"/exit", summary:"Exit ZCode"}];`},
		{`const submitValue = useSubmitValue({`, `const submitValue = useSubmitValue({onExit,`},
		{`const text4 = input2.resolveSubmittedText(submittedValue).trim();`, `const text4 = input2.resolveSubmittedText(submittedValue).trim();
      if (text4 === "/exit") {
        input2.turnRef.current?.abort();
        return input2.onExit(0);
      }`},
	} {
		if bytes.Count(data, []byte(edit[0])) != 1 {
			return fmt.Errorf("unexpected ZCode TUI build: check /exit integration against the pinned source")
		}
		data = bytes.Replace(data, []byte(edit[0]), []byte(edit[1]), 1)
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
