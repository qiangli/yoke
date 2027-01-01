package team

import (
	"os"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/room"
)

func TestReachableRole(t *testing.T) {
	fixture(t)
	if err := room.Join(room.Card{ID: "oneshot-1", Member: "genie", Nick: "genie", Mode: "oneshot", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	if out, err := invoke("assign", "assistant", "--to", "genie"); err == nil || !strings.Contains(out+err.Error(), "bashy chat -i --agent genie") {
		t.Fatalf("assign: %s %v", out, err)
	}
	if err := room.Join(room.Card{ID: "genie", Nick: "genie", Mode: "interactive", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	run(t, "assign", "assistant", "--to", "genie")
}

func TestReachableRoleOneShotCaller(t *testing.T) {
	fixture(t)
	for _, c := range []room.Card{
		{ID: "live", Member: "genie", Mode: "interactive", PID: os.Getpid()},
		{ID: "oneshot-1", Member: "genie", Mode: "oneshot", PID: os.Getpid(), HarnessPID: os.Getpid()},
	} {
		if err := room.Join(c); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"take", "assistant", "--on-instruction", "test"}, {"assign", "assistant", "--to", "genie"}} {
		if out, err := invoke(args...); err == nil || !strings.Contains(out+err.Error(), "bashy chat -i --agent genie") {
			t.Fatalf("%v: %s %v", args, out, err)
		}
	}
}
