package src

import (
	"io"
	"strings"
	"testing"
)

func TestFetchFromPathReadAsWindows(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	was := onWindows
	onWindows = true
	t.Cleanup(func() { onWindows = was })
	cmd := NewSrcCmd()
	cmd.SetArgs([]string{"fetch", "zz", "--from", "/c/zz-none/checkout"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "C:") || strings.Contains(err.Error(), "/c/zz-none") {
		t.Errorf("path not in the host's spelling: %v", err)
	}
}
