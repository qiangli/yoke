package gitstore

import (
	"context"
	"os/exec"
)

// Windows has no process group to signal here; a cancel ends git alone, as before.
func runOwned(_ context.Context, cmd *exec.Cmd) error { return cmd.Run() }
