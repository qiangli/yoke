package inboxcmd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/bus"
)

func TestStandaloneHelp(t *testing.T) {
	var out, errBuf bytes.Buffer
	if code := Run([]string{"--help"}, &out, &errBuf); code != 0 {
		t.Fatalf("inbox --help exited %d: stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "bashy inbox") {
		t.Fatalf("inbox --help does not describe the inbox:\n%s", out.String())
	}
}

// Usage errors keep the in-process contract: reported once with the
// "bashy inbox:" prefix and a non-zero exit.
func TestUsageErrorReportedWithPrefix(t *testing.T) {
	parent := bus.ParentProcess
	t.Cleanup(func() { bus.ParentProcess = parent })
	bus.ParentProcess = func(int) (int, bool) { return 0, false }
	var out, errBuf bytes.Buffer
	code := Run([]string{"--wait", "-1s"}, &out, &errBuf)
	if code == 0 {
		t.Fatal("negative --wait must fail")
	}
	if got := errBuf.String(); strings.Count(got, "bashy inbox: ") != 1 || !strings.Contains(got, "--wait must not be negative") {
		t.Fatalf("stderr = %q", got)
	}
}

func TestStandaloneInboxDetached(t *testing.T) {
	t.Setenv("GEMINI_CLI", "1")
	var out, stderr bytes.Buffer
	if code := Run([]string{"--peek"}, &out, &stderr); code != 2 || out.Len() != 0 || !strings.Contains(stderr.String(), "agent id is required") {
		t.Fatalf("detached inbox: code=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
	}
}
