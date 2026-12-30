package inboxcmd

import (
	"bytes"
	"strings"
	"testing"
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
	var out, errBuf bytes.Buffer
	code := Run([]string{"--wait", "-1s"}, &out, &errBuf)
	if code == 0 {
		t.Fatal("negative --wait must fail")
	}
	if got := errBuf.String(); strings.Count(got, "bashy inbox: ") != 1 || !strings.Contains(got, "--wait must not be negative") {
		t.Fatalf("stderr = %q", got)
	}
}
