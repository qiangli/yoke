package chat

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/room"
)

const secretLease = "LEASE-TOKEN-NEVER-SHOWN"

type guardWorld struct {
	caller bus.ProvenCaller
	err    error
	seats  map[string][]string // caller session -> targets below its seat
	lease  map[string]string   // target session -> session that leased it
}

func guardEnv(t *testing.T, w *guardWorld) *[]string {
	t.Helper()
	frames := steerAPIEnv(t)
	wrote := steerSend
	oldCaller, oldAbove, oldLease := proveCaller, seatAbove, leaseHolder
	t.Cleanup(func() { proveCaller, seatAbove, leaseHolder = oldCaller, oldAbove, oldLease })
	proveCaller = func() (bus.ProvenCaller, error) { return w.caller, w.err }
	seatAbove = func(caller, target []string) (bool, error) {
		return slices.ContainsFunc(w.seats[caller[0]], func(x string) bool { return slices.Contains(target, x) }), nil
	}
	leaseHolder = func(session, holder, start string) bool {
		return holder != "" && start != "" && w.lease[session] == holder
	}
	steerSend = func(sock, frame string) error {
		if err := agentpty.Guard(sock); err != nil {
			return err
		}
		return wrote(sock, frame)
	}
	for _, c := range []room.Card{
		{ID: "boss", CtlSock: "s-boss"}, {ID: "peer", CtlSock: "s-peer"}, {ID: "worker", CtlSock: "s-worker"},
		{ID: "mine", CtlSock: "s-mine", LaunchedBy: "boss", LaunchStart: "t1"}, {ID: "pool-x", CtlSock: "s-pool"},
		{ID: "queued", CtlSock: "s-queued", Caps: []string{SteerInboxPrefix + "chat-steer-queued"}},
	} {
		c.PID, c.Mode, c.Tool = os.Getpid(), "interactive", "claude"
		if err := room.Join(c); err != nil {
			t.Fatal(err)
		}
	}
	return frames
}

func TestSteerFollowsChain(t *testing.T) {
	boss, worker := bus.ProvenCaller{Session: "boss", Start: "t1"}, bus.ProvenCaller{Session: "worker", Start: "t1"}
	for _, tc := range []struct {
		name   string
		caller bus.ProvenCaller
		target string
		ok     bool
	}{
		{"person", bus.ProvenCaller{Person: true}, "boss", true},
		{"below its seat", boss, "worker", true},
		{"below its seat, queued", boss, "queued", true},
		{"launched it", boss, "mine", true},
		{"leased it", boss, "pool-x", true},
		{"superior", worker, "boss", false},
		{"peer", boss, "peer", false},
		{"itself", boss, "boss", false},
		{"leased by another", worker, "pool-x", false},
		{"launched by another", worker, "mine", false},
		{"launched by an earlier session of that name", bus.ProvenCaller{Session: "boss", Start: "t2"}, "mine", false},
		{"queued, no right", worker, "queued", false},
		{"attended tool with no seat", bus.ProvenCaller{Tool: "claude"}, "worker", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frames := guardEnv(t, &guardWorld{caller: tc.caller,
				seats: map[string][]string{"boss": {"worker", "queued"}}, lease: map[string]string{"pool-x": "boss"}})
			acts := map[string]func() error{
				"steer":     func() error { _, err := Steer(tc.target, "claimed-name", "do it"); return err },
				"interrupt": func() error { c, _ := findMember(tc.target); return InterruptSession(c, "claimed-name") },
				"enter":     func() error { return runChat(t, "steer", tc.target, "--enter") },
				"grant":     func() error { return runChat(t, "grant", tc.target) },
			}
			for name, act := range acts {
				*frames = nil
				before, _ := bus.Posts()
				err := act()
				if tc.ok {
					if err != nil {
						t.Errorf("%s: %v", name, err)
					}
					continue
				}
				if err == nil || !strings.Contains(err.Error(), "bashy mb send "+tc.target) {
					t.Errorf("%s: want a refusal that names the mail command, got %v", name, err)
				}
				after, _ := bus.Posts()
				if len(*frames) != 0 || len(after) != len(before) {
					t.Errorf("%s: a refused steer reached the session: %v", name, *frames)
				}
			}
		})
	}
}

func runChat(t *testing.T, args ...string) error {
	t.Helper()
	cmd := NewChatCmd()
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	cmd.SetArgs(args)
	cmd.SetOut(new(strings.Builder))
	cmd.SetErr(new(strings.Builder))
	return cmd.Execute()
}

