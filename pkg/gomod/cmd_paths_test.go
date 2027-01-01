package gomod

import (
	"bytes"
	"strings"
	"testing"
)

func TestModPathArgumentsReadAsWindows(t *testing.T) {
	was := onWindows
	onWindows = true
	t.Cleanup(func() { onWindows = was })
	for _, args := range [][]string{
		{"proxy", "publish", "/c/zz-none/kit"},
		{"proxy", "status", "--dir", "/c/zz-none/proxy"},
		{"tools", "/c/zz-none/go.mod"},
	} {
		var out, errOut bytes.Buffer
		Run(args, &out, &errOut)
		said := out.String() + errOut.String()
		if !strings.Contains(said, "C:") || strings.Contains(said, "/c/zz-none") {
			t.Errorf("mod %s: path not in the host's spelling:\n%s", strings.Join(args, " "), said)
		}
	}
}
