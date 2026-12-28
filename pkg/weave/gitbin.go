package weave

import (
	"os"
	"os/exec"

	"github.com/qiangli/yoke/external/gitscm"
)

// gitBin is the git executable weave execs — the one bashy provisions (MinGit
// on Windows) or the platform git, never an assumption about PATH. A seam so
// tests can point it at a fake. See gitscm.Path for the bug this closes.
var gitBin = gitscm.Path

// Weave's own workspace changes must not invoke the user's Git hooks.
func workspaceGit(args ...string) *exec.Cmd {
	return exec.Command(gitBin(), append([]string{"-c", "core.hooksPath=" + os.DevNull}, args...)...)
}
