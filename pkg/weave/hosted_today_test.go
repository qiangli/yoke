package weave

import (
	"encoding/json"
	"github.com/google/uuid"
	"github.com/qiangli/yoke/pkg/meet"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func hostedPair() (Event, gatewayDirective) {
	id := uuid.New()
	id[6] = 0x80
	id[7] = 0x74
	d := gatewayDirective{TaskID: id.String(), IdempotencyKey: id.String(), Verb: "run", Host: sessionHostName()}
	d.Args.Tool = "today_chat"
	d.Args.Today = &meet.TodayRequest{Op: "read"}
	return Event{Created: time.Now(), Author: "paired", ID: uuid.NewSHA1(uuid.NameSpaceURL, []byte("cloudbox:mcp:directive:paired:"+d.TaskID)).String()}, d
}
func TestHostedTodayOwner(t *testing.T) {
	ev, d := hostedPair()
	for _, op := range []string{"list", "read", "send"} {
		d.Args.Today.Op = op
		if op == "send" {
			d.Args.Today.ID = "abc"
			d.Args.Today.Seat = "assistant"
			d.Args.Today.Text = "--help"
		}
		if !validTodayDirective(ev, d, "paired") {
			t.Fatal(op)
		}
	}
}
func TestHostedTodayReject(t *testing.T) {
	for i := range 9 {
		ev, d := hostedPair()
		owner := "paired"
		switch i {
		case 0:
			owner = "other"
		case 1:
			ev.ID = uuid.NewString()
		case 2:
			d.TaskID = uuid.NewString()
		case 3:
			d.Args.Argv = []string{"run"}
		case 4:
			d.Args.Today.Op = "approve"
		case 5:
			ev.Created = time.Now().Add(-time.Minute)
		case 6:
			d.Args.Today = nil
		case 7:
			d.Verb = "say"
		case 8:
			owner = ""
		}
		if validTodayDirective(ev, d, owner) {
			t.Fatal(i)
		}
	}
}

func TestHostedTodayDrain(t *testing.T) {
	isolateGateway(t)
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	t.Setenv("BASHY_SPRINT_DIR", t.TempDir())
	dir := filepath.Join(config, "outpost")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agent.json"), []byte(`{"cloudbox":{"owner_email":"paired"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	ev, d := hostedPair()
	ev.Kind = "directive"
	ev.Detail, _ = json.Marshal(d)
	client := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}}
	g, count, _ := newDrainTestConductor(client, t.TempDir())
	stub := &drainFetchStub{batches: [][]outpostGatewayRequest{{{TaskID: d.TaskID, Event: ev}}, {}}}
	r, err := drainGatewayRequests(t.Context(), DrainOptions{Limit: 5}, g, stub.fetch)
	if err != nil || *count != 0 || r.Ran != 1 {
		t.Fatal(r, err)
	}
	events := client.snapshot()
	if len(events) != 1 || events[0].Kind != "result" || !strings.Contains(string(events[0].Detail), "messages") {
		t.Fatal(events)
	}
	if _, err := os.Stat(gatewayRecordPath(g.dir, d.TaskID)); !os.IsNotExist(err) {
		t.Fatal("durable gateway record")
	}
}
