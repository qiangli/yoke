package weave

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/qiangli/yoke/pkg/bus"
)

const recordEcho = "TEST_GATEWAY_RECORD_ECHO"

// recordEchoBashy stands in for the gate: it prints the record it proves at
// its parent (the conductor under test), or nothing.
func recordEchoBashy(t *testing.T, dir string) {
	t.Helper()
	script := "#!/bin/sh\n" + recordEcho + "=1 exec '" + os.Args[0] + "' -test.run='^TestGatewayRecordEchoChild$'\n"
	if err := os.WriteFile(filepath.Join(dir, "bashy"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
}

func TestGatewayRecordEchoChild(t *testing.T) {
	if os.Getenv(recordEcho) == "" {
		t.Skip("child half of recordEchoBashy")
	}
	if os.Getenv(bus.GatewayRecordFDEnv) == "3" {
		if r, ok := bus.ProveGatewayParent(os.NewFile(3, "record"), true); ok {
			_ = json.NewEncoder(os.Stdout).Encode(r)
		}
	}
	os.Exit(0)
}

// A task file in the outbox is local data any program of the user can write.
// Replaying its owed acknowledgement must not name the owner unless the hub
// itself answers with that same event; a hub that only accepts the ack is not
// such an answer.
func TestGatewayReplayedTaskFileNeedsHubEvent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	isolateGateway(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BASHY_HOME", t.TempDir())
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	recordEchoBashy(t, bin)
	const owner = "owner@example.test"
	for _, tc := range []struct {
		name       string
		hubHasIt   bool
		hubAltered bool
		wantOwner  bool
	}{
		{"made-up file", false, false, false},
		{"file differs from the hub", true, true, false},
		{"restart with the ack owed", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			key := "key-" + uuid.NewString()
			d := gatewayDirective{Verb: "run", Host: sessionHostName(), IdempotencyKey: key}
			d.TaskID = uuid.NewSHA1(uuid.NameSpaceURL, []byte("cloudbox:mcp:task:"+owner+":"+key)).String()
			d.Args.Argv = []string{"sprint", "show", "1"}
			d.Args.Client = "Dots"
			data, _ := json.Marshal(d)
			ev := Event{ID: gatewayStampID(owner, key), Author: owner, Kind: "directive", Detail: data, Created: time.Now().UTC()}
			hub := &directiveMockSessionClient{eventsByCursor: map[string]EventsResponse{}}
			if tc.hubHasIt {
				onHub := ev
				if tc.hubAltered {
					alt := d
					alt.Args.Argv = []string{"sprint", "show", "2"}
					onHub.Detail, _ = json.Marshal(alt)
				}
				hub.eventsByCursor[""] = EventsResponse{Events: []Event{onHub}}
			}
			if err := os.MkdirAll(filepath.Join(dir, "gateway-tasks"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := writeGatewayRecord(gatewayRecordPath(dir, key), gatewayTaskRecord{TaskID: d.TaskID, State: "queued", AckOwed: &ev}); err != nil {
				t.Fatal(err)
			}
			g := newOwnerGatewayTestConductor(&gatewayTestClient{directiveMockSessionClient: hub}, dir)
			g.plan = func(context.Context, gatewayDirective) (gatewayPlanInfo, string, int) {
				return gatewayPlanInfo{Group: "audit"}, "", 0
			}
			g.workdir = dir
			if err := g.flushOutbox(t.Context()); err != nil {
				t.Fatal(err)
			}
			g.wg.Wait()
			r, err := readGatewayRecord(gatewayRecordPath(dir, key))
			if err != nil || r.Result == nil {
				t.Fatalf("%+v %v", r, err)
			}
			var got struct{ Owner string }
			_ = json.Unmarshal([]byte(r.Result.Text), &got)
			if tc.wantOwner && got.Owner != owner {
				t.Errorf("hub confirmed the event but no owner reached the gate: %q", r.Result.Text)
			}
			if !tc.wantOwner && r.Result.Text != "" {
				t.Errorf("owner named from a local file: %q", r.Result.Text)
			}
		})
	}
}

// Approve, cancel, say and the Today tools never leave an owed
// acknowledgement in a task file, so a file carrying one is made up.
func TestGatewayReplayedTaskFileSkipsOwnerVerbs(t *testing.T) {
	isolateGateway(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BASHY_HOME", t.TempDir())
	const owner = "owner@example.test"
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "gateway-tasks"), 0o700); err != nil {
		t.Fatal(err)
	}
	key := "approve-" + uuid.NewString()
	d := gatewayDirective{Verb: "approve", Host: sessionHostName(), IdempotencyKey: key}
	d.TaskID = uuid.NewSHA1(uuid.NameSpaceURL, []byte("cloudbox:mcp:task:"+owner+":"+key)).String()
	data, _ := json.Marshal(d)
	ev := Event{ID: gatewayStampID(owner, key), Author: owner, Kind: "directive", Detail: data, Created: time.Now().UTC()}
	if err := writeGatewayRecord(gatewayRecordPath(dir, key), gatewayTaskRecord{TaskID: d.TaskID, State: "queued", AckOwed: &ev}); err != nil {
		t.Fatal(err)
	}
	c := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}}
	g := newOwnerGatewayTestConductor(c, dir)
	_ = g.flushOutbox(t.Context())
	g.wg.Wait()
	if got := c.snapshot(); len(got) != 0 {
		t.Errorf("a made-up approve reached the hub as acted on: %+v", got)
	}
}
