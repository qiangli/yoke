package steward

import (
	"bytes"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/qiangli/yoke/pkg/bus"
)

// S885.1 (4): steward inbox resolved the host roles once per board post, and
// each resolution reloads the sprint queue, so on a board of thousands it
// never returned. One render resolves them once and still finds the seat mail.
func TestSeatInboxResolvesHostRolesOnce(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_MB_DIR", t.TempDir())
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	topic := stewardAssignment().Topic()
	prev := bus.HostRoles
	t.Cleanup(func() { bus.HostRoles = prev })
	var calls atomic.Int32
	bus.HostRoles = func() []bus.HostRole {
		calls.Add(1)
		return []bus.HostRole{{Label: "steward", Topic: topic}}
	}
	for i := 0; i < 200; i++ {
		to := "someone-else"
		if i == 7 {
			to = strings.ToUpper(topic)
		}
		if err := bus.PostMessage(bus.Post{From: "worker", To: to, Body: fmt.Sprintf("post-%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	calls.Store(0)
	var out bytes.Buffer
	if err := renderSeatInbox(&out, &opts{}, true, false); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("HostRoles resolved %d times for 200 posts, want 1", got)
	}
	if !strings.Contains(out.String(), "post-7") || strings.Contains(out.String(), "post-8\n") {
		t.Fatalf("seat inbox = %q", out.String())
	}
}
