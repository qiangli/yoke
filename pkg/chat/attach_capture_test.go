// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build !windows

package chat

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func TestAttachCaptureTail(t *testing.T) {
	t.Run("read boundaries", func(t *testing.T) {
		for _, broken := range []string{"\x92\xa1", "33;41m"} {
			path := t.TempDir() + "/tail"
			tail := broken + "\x1b[0m" + strings.Repeat("z", ViewerCaptureLimit-len(broken)-4)
			if err := os.WriteFile(path, []byte("prefix"+tail), 0600); err != nil {
				t.Fatal(err)
			}
			c, err := OpenCapture(path, ViewerCaptureLimit)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			b, reset, partial, err := c.ReadUpdate(false)
			if err != nil || !reset || !partial || string(b) != tail[len(broken):] {
				t.Fatal("unsafe clipped tail", len(b), err)
			}
			f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			f.WriteString("next")
			b, reset, partial, err = c.ReadUpdate(false)
			if err != nil || reset || partial || string(b) != "next" {
				t.Fatal("live bytes", err)
			}
			f.WriteString("old width")
			b, reset, partial, err = c.ReadUpdate(true)
			if err != nil || !reset || !partial || len(b) != 0 {
				t.Fatal("old width replay", err)
			}
			f.WriteString("last")
			if err := os.Rename(path, path+".old"); err != nil {
				t.Fatal(err)
			}
			os.WriteFile(path, []byte("replacement"), 0600)
			if string(c.Drain()) != "last" || len(c.Drain()) != 0 {
				t.Fatal("final drain lost bytes or followed a new launch")
			}
		}
	})
	stubControlTerminal(t, 80, 24)
	c, _ := fixtureSession(t, "/bin/sh")
	defer func() {
		if proc, e := os.FindProcess(c.PID); e == nil {
			proc.Kill()
		}
	}()
	f, e := os.Create(c.LogPath)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.Seek(101<<20, io.SeekStart); e != nil {
		t.Fatal(e)
	}
	f.WriteString("\nEARLY" + strings.Repeat("x", 320<<10) + "\r\nLATEST")
	f.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r, w := io.Pipe()
	defer w.Close()
	out := &lockedBuilder{}
	done := make(chan error, 1)
	go func() { done <- AttachControlTo(ctx, r, out, io.Discard, c) }()
	waitContains(t, out, "LATEST")
	if s := out.String(); strings.Contains(s, "EARLY") || len(s) > cliCaptureLimit {
		t.Fatal("capture did not replay the bounded tail")
	}
	if err := os.Rename(c.LogPath, c.LogPath+".old"); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(c.LogPath, []byte("ROTATED"), 0600)
	waitContains(t, out, "ROTATED")
	os.WriteFile(c.LogPath, []byte("NEW"), 0600)
	waitContains(t, out, "NEW")
	w.Write([]byte{0x1d})
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("reader did not stop")
	}
}
