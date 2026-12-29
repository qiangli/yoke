package acp

import (
	"context"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

func TestAgentThatDiesAtStartupIsQuoted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	_, err := NewClient(context.Background(), nil, exec.Command("/bin/sh", "-c", "echo 'not signed in: run fake login' >&2; exit 3"))
	if err == nil || !strings.Contains(err.Error(), "not signed in: run fake login") {
		t.Fatalf("error = %v", err)
	}
}

func TestStderrTailIsBounded(t *testing.T) {
	var tail stderrTail
	for range 100 {
		_, _ = tail.Write([]byte(strings.Repeat("x", 100)))
	}
	_, _ = tail.Write([]byte("last words"))
	if len(tail.buf) != stderrTailSize || !strings.HasSuffix(string(tail.buf), "last words") {
		t.Fatalf("kept %d bytes ending in %q", len(tail.buf), tail.buf[len(tail.buf)-12:])
	}
}