func TestSteerUnprovenCallerRefused(t *testing.T) {
	frames := guardEnv(t, &guardWorld{err: errors.New("no launch record")})
	for _, env := range []map[string]string{
		{}, {"BASHY_PRINCIPAL": "dhnt:person/owner"}, {"BASHY_AGENT": "steward"}, {"BASHY_PRINCIPAL": "boss", "WEAVE_AGENT": ""},
	} {
		for k, v := range env {
			t.Setenv(k, v)
		}
		if _, err := Steer("worker", "steward", "do it"); err == nil || len(*frames) != 0 {
			t.Fatalf("%v: unproven caller steered: %v %v", env, err, *frames)
		}
	}
}

func TestSteerSystemSenders(t *testing.T) {
	frames := guardEnv(t, &guardWorld{err: errors.New("a service is no caller")})
	var system []string
	old := steerSystemSend
	t.Cleanup(func() { steerSystemSend = old })
	steerSystemSend = func(sock, _ string) error { system = append(system, sock); return nil }
	if _, err := SteerSystem("worker", "steward", "queue is ready"); err != nil || len(system) != 1 {
		t.Fatalf("the steward's own duty was refused: %v %v", err, system)
	}
	if _, err := SteerAsPerson(mustFind(t, "boss"), "owner", "hello"); err != nil || len(system) != 2 {
		t.Fatalf("the signed-in person was refused: %v %v", err, system)
	}
	// The name of a system sender, given by a caller, is only a name.
	if _, err := Steer("worker", "steward", "x"); err == nil || len(*frames) != 0 {
		t.Fatal("a claimed system name passed")
	}
}

// A caller that takes a system sender's name or variable steers what its
// own role allows and nothing more.
func TestSteerSystemSenderNotClaimable(t *testing.T) {
	w := &guardWorld{caller: bus.ProvenCaller{Session: "boss", Start: "t1"}}
	frames := guardEnv(t, w)
	for _, name := range []string{"steward", "owner", "sprint-monitor", "bashy"} {
		for _, k := range []string{"BASHY_AGENT", "BASHY_PRINCIPAL", "WEAVE_AGENT", "WEAVE_CONDUCTOR", "BASHY_INSTANCE"} {
			t.Setenv(k, name)
		}
		if _, err := Steer("worker", name, "x"); err == nil || len(*frames) != 0 {
			t.Fatalf("%s: a claimed system name passed: %v %v", name, err, *frames)
		}
		cmd := newChatSteerCmd()
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs([]string{"worker", "x"})
		if err := cmd.Execute(); err == nil || len(*frames) != 0 {
			t.Fatalf("%s: the command steered: %v %v", name, err, *frames)
		}
	}
	// Control: the same claims take nothing away from its own right.
	if _, err := Steer("mine", "steward", "x"); err != nil || len(*frames) == 0 {
		t.Fatalf("the session it launched was refused: %v", err)
	}
}

func mustFind(t *testing.T, id string) room.Card {
	t.Helper()
	c, ok, err := room.Find(id)
	if err != nil || !ok {
		t.Fatal(id, ok, err)
	}
	return c
}

func TestSteerRecorded(t *testing.T) {
	w := &guardWorld{caller: bus.ProvenCaller{Session: "boss", Start: "t1"}, lease: map[string]string{"pool-x": "boss"}}
	guardEnv(t, w)
	_, _ = Steer("pool-x", "", "private words "+secretLease)
	_, refusal := Steer("peer", "", "private words "+secretLease)
	events, err := room.Timeline(100)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range events {
		if e.Type == room.EventSteerCheck {
			got = append(got, e.Actor+">"+e.Target+" "+e.Body)
			if strings.Contains(e.Body, "private words") || e.TS == "" {
				t.Errorf("record: %+v", e)
			}
		}
	}
	if len(got) != 2 || !strings.HasPrefix(got[0], "boss>pool-x allowed: lease") || !strings.HasPrefix(got[1], "boss>peer refused") {
		t.Fatalf("records: %q", got)
	}
	if refusal == nil || strings.Contains(refusal.Error(), secretLease) {
		t.Fatalf("refusal: %v", refusal)
	}
}

func TestSteerPartialDelivery(t *testing.T) {
	guardEnv(t, &guardWorld{caller: bus.ProvenCaller{Person: true}})
	steerInterruptFirst = func(string) bool { return true }
	steerInterruptSettle = 0
	n := 0
	steerSend = func(string, string) error {
		if n++; n > 1 {
			return errors.New("socket closed")
		}
		return nil
	}
	_, err := Steer("worker", "", "stop")
	if err == nil || !strings.Contains(err.Error(), "interrupt was sent") || !strings.Contains(err.Error(), "text was not") {
		t.Fatalf("half a steer must say so: %v", err)
	}
}

