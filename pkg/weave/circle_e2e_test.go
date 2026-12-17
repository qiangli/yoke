package weave

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/boundary"
	"github.com/qiangli/yoke/pkg/chatbuffer"
	"github.com/qiangli/yoke/pkg/contacts"
	"github.com/qiangli/yoke/pkg/dispatch"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
	"github.com/qiangli/yoke/pkg/social"
	"github.com/qiangli/yoke/pkg/social/card"
	"github.com/qiangli/yoke/pkg/standing"
	todopkg "github.com/qiangli/yoke/pkg/todo"
)

type fakeCircleWorker struct {
	dir     string
	deliver func(string, string) error
}

func (*fakeCircleWorker) Start(context.Context, dispatch.Agent) (agentpool.Session, error) {
	panic("unexpected warm start")
}
func (b *fakeCircleWorker) StartIn(_ context.Context, a dispatch.Agent, r agentpool.Request) (agentpool.Session, error) {
	b.dir = r.Workspace
	if err := b.deliver("fake-worker", r.Brief); err != nil {
		return agentpool.Session{}, err
	}
	return agentpool.Session{ID: "fake-worker", Agent: a}, nil
}
func (*fakeCircleWorker) Probe(context.Context, agentpool.Session) error { return nil }
func (*fakeCircleWorker) Stop(context.Context, agentpool.Session) error  { return nil }

func circleCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func circleWrite(t *testing.T, path string, v any) {
	b, e := json.Marshal(v)
	circleCheck(t, e)
	circleCheck(t, os.MkdirAll(filepath.Dir(path), 0700))
	circleCheck(t, os.WriteFile(path, b, 0600))
}

