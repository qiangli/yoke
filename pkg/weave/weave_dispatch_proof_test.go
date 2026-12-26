package weave

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/room"
)

func TestWeaveDispatchProof(t *testing.T) {
	if dir := os.Getenv("TEST_WEAVE_PROOF_ROOM"); dir != "" {
		t.Setenv("BASHY_ROOM_DIR", dir)
		const id = "instance:00000000-0000-4000-8000-000000000002"
		if err := room.ClaimSession(room.Card{ID: id, PID: os.Getpid(), OwnerPID: os.Getpid(), SessionClaim: "worker", Mode: "interactive", Tool: "fixture"}); err != nil {
			t.Fatal(err)
		}
		defer room.ReleaseSession(id, "worker")
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			cards, err := room.PeekMembers()
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range cards {
				if c.HarnessPID != os.Getpid() || !strings.HasPrefix(c.ID, "weave-") {
					continue
				}
				p, err := bus.ProveCaller()
				if err != nil || p.Session != c.ID || p.Start != c.HolderStart || !slices.Contains(p.Names, id) {
					t.Fatalf("want %s at %s with claim, got %+v %v", c.ID, c.HolderStart, p, err)
				}
				return
			}
		}
		t.Fatal("no worker dispatch recorded")
	}
	t.Chdir(setupIsolationFixture(t))
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if out, code := runWeave(t, "add", "prove worker", "--json"); code != 0 {
		t.Fatal(out)
	}
	out, code := runWeave(t, "start", "--run", "1", "--pty", "never", "--json", "--", "sh", "-c", `export TEST_WEAVE_PROOF_ROOM="$2"; exec "$1" -test.run '^TestWeaveDispatchProof$'`, "worker", exe, os.Getenv("BASHY_ROOM_DIR"))
	if code != 0 {
		t.Fatalf("worker exit %d: %s", code, out)
	}
}