func unchecked(s *ast.SelectorExpr) bool {
	pkg, ok := s.X.(*ast.Ident)
	return ok && (pkg.Name == "agentpty" && (s.Sel.Name == "SendSystemFrame" || s.Sel.Name == "BrokerSay") || pkg.Name == "agentctl" && s.Sel.Name == "Say")
}

// Every use of the unchecked writer is listed here with its reason. A new one,
// or a second way to reach a control socket, turns this red.
func TestTerminalWriters(t *testing.T) {
	allowed := map[string]string{
		"pkg/agentlaunch/launch.go:SendControlFrame":         "session drivers writing to a session they own",
		"pkg/bus/sidecar.go:Interrupt":                       "bus delivery, governed by the interrupt policy",
		"pkg/bus/board.go:SteerFrame":                        "mail delivery; mail is free",
		"pkg/chat/steer_guard.go:steerSystemSend":            "SteerSystem, SteerAsPerson and the session's own steer queue",
		"pkg/chat/coach.go:Interrupt":                        "the coach of a run it supervises",
		"pkg/chat/session.go:Interrupt":                      "the process that owns the session",
		"pkg/chat/coach.go:Say":                              "the coach of a run it supervises",
		"pkg/chat/session.go:say":                            "the process that owns the session",
		"pkg/agentctl/agentctl.go:Say":                       "wrapper; its callers are listed here themselves",
		"pkg/meet/say.go:newSayCmd":                          "checked by maySay: the facilitator, or who may steer the speaker",
		"pkg/weave/gate_broker.go:gateBrokerSay":             "the run's own wrapper answering by its recorded policy",
		"pkg/weave/gate_broker.go:newLiveGateRouteDeps":      "the run's own wrapper answering by its recorded policy",
		"pkg/weave/weave_directive.go:applyDirectiveSay":     "a directive the signed-in owner sent",
		"pkg/foreman/steer.go:TrySendKey":                    "the process that owns the session",
		"pkg/toolcmd/tui_session.go:Key":                     "the process that owns the session",
		"pkg/toolcmd/tui_session.go:QuitLine":                "the process that owns the session",
		"pkg/weave/sprint_worker_stall.go:checkSprintWorker": "the sprint monitor nudging a stalled run; it holds the lease",
		"pkg/weave/weave_impl.go:weaveQuitFrame":             "the graceful quit of a finished run",
	}
	found := map[string]bool{}
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil || !strings.Contains(string(src), "SendSystemFrame") && !strings.Contains(string(src), "BrokerSay") && !strings.Contains(string(src), "CtlSock") {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
		if err != nil {
			return err
		}
		name := "pkg/" + strings.TrimPrefix(filepath.ToSlash(path), "../")
		if strings.HasPrefix(name, "pkg/agentpty/") {
			return nil
		}
		for _, decl := range f.Decls {
			var owner string
			switch d := decl.(type) {
			case *ast.FuncDecl:
				owner = d.Name.Name
			case *ast.GenDecl:
				for _, s := range d.Specs {
					if v, ok := s.(*ast.ValueSpec); ok {
						owner = v.Names[0].Name
					}
				}
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				if id, ok := n.(*ast.SelectorExpr); ok && unchecked(id) {
					found[name+":"+owner] = true
				}
				// Dialing a session's socket by hand would skip the check.
				if call, ok := n.(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok && strings.HasPrefix(sel.Sel.Name, "Dial") {
						for _, a := range call.Args {
							ast.Inspect(a, func(x ast.Node) bool {
								if s, ok := x.(*ast.SelectorExpr); ok && s.Sel.Name == "CtlSock" {
									t.Errorf("%s:%s dials a control socket itself; use agentpty.SendFrame", name, owner)
								}
								return true
							})
						}
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for w := range found {
		if allowed[w] == "" {
			t.Errorf("%s writes to a terminal without the steering check; use agentpty.SendFrame, or list it here with the reason", w)
		}
	}
	for w := range allowed {
		if !found[w] {
			t.Errorf("%s is listed but no longer writes; remove it", w)
		}
	}
}

func TestControlSocketFailsClosed(t *testing.T) {
	old := agentpty.Guard
	t.Cleanup(func() { agentpty.Guard = old })
	agentpty.Guard = nil
	if err := agentpty.SendFrame(filepath.Join(t.TempDir(), "s"), "x"); err == nil || !strings.Contains(err.Error(), "check") {
		t.Fatalf("a program without the check wrote anyway: %v", err)
	}
}

// The token reaches neither argv, nor a refusal, a record, a post or status.
func TestSteerLeaseTokenHidden(t *testing.T) {
	guardEnv(t, &guardWorld{caller: bus.ProvenCaller{Session: "boss", Start: "t1"}})
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	dir := filepath.Join(home, "fleet", "pool")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	state := `{"sessions":[{"id":"pool-x","lease":"` + secretLease + `","holder":"boss","holder_start":"t1","agent":{"name":"a"},"request":{"role":"worker","band":1,"repo":"r"}},` +
		`{"id":"peer","lease":"` + secretLease + `2","holder":"other","agent":{"name":"b"},"request":{"role":"worker","band":1,"repo":"r"}}]}`
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	leaseHolder = agentpool.HoldsLease
	var seen strings.Builder
	rec, err := Steer("pool-x", "", "go")
	if err != nil {
		t.Fatalf("the holder was refused: %v", err)
	}
	fmt.Fprintf(&seen, "%+v\n", rec)
	if _, err = Steer("peer", "", "go"); err == nil {
		t.Fatal("another holder's session was steered")
	}
	seen.WriteString(err.Error())
	events, _ := room.Timeline(100)
	posts, _ := bus.Posts()
	fmt.Fprintf(&seen, "%+v %+v", events, posts)
	pool := agentpool.NewCommand(func(context.Context) (*agentpool.Pool, error) { return &agentpool.Pool{Dir: dir}, nil })
	pool.SetOut(&seen)
	pool.SetArgs([]string{"status", "--json"})
	if err := pool.Execute(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(seen.String(), secretLease) {
		t.Fatalf("the token shows in: %s", seen.String())
	}
}

// The relay types what a checked steer queued, and nothing else.
func TestRelayTypesOnlySteers(t *testing.T) {
	guardEnv(t, &guardWorld{caller: bus.ProvenCaller{Person: true}})
	const addr = "chat-steer-relay"
	_ = bus.InitializeReaderAtHead(addr)
	c := room.Card{ID: "relayed", CtlSock: "s-relayed", Mode: "interactive", Tool: "claude", PID: os.Getpid(), Caps: []string{SteerInboxPrefix + addr}}
	if err := room.Join(c); err != nil {
		t.Fatal(err)
	}
	if _, err := bus.Send(bus.SendRequest{From: "worker", To: addr, Body: "/exit"}); err == nil {
		t.Fatal("mail entered the steer inbox")
	}
	if _, err := Steer("relayed", "owner", "go on"); err != nil {
		t.Fatal(err)
	}
	typed := make(chan string, 8)
	old := steerSystemSend
	t.Cleanup(func() { steerSystemSend = old })
	steerSystemSend = func(_, frame string) error { typed <- frame; return nil }
	r := startSteerRelay(c, 0, nil, 10*time.Millisecond, 20*time.Millisecond, new(strings.Builder), nil)
	defer r.Close()
	select {
	case got := <-typed:
		if !strings.Contains(got, "go on") {
			t.Fatalf("typed %q", got)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the checked steer was not typed")
	}
}

// Who calls the senders that skip the check, each with its reason.
func TestSystemSteerCallers(t *testing.T) {
	allowed := map[string]string{
		"pkg/weave/sprint_review_loop.go:SteerSystem":     "a seat this handoff has just leased",
		"pkg/meet/today.go:SteerAsPerson":                 "Today owner, write-granted paired phone or proven terminal person, fixed team seats only",
		"pkg/meet/assistant_handover.go:SteerSystem":      "the old assistant is asked for its note after the owner changed the seat",
		"pkg/teamctl/sessions.go:SteerSystem":             "team stop and pause: the right to order was checked (A-195)",
		"pkg/teamctl/sessions.go:CommandSystem":           "team stop: exit, after the same check",
		"pkg/teamctl/start.go:SteerSystem":                "team start: a session it has just started",
		"pkg/teamctl/start.go:CommandSystem":              "team start: resume, in a session it has just started",
		"pkg/webconsole/session_console.go:SteerAsPerson": "the signed-in owner at the console",
	}
	found := map[string]bool{}
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, name := range []string{"SteerSystem", "SteerAsPerson", "CommandSystem"} {
			if strings.Contains(string(src), "chat."+name) {
				found["pkg/"+strings.TrimPrefix(filepath.ToSlash(path), "../")+":"+name] = true
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for f := range found {
		if allowed[f] == "" {
			t.Errorf("%s skips the steering check; use chat.Steer, or list it here with the reason", f)
		}
	}
	for a := range allowed {
		if !found[a] {
			t.Errorf("%s is listed but gone; remove it", a)
		}
	}
}
