package webconsole

import (
	"bytes"
	"context"
	"net"
	"strings"
	"testing"
	"time"
)

func pairTestPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln.Addr().(*net.TCPAddr).Port
}

func TestPairWaitsForPort(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- runPair(context.Background(), &out, pairOptions{TTL: time.Hour, Window: time.Minute, Host: "127.0.0.1", Port: port, JSON: true, NoWait: true})
	}()
	select {
	case err := <-done:
		t.Fatalf("returned before listener opened: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	ln, err = net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("did not notice open port")
	}
	if !strings.Contains(out.String(), `"ticket_id"`) {
		t.Fatal("missing ticket")
	}
}

func TestPairPortUnavailable(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	var out bytes.Buffer
	err = runPair(ctx, &out, pairOptions{TTL: time.Hour, Window: time.Minute, Host: "127.0.0.1", Port: port, JSON: true, NoWait: true})
	if err == nil || !strings.Contains(err.Error(), "start the console") {
		t.Fatalf("missing guidance: %v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("printed a code before readiness: %s", out.String())
	}
}
