//go:build !windows

package binmgr

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCommandCancelSendsSIGTERM(t *testing.T) {
	tmp := t.TempDir()
	ready := filepath.Join(tmp, "ready")
	got := filepath.Join(tmp, "got-sigterm")
	script := filepath.Join(tmp, "stub.sh")
	body := "#!/bin/sh\n" +
		"trap 'echo term > \"" + got + "\"; exit 0' TERM\n" +
		"echo ok > \"" + ready + "\"\n" +
		"while :; do sleep 0.1; done\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := Command(ctx, script)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("stub never became ready")
		}
		time.Sleep(10 * time.Millisecond)
	}

	cancel()
	if err := cmd.Wait(); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("expected clean exit or context.Canceled after trapped SIGTERM, got %v (stderr=%q)", err, stderr.String())
	}
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 0 {
		t.Fatalf("expected child exit code 0 after trapped SIGTERM, got %v", cmd.ProcessState)
	}
	data, err := os.ReadFile(got)
	if err != nil || strings.TrimSpace(string(data)) != "term" {
		t.Fatalf("stub did not receive SIGTERM: data=%q err=%v", string(data), err)
	}
}

func TestWithCommandStarted(t *testing.T) {
	ctx, started := WithCommandStarted(context.Background())
	if started() {
		t.Fatal("expected started=false before Command")
	}
	_ = Command(ctx, "true")
	if !started() {
		t.Fatal("expected started=true after Command")
	}
}