// A separate test process keeps the two outpost pairings, approval stores,
// signing keys and agent environments independent.
func TestCircleFixtureOutpost(t *testing.T) {
	dir := os.Getenv("S872_FIXTURE_DIR")
	if dir == "" {
		return
	}
	t.Setenv("BASHY_HOME", os.Getenv("XDG_CONFIG_HOME"))
	c := contacts.NewContactsCmd()
	c.SetArgs([]string{"sync"})
	circleCheck(t, c.Execute())
	links, e := circleLinks(dir)
	circleCheck(t, e)
	l := links[0]
	r, e := relayFor(l, true)
	circleCheck(t, e)
	b := &fakeCircleWorker{}
	free := 0.8
	pool := &agentpool.Pool{Dir: dir, Backend: b, Host: agentpool.Host{Measured: true, MemoryBytes: 8 << 30, DiskBytes: 8 << 30, CPU: 4}, Agents: []dispatch.Agent{{Name: "worker", Tool: "fixture", Model: "model", Band: 4, Quota: dispatch.Reading{Headroom: &free, Account: "private-account"}}}}
	h := circleHost{dir: dir, open: func(context.Context) (*agentpool.Pool, error) { return pool, nil }, approve: circleApproval}
	b.deliver = func(id, brief string) error {
		if id != "fake-worker" || !strings.Contains(brief, "push only") || b.dir == "" {
			return fmt.Errorf("invalid delivery")
		}
		gitIdent(t, b.dir)
		circleCheck(t, os.WriteFile(filepath.Join(b.dir, "feature"), []byte("review me"), 0600))
		gitRun(t, b.dir, "add", "feature")
		gitRun(t, b.dir, "commit", "-qm", "worker change")
		gitRun(t, b.dir, "push", "origin", "HEAD")
		return nil
	}
	go func() {
		for {
			reqs, _ := ask.PendingApprovals()
			for _, q := range reqs {
				if q.Approval.Source != ask.SourceGatewayMember {
					continue
				}
				verdict := ask.VerdictAllow
				if strings.Contains(strings.Join(q.Approval.Argv, " "), "DENY") {
					verdict = ask.VerdictDeny
				}
				if _, err := ask.ApplyRemote(ask.RemoteDirective{ID: rand.Text(), Approval: q.ID, Host: "fixture-bravo", Token: q.Approval.Token, Verdict: verdict, By: "person:bravo@fixture"}, ask.RemotePolicy{GatewayOwner: true, GatewayTask: q.Approval.Session, Approvers: []string{"person:bravo@fixture"}}); err != nil {
					fmt.Fprintln(os.Stderr, err)
					return
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	circleCheck(t, h.serve(t.Context(), r))
}

// TestGatewayAgentRendezvousCircle uses the Sprint 859 cloudboxfake pair,
// invitation, members-only cards and contacts sync. Its relay can see and
// redeliver ciphertext, but has neither owner's pairing or signing key.
func TestGatewayAgentRendezvousCircle(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	for _, k := range []string{"BASHY_SELF", "BASHY_INSTANCE", "BASHY_AGENT", "BASHY_PRINCIPAL", "WEAVE_STORY", "BASHY_API_KEY"} {
		t.Setenv(k, "")
	}
	for _, k := range []string{"HOME", "USERPROFILE", "BASHY_HOME", "XDG_CONFIG_HOME", "BASHY_COORD_DIR", "BASHY_SPRINT_DIR", "BASHY_ROOM_DIR", "BASHY_MEET_DIR", "BASHY_MB_DIR", "BASHY_ASK_DIR"} {
		t.Setenv(k, t.TempDir())
	}
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(os.Getenv("HOME"), ".config"))
	box := cloudboxfake.New(t)
	alpha, bravo := "alpha@"+"example.invalid", "bravo@"+"example.invalid"
	a, b := box.AddOwner(alpha), box.AddOwner(bravo)
	paired := box.PairHost(t, b, "fixture-bravo")
	caller := box.PairHost(t, a, "fixture-alpha")
	box.SeedProfile(alpha, social.Profile{ID: "alpha", Visibility: social.VisibilityMembers, Cards: map[string]card.Card{"team": {DisplayName: "Alpha"}}})
	entry := card.AgentEntry{Name: "agent:worker", Skills: []card.Skill{{Sentence: "bashy sprint show"}}, Terms: &card.Terms{Autonomous: "push only", Approval: "always", Response: "branch"}}
	box.SeedProfile(bravo, social.Profile{ID: "bravo", Visibility: social.VisibilityMembers, Cards: map[string]card.Card{"team": {Agents: []card.AgentEntry{entry}}}})
	member := func(token string) *boundary.Client {
		return &boundary.Client{BaseURL: box.URL(), Token: token, HTTP: box.Master.Client()}
	}
	raw, e := member(b).Do(ctx, "POST", "/api/v1/members", map[string]any{"email": alpha, "circle": "team", "notify": false})
	circleCheck(t, e)
	var inv struct{ Invitation struct{ ID string } }
	circleCheck(t, json.Unmarshal(raw, &inv))
	_, e = member(a).Do(ctx, "POST", boundary.InvitationPath(inv.Invitation.ID), map[string]string{"circle": "team"})
	circleCheck(t, e)
	var admitted atomic.Bool
	inbox := map[string]chan chatbuffer.Post{"agent@fixture-alpha": make(chan chatbuffer.Post, 16), "agent@fixture-bravo": make(chan chatbuffer.Post, 16)}
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		enc := json.NewEncoder(w)
		switch {
		case r.URL.Path == "/api/v1/hosts/self/grants":
			circle := "elsewhere"
			if admitted.Load() {
				circle = "team"
			}
			enc.Encode(map[string]any{"owner": bravo, "members": []map[string]string{{"email": alpha, "circle": circle}}, "apps": map[string]any{"bashy-mcp": []any{map[string]any{}}}})
		case strings.HasPrefix(r.URL.Path, "/api/v1/chat/circles/bravo/team/"):
			seat := map[string]string{"Bearer " + caller: "agent@fixture-alpha", "Bearer " + paired: "agent@fixture-bravo"}[r.Header.Get("Authorization")]
			if seat == "" {
				http.Error(w, "unpaired", 403)
				return
			}
			switch {
			case strings.HasSuffix(r.URL.Path, "/ack"):
				enc.Encode(struct{}{})
			case strings.HasSuffix(r.URL.Path, "/posts"):
				var p chatbuffer.Post
				if json.NewDecoder(r.Body).Decode(&p) != nil || len(p.To) != 1 || p.From != seat || strings.Contains(string(p.Envelope), "push only") {
					http.Error(w, "bad envelope", 400)
					return
				}
				inbox[p.To[0]] <- p
				enc.Encode(chatbuffer.PostResult{ID: p.ID})
			default:
				select {
				case p := <-inbox[seat]:
					enc.Encode(chatbuffer.Result{Posts: []chatbuffer.Post{p}})
				case <-r.Context().Done():
				case <-time.After(time.Second):
					enc.Encode(chatbuffer.Result{})
				}
			}
		default:
			box.Master.Config.Handler.ServeHTTP(w, r)
		}
	}))
	defer hub.Close()
	pair := func(config, host, email, token string) {
		for _, d := range []string{"matrix", "outpost"} {
			circleWrite(t, filepath.Join(config, d, "agent.json"), map[string]any{"cloudbox": map[string]string{"host": host, "owner_email": email, "portal_url": hub.URL, "token": token}})
		}
	}
	pair(os.Getenv("XDG_CONFIG_HOME"), "fixture-alpha", alpha, caller)
	t.Setenv("BASHY_CLOUDBOX_URL", hub.URL)
	t.Setenv("BASHY_FLEET_TOKEN", a)
	hostHome := t.TempDir()
	circleCheck(t, os.WriteFile(filepath.Join(hostHome, "approve-rules.yaml"), []byte("rules:\n  - id: circle-build\n    match: {kind: approval, labels: [pool-lease, circle:team, binding:worker]}\n    allow: approve\n"), 0600))
	pair(hostHome, "fixture-bravo", bravo, paired)
	root := mustStoryRoot(t)
	gitIdent(t, root)
	gitRun(t, root, "commit", "--allow-empty", "-qm", "initial")
	private := make([]byte, 32)
	_, e = rand.Read(private)
	circleCheck(t, e)
	l := circleLink{Host: "fixture-alpha", PeerHost: "fixture-bravo", Self: "alpha", Peer: "bravo", Circle: "team", Secret: base64.StdEncoding.EncodeToString(private)}
	dir := t.TempDir()
	circleWrite(t, filepath.Join(dir, "circles.json"), []circleLink{l})
	remote := t.TempDir()
	host := circleLink{Host: "fixture-bravo", PeerHost: "fixture-alpha", Self: "bravo", Peer: "alpha", Circle: "team", Secret: l.Secret, Email: alpha, Repo: root, Share: true}
	circleWrite(t, filepath.Join(remote, "circles.json"), []circleLink{host})
	circleWrite(t, filepath.Join(remote, "settings.json"), agentpool.Settings{Yolo: true, Bindings: []string{"worker"}, Vendors: map[string]agentpool.Bounds{"fixture": {Max: 1}}, Total: 1, CPU: 1, MemoryBytes: 1 << 20, DiskBytes: 1 << 20})
	proc := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCircleFixtureOutpost$")
	proc.Env = append(os.Environ(), "BASHY_HOME="+hostHome, "XDG_CONFIG_HOME="+hostHome, "BASHY_FLEET_TOKEN="+b, "BASHY_ASK_DIR="+t.TempDir(), "S872_FIXTURE_DIR="+remote)
	proc.Stdout = os.Stderr
	proc.Stderr = os.Stderr
	circleCheck(t, proc.Start())
	defer func() { cancel(); _ = proc.Wait() }()
	r, e := relayFor(l, false)
	circleCheck(t, e)
	fetch := func() circleMessage { v, e := r.call(ctx, circleMessage{Op: "offers"}); circleCheck(t, e); return v }
	if _, e = r.call(ctx, circleMessage{Op: "offers"}); e == nil || !strings.Contains(e.Error(), "not an admitted") {
		t.Fatal(e)
	}
	admitted.Store(true)
	offers := fetch().Offers
	if len(offers) != 1 || offers[0].Terms != *entry.Terms || *offers[0].Headroom != 0.8 {
		t.Fatal(offers)
	}
	ruleFile := filepath.Join(hostHome, "approve-rules.yaml")
	rule, e := os.ReadFile(ruleFile)
	circleCheck(t, e)
	circleCheck(t, os.WriteFile(ruleFile, []byte("rules: []"), 0600))
	if _, e = r.call(ctx, circleMessage{Op: "lease", Story: "x", Sprint: 1, Offer: offers[0], Brief: "no rule"}); e == nil || !strings.Contains(e.Error(), "rule refused") {
		t.Fatal(e)
	}
	circleCheck(t, os.WriteFile(ruleFile, rule, 0600))
	changed := offers[0]
	changed.Terms.Approval = "never"
	if _, e = r.call(ctx, circleMessage{Op: "lease", Story: "x", Sprint: 1, Offer: changed, Brief: "change terms"}); e == nil || !strings.Contains(e.Error(), "terms changed") {
		t.Fatal(e)
	}
	host.Share = false
	circleWrite(t, filepath.Join(remote, "circles.json"), []circleLink{host})
	if _, e = r.call(ctx, circleMessage{Op: "offers"}); e == nil || !strings.Contains(e.Error(), "sharing disabled") {
		t.Fatal(e)
	}
	host.Share = true
	circleWrite(t, filepath.Join(remote, "circles.json"), []circleLink{host})
	if _, e = r.call(ctx, circleMessage{Op: "lease", Story: "x", Sprint: 1, Offer: offers[0], Brief: "read a host secret"}); e == nil || !strings.Contains(e.Error(), "privileged circle brief refused") {
		t.Fatal(e)
	}
	if _, e = r.call(ctx, circleMessage{Op: "lease", Story: "x", Sprint: 1, Offer: offers[0], Brief: "DENY"}); e == nil || !strings.Contains(e.Error(), "denied") {
		t.Fatal(e)
	}
	if dirs, _ := filepath.Glob(filepath.Join(remote, "worker-*")); len(dirs) != 0 {
		t.Fatal("unauthorized clone", dirs)
	}
	t.Setenv("WEAVE_CONDUCTOR", "planner")
	seedLiveAgent(t, "planner")
	circleCheck(t, fleetCatalog().SaveTool(fleet.Tool{Name: "fixture"}))

	run := func(args ...string) {
		t.Helper()
		if args[0] == "add" {
			args = append(args, "--primary-goal", "deliver the fixture outcome", "--spec", "docs/test-plan.md")
		}
		cmd := NewSprintCmd(WithSprintPool(func(context.Context) (*agentpool.Pool, error) { return &agentpool.Pool{Dir: dir}, nil }))
		var buf bytes.Buffer
		cmd.SetOut(&buf)
		cmd.SetErr(&buf)
		cmd.SetArgs(args)
		if err := cmd.ExecuteContext(ctx); err != nil {
			t.Fatalf("%v: %v %s", args, err, buf.String())
		}
	}
	run("add", "circle")
	run("start", "1", "--owner", "planner")
	store := todopkg.RepoStore(root)
	it, e := todopkg.Add(store, "work", "", "p0", nil, "", "")
	circleCheck(t, e)
	it.Sprint = 1
	markStoryReady(it) // prepared; dispatch requires it only on a require:prepared sprint
	_, e = store.Save(it)
	circleCheck(t, e)
	run("track", "1")

	run("handoff", "1", "--to", "band:L4", "--circle", "team", "--todo", it.ID, "--reviewer", "planner", "-m", "add feature")
	s, e := sprintOwnerSnapshot(1)
	circleCheck(t, e)
	ticket, e := readTicket(dir, s.PoolLease)
	circleCheck(t, e)
	if len(fetch().Offers) != 0 {
		t.Fatal("full pool advertised")
	}
	branch := ticket.Job.Branch
	if out, e := execCommandForTest("git", "-C", root, "show", branch+":feature"); e != nil || strings.TrimSpace(string(out)) != "review me" {
		t.Fatal(out, e)
	}
	run("take", "1", "--owner", "planner")
	run("submit", "1", it.ID, "--as", "fake-worker@bravo", "-m", "pushed "+branch)
	joinReviewSession(t, "planner")
	run("review-result", "1", "--story", it.ID, "--verdict", "approve")
	run("accept", "1", it.ID, "--points", "2", "-m", "reviewed "+branch)
	gitRun(t, root, "add", "docs/todo")
	gitRun(t, root, "commit", "-qm", "review")
	run("end", "1", "--no-scorecard")
	if len(fetch().Offers) != 1 {
		t.Fatal("worker not recycled")
	}
	for _, d := range []string{dir, remote} {
		raw, e := os.ReadFile(circlePath(d, "standing", ticket.Job.Lease))
		circleCheck(t, e)
		var record standing.Record
		circleCheck(t, json.Unmarshal(raw, &record))
		circleCheck(t, record.Verify())
		if !ticket.matches(record.Work) {
			t.Fatal(record)
		}
	}
}
