package telemetry

import (
	"errors"
	"fmt"
	"io/fs"
	"testing"
)

func TestSandboxForbids(t *testing.T) {
	denied := fmt.Errorf("spool dir: %w", fs.ErrPermission)
	t.Setenv("CODEX_SANDBOX", "")
	if sandboxForbids(denied) {
		t.Error("a permission fault on the host itself is hidden")
	}
	t.Setenv("CODEX_SANDBOX", "seatbelt")
	if !sandboxForbids(denied) || sandboxForbids(errors.New("no space left")) {
		t.Error("inside a sandbox only the refused permission is quiet")
	}
}
