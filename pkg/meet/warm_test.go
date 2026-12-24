//go:build !windows

package meet

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
)

// A deterministic local tool uses the same launch delay and answer for
// interactive and headless invocations. Measure to the first live answer,
// before the turn boundary, never to a delivery receipt or prompt echo.
func warmFixture(t *testing.T) *State {
	t.Helper()
	st := newRoom(t)
	nowFn = time.Now
	// The control sockets live below this folder. t.TempDir() on macOS leaves
	// too little of the 103 bytes a socket path may have.
	home, err := os.MkdirTemp(testTempRoot(), "ym")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Cleanup(func() { dropWarm(st.ID, "") })
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_MEET_READONLY", "1")
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	const script = `#!/bin/sh
echo start >> launches
sleep 0.75
mode="$1"
shift
if [ "$1" = "same" ]; then shift; fi
events=""
if [ "$1" = "--events" ]; then events="$2"; fi
reply(){
 echo "First piece of the answer"
 sleep 0.35
 echo "Last piece of the answer"
 if [ -n "$events" ]; then
 echo '{"type":"turn.end","data":{"status":"ok","text":"First piece of the answer. Last piece of the answer."}}' >> "$events"
 fi
}
# Like a real assistant, read the terminal byte by byte: in line mode macOS
# drops a line over 1024 bytes, and a room's question is longer than that.
if [ "$mode" = "interactive" ]; then stty -echo -icanon; fi
reply
if [ "$mode" = "interactive" ]; then
 while IFS= read -r line; do
 case "$line" in
 *"/quit"*|*"/exit"*) exit 0;;
 *"Current question: second"*) reply;;
 esac
 done
fi
`
	if err := os.WriteFile(filepath.Join(bin, "warmfixture"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	tool := fleet.Tool{Name: "warmfixture", Kind: fleet.ToolKindCLI, CLI: fleet.ToolCLI{Launch: fleet.ToolLaunch{Exec: "warmfixture single {prompt}", SteerExec: "warmfixture interactive {prompt}", EventsArg: "--events {path}"}}}
	if err := fleet.New().SaveTool(tool); err != nil {
		t.Fatal(err)
	}
	st.Participants = []string{"warmfixture"}
	st.TurnTimeout = "8s"
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestRoomFirstText(t *testing.T) {
	st := warmFixture(t)
	path, err := livePath(st.ID)
	if err != nil {
		t.Fatal(err)
	}
	tail := &lineTail{path: path}
	for _, q := range []string{"first", "second"} {
		start := time.Now()
		ev, err := Address(context.Background(), st.ID, "warmfixture", q)
		if err != nil || !strings.Contains(ev.Text, "Last piece") {
			t.Fatalf("%s: %v %+v", q, err, ev)
		}
		lines, err := readLive(tail)
		if err != nil {
			t.Fatal(err)
		}
		var first time.Time
		for _, line := range lines {
			if line.Kind == liveLine && strings.Contains(line.Text, "First piece") {
				first = line.TS
				break
			}
		}
		if first.IsZero() {
			t.Fatalf("missing live text: %+v", lines)
		}
		t.Logf("%s first reply text %v complete %v", q, first.Sub(start), time.Since(start))
		if time.Since(first) < 200*time.Millisecond {
			t.Error("reply was buffered until completion")
		}
	}
	data, err := os.ReadFile(filepath.Join(st.Cwd, "launches"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "start"); n != 1 {
		t.Fatalf("want one launch across both turns, got %d", n)
	}
}

func TestRoomWarmIsolation(t *testing.T) {
	first := warmFixture(t)
	tool, _ := fleet.New().Tool("warmfixture")
	tool.CLI.Launch.Exec = "warmfixture single {model} {prompt}"
	tool.CLI.Launch.SteerExec = "warmfixture interactive {model} {prompt}"
	if err := fleet.New().SaveTool(tool); err != nil {
		t.Fatal(err)
	}
	first.Participants = []string{"cedar", "birch"}
	for _, name := range first.Participants {
		if err := fleet.New().SaveAgent(fleet.Agent{Name: name, Tool: "warmfixture", Model: "same"}); err != nil {
			t.Fatal(err)
		}
	}
	other := *first
	other.ID = newID("Second room", time.Now())
	t.Cleanup(func() { dropWarm(other.ID, "") })
	sockets := map[string]bool{}
	for _, st := range []*State{first, &other} {
		if err := st.save(); err != nil {
			t.Fatal(err)
		}
		for _, name := range st.Participants {
			if ev, err := Address(context.Background(), st.ID, name, "first"); err != nil || !strings.Contains(ev.Text, "Last piece") {
				t.Fatalf("%s: %v %+v", name, err, ev)
			}
			entry, ok := warmSeats.Load(seatKey{st.ID, name})
			if !ok {
				t.Fatalf("missing session for %s in %s", name, st.ID)
			}
			sock := entry.(*warmSeat).session.CtlSock
			if sock == "" || sockets[sock] {
				t.Fatalf("shared or missing socket %q", sock)
			}
			sockets[sock] = true
		}
	}
	if err := Close(first.ID, first.Human); err != nil {
		t.Fatal(err)
	}
	for _, name := range first.Participants {
		if _, ok := warmSeats.Load(seatKey{first.ID, name}); ok {
			t.Fatal("closed room retained a session")
		}
		if v, ok := warmSeats.Load(seatKey{other.ID, name}); !ok || !v.(*warmSeat).session.Live() {
			t.Fatal("closing one room killed another room's session")
		}
	}
}
