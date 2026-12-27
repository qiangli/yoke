package bus

import (
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/room"
)

// Inside an agent's sandbox the launch record tells a claim that this is an agent
// of the host. It makes no speaker and proves nothing to those who grant
// authority.
func TestSandboxedAgentIsKnownWithoutAuthority(t *testing.T) {
	if want := os.Getenv("BUS_TEST_AUTHOR"); want != "" {
		for end := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			if out, _ := room.LaunchesOutOfReach(); strconv.Itoa(len(out)) == os.Getenv("BUS_TEST_RECORDS") {
				break
			}
			if time.Now().After(end) {
				t.Fatal("the launch records did not come")
			}
		}
		if name, ok := LaunchedOutOfReach(); ok != (want != "nobody") || ok && name != want {
			t.Fatalf("launched as %q %v, want %s", name, ok, want)
		}
		if _, ok, err := StampAdHocIdentity(); ok && err == nil {
			if s, _ := CurrentSpeaker(); s.Channel == "" {
				t.Fatalf("a record out of reach made a speaker: %+v", s)
			}
		}
		if name, err := ResolveAuthoredActor(""); err == nil && (name == "worker" || name == "other") {
			t.Fatalf("authored as %s from a record out of reach", name)
		}
		if c := principal.ResolveCaller(); c.Agent == "worker" || c.Agent == "other" {
			t.Fatalf("the caller resolves to %+v from a record out of reach", c)
		}
		if s, _, _ := identifyProcess(); s.Name == "worker" || s.Name == "other" {
			t.Fatalf("identifyProcess reads the record out of reach: %+v", s)
		}
		if p, _ := ProveCaller(); p.Session != "" || slices.Contains(p.Names, "worker") || slices.Contains(p.Names, "other") {
			t.Fatalf("authority proven from a record out of reach: %+v", p)
		}
		return
	}
	const profile = "(version 1)(allow default)(deny signal)(allow signal (target same-sandbox))"
	if err := exec.Command("/usr/bin/sandbox-exec", "-p", profile, "/usr/bin/true").Run(); err != nil {
		t.Skip("no sandbox can be started here, as inside another one:", err)
	}
	for want, members := range map[string][]string{"worker": {"worker"}, "nobody": {"worker", "other"}} {
		t.Run(want, func(t *testing.T) {
			t.Setenv("BASHY_ROOM_DIR", t.TempDir())
			cmd := exec.Command("/usr/bin/sandbox-exec", "-p", profile, os.Args[0], "-test.run", "^TestSandboxedAgentIsKnownWithoutAuthority$")
			cmd.Env = append(os.Environ(), "BUS_TEST_AUTHOR="+want, "BUS_TEST_RECORDS="+strconv.Itoa(len(members)))
			var out strings.Builder
			cmd.Stdout, cmd.Stderr = &out, &out
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			for _, m := range members {
				if err := (room.Card{ID: "launch-" + m, PID: os.Getpid()}).RecordDispatch(cmd.Process.Pid, m); err != nil {
					t.Error(err)
				}
			}
			if err := cmd.Wait(); err != nil {
				t.Fatalf("%v\n%s", err, out.String())
			}
		})
	}
}
