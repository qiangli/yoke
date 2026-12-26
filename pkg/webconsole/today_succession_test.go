//go:build !windows

package webconsole

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/dispatch"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/todo"
	"github.com/qiangli/yoke/pkg/weave"
)

// Three stand-ins use the same CLI, store, session proof and PTY as a
// manager, the retiring reviewer and the session launched by the owner.
func TestSuccessionStandIn(t *testing.T) {
	name := os.Getenv("SUCCESSION_SEAT")
	if name == "" {
		return
	}
	var env map[string]string
	if err := json.Unmarshal([]byte(os.Getenv("SUCCESSION_ENV")), &env); err != nil {
		t.Fatal(err)
	}
	for k, v := range env {
		t.Setenv(k, v)
	}
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(env["HOME"], ".config"))
	bus.FleetNames = func() []string { return []string{"first", "builder", "successor"} }
	t.Setenv("WEAVE_CONDUCTOR", name)
	t.Setenv("BASHY_AGENT", name)
	if err := fleet.New().SaveAgent(fleet.Agent{Name: name, Tool: "claude", Model: "secret-model-1"}); err != nil {
		t.Fatal(err)
	}
	root, _ := os.Getwd()
	if root != env["SUCCESSION_ROOT"] {
		t.Fatal("incorrect launch directory", root)
	}
	if err := room.Join(room.Card{ID: name, Nick: name, PID: os.Getpid(), Mode: "interactive", Tool: "fixture", Role: "conductor", CtlSock: os.Getenv("SUCCESSION_SOCKET"), Caps: []string{room.CapInboxDelivery}}); err != nil {
		t.Fatal(err)
	}
	defer room.Leave(name)
	dual := env["TWO_CARDS"] == "yes"
	if dual && name == "successor" {
		const id = "instance:00000000-0000-4000-8000-000000000001"
		if err := room.ClaimSession(room.Card{ID: id, PID: os.Getpid(), OwnerPID: os.Getpid(), SessionClaim: "fixture", Tool: "fixture", Mode: "interactive", Joined: time.Now().Add(time.Second).UTC().Format(time.RFC3339Nano)}); err != nil {
			t.Fatal(err)
		}
		defer room.ReleaseSession(id, "fixture")
	}
	run := func(args ...string) string {
		t.Helper()
		cmd := weave.NewSprintCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("%v %v %.900s", args, err, out.String())
		}
		return out.String()
	}
	signal := func(file, value string) {
		if err := os.WriteFile(file, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	wait := func(file string) string {
		for end := time.Now().Add(32 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if b, err := os.ReadFile(file); err == nil && len(b) > 0 {
				return string(b)
			}
		}
		t.Fatal("missing", file)
		return ""
	}
	create := func(n string) string {
		plan := "docs/plan-" + n + ".md"
		signal(plan, "Prepare the delivery and send the result for acceptance.")
		run("add", "wave "+n, "--spec", plan, "--primary-goal", "deliver wave", "--acceptance", "review delivery")
		run("start", n, "--owner", name, "--for", "1h")
		run("track", n)
		store := todo.RepoStore(root)
		it, err := todo.Add(store, "wave "+n, "", "p0", nil, "", "")
		if err != nil {
			t.Fatal(err)
		}
		it.Sprint = int64(n[0] - '0')
		if _, err := store.Save(it); err != nil {
			t.Fatal(err)
		}
		run("handoff", n, "--to", "builder", "--reviewer", name, "-m", "work on "+it.ID)
		return it.ID
	}
	switch name {
	case "first":
		wait("worker-ready")
		signal("one", create("1"))
		wait("taken")
		signal("two", create("2"))
		wait("parked")
		wait("launched")
		run("transfer", "--to", "yara-tm", "--brief", "Open wave one, decided plan, waiting for delivery")
		signal("offered", "ok")
	case "builder":
		signal("worker-ready", "ok")
		id := wait("one")
		run("take", "1", "--owner", name)
		run("claim", "1", id, "--owner", name)
		signal("taken", "ok")
		wait("two")
		run("take", "2", "--owner", name)
		run("abort", "2")
		signal("parked", "ok")
		wait("confirmed")
		run("submit", "1", id, "--as", name, "-m", "submitted to successor")
		wait("three")
		run("take", "3", "--owner", name)
		signal("working", "ok")
	case "successor":
		wait("offered")
		posts, err := bus.Posts()
		if err != nil {
			t.Fatal(err)
		}
		var id string
		for _, p := range posts {
			if strings.Contains(p.Body, "Open wave one") && strings.Contains(p.Body, "#1, #2") {
				_, rest, ok := strings.Cut(p.Body, "--confirm ")
				if ok {
					id = strings.TrimSuffix(strings.Fields(rest)[0], ".")
				}
			}
		}
		if id == "" {
			t.Fatal("missing supervision brief")
		}
		reader := bufio.NewReader(os.Stdin)
		brief, e := reader.ReadString('\n')
		if e != nil || !strings.Contains(brief, id) {
			t.Fatal(brief, e)
		}
		wait("read")
		run("transfer", "--confirm", id)
		tell := func(args ...string) {
			t.Helper()
			cmd := meet.NewMeetCmd()
			var out bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			cmd.SetArgs(append([]string{"dm", "assistant"}, args...))
			var result struct{ OK bool }
			if err := cmd.Execute(); err != nil || json.Unmarshal(out.Bytes(), &result) != nil || !result.OK {
				t.Fatalf("assistant %v: %v %.400s", args, err, out.String())
			}
		}
		if dual {
			if !strings.Contains(brief, "assistant say --json") {
				t.Fatal("missing say in brief")
			}
			tell("say", "--json", "--", "Ready for a new wave")
			if _, err := chat.Steer("builder", "", "verify handover"); err != nil {
				t.Fatal(err)
			}
		}
		signal("confirmed", "ok")
		line, err := reader.ReadString('\n')
		for err == nil && !strings.Contains(line, "Owner mail") {
			line, err = reader.ReadString('\n')
		}
		if err != nil || !strings.Contains(line, "Owner mail for supervisor:1.") || !strings.Contains(line, "Start another sprint") {
			t.Fatal(line, err)
		}
		if dual {
			tell("reply", "wave", "--json", "--", "Starting the next wave")
			tell("reply", "wave", "--json", "--", "Preparing assignments")
		}
		signal("three", create("3"))
		wait("working")
		posts, err = bus.Posts()
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range posts {
			if strings.Contains(p.Body, "builder submitted "+wait("one")) && p.To == name {
				if dual {
					run("transfer", "--to", "silas-tm", "--brief", "review completed wave")
				}
				signal("verified", "ok")
				wait("finish")
				return
			}
		}
		t.Fatal("missing submission")
	}
	wait("finish")
}

// Simulate an older inventory or queue writer between handoff steps. Keep
// all unrelated fields byte-accurate, including large fencing counters.
func legacyTodayWrite(t *testing.T, dir, file, lock, collection string) {
	t.Helper()
	held, err := lockfile.AcquireWithin(filepath.Join(dir, lock), 5*time.Second, lockfile.Holder{Intent: "legacy writer"})
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	path := filepath.Join(dir, file)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	type row map[string]json.RawMessage
	var data row
	var rows []row
	if json.Unmarshal(b, &data) != nil || json.Unmarshal(data[collection], &rows) != nil {
		t.Fatal("missing", collection)
	}
	for _, entry := range rows {
		for _, k := range []string{"reviewer_session", "reviewer_start", "assigned_manager", "review_offer"} {
			delete(entry, k)
		}
		if r, ok := entry["request"]; ok {
			var req row
			if err := json.Unmarshal(r, &req); err != nil {
				t.Fatal(err)
			}
			delete(req, "today")
			entry["request"], _ = json.Marshal(req)
		}
	}
	data[collection], _ = json.Marshal(rows)
	b, err = json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path+".legacy", b, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(path+".legacy", path); err != nil {
		t.Fatal(err)
	}
}

func TestTodayTwoCardSuccession(t *testing.T) {
	testTodaySuccession(t, false, true)
}
func TestTodaySuccession(t *testing.T)      { testTodaySuccession(t, false, false) }
func TestTodayRetrySuccession(t *testing.T) { testTodaySuccession(t, true, false) }

func testTodaySuccession(t *testing.T, retry, dual bool) {
	h, _, owner, p := setupTeamTestEnv(t)
	if _, err := p.Bind(t.Context(), "yara-tm"); err != nil {
		t.Fatal(err)
	}
	home := os.Getenv("BASHY_HOME")
	dir := filepath.Join(os.Getenv("HOME"), ".config", "bashy", "agents")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"first", "successor", "builder"} {
		if err := os.WriteFile(filepath.Join(dir, name+".yaml"), []byte("name: "+name+"\nkind: agent\ntool: claude\nmodel: opus5\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, k := range []string{"BASHY_SPRINT_DIR", "BASHY_ROOM_DIR", "BASHY_MB_DIR", "BASHY_ASK_DIR", "BASHY_MEET_DIR", "BASHY_COORD_DIR", "BASHY_AGENT_MEMORY_DIR"} {
		t.Setenv(k, filepath.Join(home, k))
	}
	project, root := todayProjectFixture(t, h, owner)
	if b, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatal(string(b), err)
	}
	env := map[string]string{"SUCCESSION_ROOT": root, "BASHY_SPRINT_ENFORCE": "should"}
	for _, k := range []string{"HOME", "BASHY_HOME", "BASHY_SPRINT_DIR", "BASHY_ROOM_DIR", "BASHY_MB_DIR", "BASHY_MEET_DIR", "BASHY_COORD_DIR", "BASHY_AGENT_MEMORY_DIR", "BASHY_FLEET_DIR", "BASHY_ASK_DIR", "USER"} {
		env[k] = os.Getenv(k)
	}
	// A stand-in must never take a lease under the test runner’s instance.
	env["BASHY_INSTANCE"], env["BASHY_INSTANCE_UUID"] = "", ""
	if dual {
		env["TWO_CARDS"] = "yes"
	}
	raw, _ := json.Marshal(env)
	sockets, err := os.MkdirTemp("/tmp", "succession-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockets)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 3)
	started := 0
	defer func() {
		cancel()
		for range started {
			<-done
		}
	}()
	launch := func(name, dir string) {
		socket := filepath.Join(sockets, name)
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSuccessionStandIn$")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "SUCCESSION_SEAT="+name, "SUCCESSION_SOCKET="+socket, "SUCCESSION_ENV="+string(raw))
		started++
		go func() {
			var out bytes.Buffer
			code, _, err := agentpty.Run(cmd, &out, agentpty.Options{CtlSock: socket, MaxRuntime: 45 * time.Second})
			if code != 0 || err != nil {
				done <- fmt.Errorf("%s: %v %s", name, err, out.String())
				return
			}
			done <- nil
		}()
	}
	wait := func(file string) {
		t.Helper()
		for end := time.Now().Add(25 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			select {
			case err := <-done:
				started--
				t.Fatal("early exit", err)
			default:
			}
			if _, err := os.Stat(filepath.Join(root, file)); err == nil {
				return
			}
		}
		t.Fatal("missing", file)
	}
	signal := func(file string) {
		if err := os.WriteFile(filepath.Join(root, file), []byte("ok"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	launch("first", root)
	launch("builder", root)
	wait("parked")
	legacy := func() {
		legacyTodayWrite(t, os.Getenv("BASHY_SPRINT_DIR"), "queue.json", "queue.lock", "stories")
		legacyTodayWrite(t, p.Dir, "state.json", "pool.lock", "sessions")
	}
	legacy()
	b := p.Backend.(teamFakeBackend)
	if dual {
		if _, err := p.Bind(t.Context(), "silas-tm"); err != nil {
			t.Fatal(err)
		}
		b.start = func(_ context.Context, a dispatch.Agent) (agentpool.Session, error) {
			return agentpool.Session{ID: "first", Agent: a, State: "warm"}, nil
		}
		p.Backend = b
		if _, err := p.LeaseForOwner(t.Context(), agentpool.Request{Member: "silas-tm", Repo: root, Task: "receive offer", Role: "worker"}, false); err != nil {
			t.Fatal(err)
		}
	}
	b.start = func(ctx context.Context, a dispatch.Agent) (agentpool.Session, error) {
		launch("successor", agentpool.TodayProject(ctx))
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(25 * time.Millisecond) {
			if _, ok, _ := room.Find("successor"); ok {
				return agentpool.Session{ID: "successor", Agent: a, State: "warm"}, nil
			}
		}
		return agentpool.Session{}, fmt.Errorf("session did not join")
	}
	p.Backend = b
	req := func(method, path, body string, want int) string {
		t.Helper()
		w := teamReq(h, method, "/api/today/chat/"+path, "localhost", "http://localhost", body, owner, false)
		if w.Code != want {
			t.Fatal(w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	req(http.MethodPost, "session", `{"name":"yara-tm","project":"`+project+`","task":"take supervision"}`, 201)
	legacy()
	signal("launched")
	wait("offered")
	legacy()
	check := func(seat, name string) {
		t.Helper()
		data := req("GET", "messages", "", 200)
		var view struct{ Seats []struct{ ID, Name string } }
		if json.Unmarshal([]byte(data), &view) == nil {
			for _, s := range view.Seats {
				if s.ID == seat && s.Name == name {
					return
				}
			}
		}
		t.Fatal(seat, name, data)
	}
	check("member:yara-tm", "yara-tm")
	check("supervisor:2", "first")
	signal("read")
	wait("confirmed")
	legacy()
	check("supervisor:1", "successor")
	check("manager:1", "builder")
	check("supervisor:2", "successor")
	if retry {
		c, ok, err := room.Find("successor")
		if err != nil || !ok {
			t.Fatal("missing successor", err)
		}
		if err := room.SetTurn(c, &room.TurnStop{State: "limit", Inferred: true, WindowEnd: time.Now().Add(-22 * time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	r := req("POST", "messages", `{"seat":"supervisor:1","text":"Start another sprint","id":"wave"}`, 202)
	if !strings.Contains(r, "delivered") && !strings.Contains(r, "sent") {
		t.Fatal(r)
	}
	wait("verified")
	if dual {
		data := req("GET", "messages", "", 200)
		var view struct {
			Messages []struct{ Role, Text, Status string }
		}
		if json.Unmarshal([]byte(data), &view) != nil || len(view.Messages) != 4 {
			t.Fatal(data)
		}
		for i, want := range []string{"Ready for a new wave", "Start another sprint", "Starting the next wave", "Preparing assignments"} {
			m := view.Messages[i]
			if m.Text != want || i == 1 && (m.Role != "owner" || m.Status != "answered") || i != 1 && m.Role != "agent" {
				t.Fatal(view.Messages)
			}
		}
	}
	legacy()
	check("manager:3", "builder")
	check("supervisor:3", "successor")
	signal("finish")
	for started > 0 {
		started--
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}
