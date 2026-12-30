package weave

import "testing"

func TestInteractiveWorkspaceShell(t *testing.T) {
	for _, name := range []string{"bashy", "/bin/bashy", "bashy.exe", "bash", "zsh"} {
		c := workspaceShell(name)
		want := name == "bashy" || name == "/bin/bashy" || name == "bashy.exe"
		if (want && (len(c.Args) != 2 || c.Args[1] != "-i")) || (!want && len(c.Args) != 1) {
			t.Errorf("unexpected argv %q", c.Args)
		}
	}
}
