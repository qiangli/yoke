package weave

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2aclient/agentcard"
	"github.com/google/uuid"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/herald"
	"github.com/qiangli/yoke/pkg/social"
)

func TestGatewayContactsReachApproval(t *testing.T) {
	for _, decision := range []string{"approve", "deny"} {
		t.Run(decision, func(t *testing.T) {
			isolateGateway(t)
			gatewayApprovalWait = 5 * time.Second
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			const owner = "owner@" + "example.invalid"
			const key = "register-contact"
			config := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", config)
			dir := filepath.Join(config, "outpost")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "agent.json"),
				[]byte(`{"cloudbox":{"owner_email":"`+owner+`"}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			event := func(author string) Event {
				task := uuid.NewSHA1(uuid.NameSpaceURL, []byte("cloudbox:mcp:task:"+author+":"+key)).String()
				d := gatewayDirective{Verb: "run", TaskID: task, IdempotencyKey: key, Host: sessionHostName()}
				d.Args.Tool = GatewayContactsReachTool
				d.Args.Argv = []string{"contacts", "reach", "--json", "--herald", "--", "Example Contact"}
				body, err := json.Marshal(d)
				if err != nil {
					t.Fatal(err)
				}
				id := uuid.NewSHA1(uuid.NameSpaceURL, []byte("cloudbox:mcp:directive:"+author+":"+key)).String()
				return Event{ID: id, Author: author, Kind: "directive", Detail: body}
			}
			ev := event(owner)
			var d gatewayDirective
			if err := json.Unmarshal(ev.Detail, &d); err != nil {
				t.Fatal(err)
			}
			c := &gatewayTestClient{
				directiveMockSessionClient: &directiveMockSessionClient{},
				tasks:                      []TaskSummary{{ID: d.TaskID, Owner: owner}},
			}
			g := newOwnerGatewayTestConductor(c, t.TempDir())
			executions := make(chan gatewayDirective, 2)
			g.execute = func(_ context.Context, d gatewayDirective) (string, int, bool) {
				executions <- d
				return "registered", 0, true
			}
			foreign := event("member@" + "example.invalid")
			foreignTask := uuid.NewSHA1(uuid.NameSpaceURL, []byte("cloudbox:mcp:task:"+foreign.Author+":"+key)).String()
			for _, rejected := range []struct {
				task string
				ev   Event
			}{{d.TaskID, Event{ID: uuid.NewString(), Author: owner, Detail: ev.Detail}}, {foreignTask, foreign}} {
				if err := g.apply(ctx, rejected.task, rejected.ev); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(gatewayRecordPath(g.dir, key)); !os.IsNotExist(err) {
					t.Fatalf("unauthorized directive claimed the task: %v", err)
				}
			}
			if err := g.apply(ctx, d.TaskID, ev); err != nil {
				t.Fatal(err)
			}
			waitGatewayState(t, g, key, "needs-approval")
			r, err := readGatewayRecord(gatewayRecordPath(g.dir, key))
			if err != nil || r.ApprovalID == "" || r.Digest != ask.GatewayDigest(d.Args.Argv, d.Host, d.TaskID) {
				t.Fatalf("write was not bound to its approval: %+v, %v", r, err)
			}
			if len(executions) != 0 {
				t.Fatal("write executed before approval")
			}
			approval := gatewayApproveEvent(t, "decision", d.TaskID, key, d.Host, r.ApprovalID, r.Digest, decision, owner)
			if err := g.apply(ctx, d.TaskID, approval); err != nil {
				t.Fatal(err)
			}
			g.wg.Wait()
			if err := g.apply(ctx, d.TaskID, ev); err != nil {
				t.Fatal(err)
			}
			g.wg.Wait()
			want := 0
			if decision == "approve" {
				want = 1
			}
			if len(executions) != want {
				t.Fatalf("executions after %s and replay = %d, want %d", decision, len(executions), want)
			}
		})
	}
}

func TestGatewayContactsReachRejectsUnboundArguments(t *testing.T) {
	d := gatewayDirective{Verb: "run"}
	d.Args.Tool = GatewayContactsReachTool
	for _, argv := range [][]string{
		{"contacts", "reach", "--json", "--", "Example"},
		{"contacts", "reach", "--json", "--herald", "--master", "Example"},
		{"herald", "add", "--json", "--herald", "--", "Example"},
		{"contacts", "reach", "--json", "--herald", "--", ""},
	} {
		d.Args.Argv = argv
		if _, _, err := gatewayRunEffects(d); err == nil {
			t.Errorf("accepted invalid arguments %q", argv)
		}
	}
}

func TestGatewayContactsReachChecksScopeAfterApproval(t *testing.T) {
	isolateGateway(t)
	t.Setenv("BASHY_AGENT", "conductor")
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_FLEET_DIR", t.TempDir())
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"name":"Steward"}`)
	}))
	defer server.Close()
	oldResolver := agentcard.DefaultResolver
	agentcard.DefaultResolver = agentcard.NewResolver(server.Client())
	t.Cleanup(func() { agentcard.DefaultResolver = oldResolver })
	cardURL := server.URL + "/roles/steward"
	const id = "p-contact"
	store, _, _, err := book.Connection("", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(func(cached *book.Book) error {
		cached.Cards[id] = social.View{ID: id, Card: social.Card{Agents: []social.AgentEntry{{
			Name: "@steward", A2ACardURL: cardURL,
		}}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	argv := []string{"contacts", "reach", "--json", "--herald", "--", id}
	peer := book.HeraldPeerName(id, "@steward")
	out, code, _ := executeGatewayContactsReach(context.Background(), argv)
	if code == 0 || !strings.Contains(out, "'mcp' reach 'p-contact'") {
		t.Fatalf("unscoped gateway reach: %d, %s", code, out)
	}
	if _, err := herald.NewBook("").Get(peer); err == nil {
		t.Fatal("refused gateway invocation wrote the address book")
	}
	if err := book.SetRule(book.Rule{Agent: book.GatewayAgent, Action: book.Reach, Target: id, Allow: true}); err != nil {
		t.Fatal(err)
	}
	if out, code, _ := executeGatewayContactsReach(context.Background(), argv); code != 0 || !strings.Contains(out, peer) {
		t.Fatalf("scoped gateway reach: %d, %s", code, out)
	}
}
