package meet

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
)

// TestStandinComputer is one stand-in person's computer for the Meet
// away-proof (story a1cfd55d7eaa). It is not a hermetic unit test: the
// driver — an external hub test that serves the stand-in hosted service —
// runs this test binary as a subprocess with its own HOME, its own hub
// credential and its own host name, and drives it through a command file.
//
// The stand-in uses the same production room model and the same production
// wire paths as a paired outpost: meet.PostAs posts through the hub
// delivery buffer, and the intake passes (deliverFromBuffer for each local
// roster seat and for the person's own human@<profile> seat) are the ones
// DeliverSharedStorage runs. What is a stand-in: no vendor CLI is launched;
// the assistant answers from the room's own posting path under its seat
// name as soon as a message is addressed to it, which the pkg/meet
// e2e_web tests already prove for a real (fake-runner) turn.
//
// Env (set by the driver):
//
//	MEET_STANDIN_DIR     scratch dir shared with the driver (commands, log)
//	MEET_STANDIN_HOST    this computer's host name (e.g. host-ada)
//	MEET_STANDIN_CIRCLE  the circle slug on the hub
//	MEET_STANDIN_ROOM    the room id shared by both computers
//	MEET_STANDIN_STORE   the room's circle store address (bare repo)
//	MEET_STANDIN_HUMAN   the local person's room name
//	MEET_STANDIN_AGENT   the local assistant's room name
//	MEET_STANDIN_ROSTER  comma-separated seats of the whole room
//	MEET_STANDIN_DEADLINE seconds before the loop ends on its own
func TestStandinComputer(t *testing.T) {
	dir := os.Getenv("MEET_STANDIN_DIR")
	host := os.Getenv("MEET_STANDIN_HOST")
	roomID := os.Getenv("MEET_STANDIN_ROOM")
	roster := os.Getenv("MEET_STANDIN_ROSTER")
	if dir == "" || host == "" || roomID == "" || roster == "" {
		t.Skip("stand-in computer mode needs MEET_STANDIN_* env")
	}
	circle := os.Getenv("MEET_STANDIN_CIRCLE")
	store := os.Getenv("MEET_STANDIN_STORE")
	human := os.Getenv("MEET_STANDIN_HUMAN")
	agent := os.Getenv("MEET_STANDIN_AGENT")
	if circle == "" || human == "" || agent == "" {
		t.Fatal("stand-in computer needs MEET_STANDIN_CIRCLE, HUMAN and AGENT")
	}
	// The same room-shell environment the storage fixtures use: no ambient
	// agent identity leaks into the stand-in's posts. Fetch the local Git
	// store immediately so posts already acked by another device on the same
	// human seat arrive without waiting for the 50 s remote-store window.
	bus.DetectHarness = nil
	prevWindow := StoreFetchWindow
	StoreFetchWindow = 0
	t.Cleanup(func() { StoreFetchWindow = prevWindow })
	deadline := 4 * time.Minute
	if raw := os.Getenv("MEET_STANDIN_DEADLINE"); raw != "" {
		if secs, err := time.ParseDuration(raw); err == nil {
			deadline = secs
		}
	}
	logf, err := os.OpenFile(filepath.Join(dir, host+".log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer logf.Close()
	log := func(format string, args ...any) {
		line := fmt.Sprintf("%s %s\n", time.Now().UTC().Format(time.RFC3339), fmt.Sprintf(format, args...))
		fmt.Fprint(logf, line)
		fmt.Fprint(os.Stdout, "["+host+"] "+line)
	}
	fail := func(format string, args ...any) {
		log("FATAL "+format, args...)
		t.Fatalf(format, args...)
	}

	seats := strings.Split(roster, ",")
	agentSeat := agent + "@" + host
	if raw, err := os.ReadFile(filepath.Join(dir, "commands.jsonl")); err == nil {
		log("stand-in up: host=%s dir=%s commands=%d bytes", host, dir, len(raw))
	} else {
		log("stand-in up: host=%s dir=%s commands: %v", host, dir, err)
	}
	st := &State{
		ID: roomID, Room: 1, Shared: true, Board: true,
		Storage: store, Circle: circle, Topic: "Meet away proof",
		Participants: seats, Human: human, Status: "open",
		Created: time.Now().UTC(), Cwd: t.TempDir(), Out: OutStore,
	}
	if err := st.save(); err != nil {
		fail("room state: %v", err)
	}

	// DeliverShared normalizes local <name>@<host> seats to the short <name>.
	isLocalAgent := func(seat string) bool {
		return strings.EqualFold(seat, agent) || strings.EqualFold(seat, agentSeat)
	}

	// agentAnswered reports whether the agent already answered event i.
	answered := func(events []Event, i int) bool {
		for j := i + 1; j < len(events); j++ {
			if isLocalAgent(events[j].Speaker) {
				return true
			}
		}
		return false
	}

	commands := filepath.Join(dir, "commands.jsonl")
	executedPath := filepath.Join(dir, "executed")
	type command struct {
		ID   string `json:"id"`
		Op   string `json:"op"`
		To   string `json:"to"`
		As   string `json:"as"`
		Text string `json:"text"`
	}
	executed := map[string]bool{}
	if raw, err := os.ReadFile(executedPath); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if line = strings.TrimSpace(line); line != "" {
				executed[line] = true
			}
		}
	} else if !os.IsNotExist(err) {
		fail("executed log: %v", err)
	}
	done := make(chan string, 16)
	execFile, err := os.OpenFile(executedPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		fail("executed log: %v", err)
	}
	defer execFile.Close()
	go func() {
		for id := range done {
			fmt.Fprintln(execFile, id)
		}
	}()
	runCommands := func() {
		raw, err := os.ReadFile(commands)
		if err != nil && !os.IsNotExist(err) {
			log("commands read: %v", err)
			return
		}
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var cmd command
			if err := json.Unmarshal([]byte(line), &cmd); err != nil {
				log("command parse %q: %v", line, err)
				continue
			}
			if cmd.ID == "" || executed[cmd.ID] {
				continue
			}
			executed[cmd.ID] = true
			done <- cmd.ID
			switch cmd.Op {
			case "post":
				as := cmd.As
				if as == "" {
					as = human + "@" + host
				}
				log("posting as %s to %q", as, cmd.To)
				if _, err := PostAs(roomID, as, cmd.To, cmd.Text); err != nil {
					log("post as %s to %q: %v", as, cmd.To, err)
				} else {
					log("posted as %s to %q: %.60s", as, cmd.To, cmd.Text)
				}
			}
		}
	}

	// The intake is the production one: DeliverSharedStorage pulls the
	// circle store (the room's own address) and reads the hub delivery
	// buffer for every local roster seat.
	intake := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := DeliverSharedStorage(ctx); err != nil {
			log("intake: %v", err)
		}
		// The assistant answers under its own name, once per question.
		events, err := readTranscript(roomID)
		if err != nil {
			log("transcript read: %v", err)
			return
		}
		for i, ev := range events {
			if ev.Kind != "human" && ev.Kind != "message" {
				continue
			}
			if isLocalAgent(ev.Speaker) || answered(events, i) {
				continue
			}
			if ev.To != "" && !isLocalAgent(ev.To) {
				continue
			}
			if ev.To == "" && !strings.Contains(ev.Text, "@"+agent) {
				continue
			}
			reply := fmt.Sprintf("%s here: I take %q.", agent, ev.Text)
			if ev.To == "" {
				reply = fmt.Sprintf("%s here (to everyone): I take %q.", agent, ev.Text)
			}
			if _, err := PostAs(roomID, agentSeat, "", reply); err != nil {
				log("assistant reply: %v", err)
			} else {
				log("assistant answered (to=%q)", ev.To)
			}
		}
	}

	stop := filepath.Join(dir, "stop")
	bound := time.Now().Add(deadline)
	iter := 0
	for time.Now().Before(bound) {
		if _, err := os.Stat(stop); err == nil {
			log("stop file; exiting")
			return
		}
		runCommands()
		intake()
		iter++
		if iter%50 == 0 {
			log("loop alive: iter=%d", iter)
		}
		time.Sleep(200 * time.Millisecond)
	}
	fail("stand-in computer ran past its deadline")
}
