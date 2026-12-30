package weave

import (
	"encoding/json"
	"fmt"
	"github.com/google/uuid"
	"github.com/qiangli/yoke/pkg/meet"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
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
	return Event{Kind: "directive", Created: time.Now(), Author: "paired", ID: uuid.NewSHA1(uuid.NameSpaceURL, []byte("cloudbox:mcp:directive:paired:"+d.TaskID)).String()}, d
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
	for _, op := range []string{"read", "sprint", "team"} {
		t.Run(op, func(t *testing.T) { testHostedTodayDrain(t, op) })
	}
}

func testHostedTodayDrain(t *testing.T, op string) {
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
	d.Args.Today.Op = op
	ev.Detail, _ = json.Marshal(d)
	if d.Args.Today.IsBoardRead() {
		var envelope map[string]any
		if err := json.Unmarshal(ev.Detail, &envelope); err != nil {
			t.Fatal(err)
		}
		args := map[string]any{"tool": "today_chat", "today": d.Args.Today, "text": ""}
		envelope["args"] = args
		ev.Detail, _ = json.Marshal(envelope)
		if validTodayDirective(ev, d, "paired") {
			t.Fatal("extra gateway argument accepted")
		}
		delete(args, "text")
		ev.Detail, _ = json.Marshal(envelope)
	}
	client := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}}
	g, count, _ := newDrainTestConductor(client, t.TempDir())
	stub := &drainFetchStub{batches: [][]outpostGatewayRequest{{{TaskID: d.TaskID, Event: ev}}, {}}}
	r, err := drainGatewayRequests(t.Context(), DrainOptions{Limit: 5}, g, stub.fetch)
	if err != nil || *count != 0 || r.Ran != 1 {
		t.Fatal(r, err)
	}
	events := client.snapshot()
	want := map[string]string{"read": "messages", "team": "members", "sprint": "sprints"}[op]
	if len(events) != 1 || events[0].Kind != "result" || !strings.Contains(string(events[0].Detail), want) {
		t.Fatal(events)
	}
	if _, err := os.Stat(gatewayRecordPath(g.dir, d.TaskID)); !os.IsNotExist(err) {
		t.Fatal("durable gateway record")
	}
}

// An attachment has no generic task runner. It may only deliver chat
// for the name and owner recorded in this machine's own pairing.
func TestHostedTodayAttachment(t *testing.T) {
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
	ev, d := hostedPair()
	d.Host = "attached"
	ev.Kind = "directive"
	ev.Detail, _ = json.Marshal(d)
	var results atomic.Int32
	var revoked atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("wrong credential")
			w.WriteHeader(403)
			return
		}
		switch r.URL.Path {
		case "/api/v1/hosts/self/grants":
			if revoked.Load() {
				w.WriteHeader(403)
				return
			}
			fmt.Fprint(w, `{"owner":"paired"}`)
		case "/api/v1/outpost/requests":
			if r.URL.Query().Get("today_chat") != "1" {
				t.Error("general fetch")
			}
			other := d
			other.Host = "other"
			changed := ev
			changed.Detail, _ = json.Marshal(other)
			json.NewEncoder(w).Encode(map[string]any{"requests": []outpostGatewayRequest{{TaskID: d.TaskID, Event: changed}, drainReq("ordinary", "ordinary", "status"), {TaskID: d.TaskID, Event: ev}}})
		case "/api/v1/tasks/" + d.TaskID + "/events":
			results.Add(1)
			fmt.Fprint(w, "{}")
		default:
			t.Error(r.URL.Path)
			w.WriteHeader(403)
		}
	}))
	defer srv.Close()
	if err := os.WriteFile(filepath.Join(dir, "agent.json"), []byte(`{"cloudbox":{"owner_email":"paired"},"attachments":[{"satellite_id":"fixture","endpoint":"`+srv.URL+`","token":"fixture","host":"attached"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := DrainAttachedToday(t.Context(), srv.URL, "fixture", "attached"); err != nil || results.Load() != 1 {
		t.Fatal(err, results.Load())
	}
	revoked.Store(true)
	if err := DrainAttachedToday(t.Context(), srv.URL, "fixture", "attached"); err == nil || results.Load() != 1 {
		t.Fatal("access removed on this computer", err, results.Load())
	}
}
