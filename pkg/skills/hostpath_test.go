package skills

import (
	"io"
	"strings"
	"testing"
)

func TestSkillAddPathReadAsWindows(t *testing.T) {
	was := onWindows
	onWindows = true
	t.Cleanup(func() { onWindows = was })
	cmd := NewSkillsCmd(WithConfigDir(t.TempDir()))
	cmd.SetArgs([]string{"add", "/c/zz-none/skill"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "C:") || strings.Contains(err.Error(), "/c/zz-none") {
		t.Errorf("path not in the host's spelling: %v", err)
	}
}
