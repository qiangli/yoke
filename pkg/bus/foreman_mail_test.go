package bus

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/room"
)

func TestForemanNamedMail(t *testing.T) {
	for _, kind := range []string{"steward", "foreman", "old", "both", "owner"} {
		t.Run(kind, func(t *testing.T) {
			isolate(t)
			t.Setenv("BASHY_HOME", t.TempDir())
			store := instStore(t)
			name := "claude-opus5.6"
			mode := "foreman"
			if kind == "steward" {
				name, mode = "codex-supervisor", "steward"
			}
			oldNames, oldFrame := FleetNames, SteerFrame
			t.Cleanup(func() { FleetNames, SteerFrame = oldNames, oldFrame })
			FleetNames = func() []string { return []string{name} }
			sent := ""
			SteerFrame = func(sock, text string) error { sent = sock; return nil }
			c := room.Card{ID: room.AgentClaimID(name), Nick: name, Mode: mode, PID: os.Getpid(), CtlSock: "target", Binding: "claude:opus"}
			if err := room.Join(c); err != nil {
				t.Fatal(err)
			}
			release, err := BindInstance(name, c.ID)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			if kind == "owner" {
				i, e := store.Open(fleet.Family{Name: "claude", Display: "Claude", Policy: "single", Bindings: []string{c.Binding}}, fleet.OpenOptions{Label: "claude"})
				if e != nil {
					t.Fatal(e)
				}
				if e := room.Join(room.Card{ID: "claude", Principal: i.URN(), Mode: "interactive", CtlSock: "owner", PID: os.Getpid(), Binding: c.Binding}); e != nil {
					t.Fatal(e)
				}
			}
			if kind == "old" || kind == "both" {
				i, err := store.Open(fleet.Family{Name: name, Display: "Rilke", Policy: "single", Bindings: []string{c.Binding}}, fleet.OpenOptions{Label: "earlier"})
				if err != nil {
					t.Fatal(err)
				}
				if kind == "both" {
					if err := room.Join(room.Card{ID: "earlier", Principal: i.URN(), Mode: "interactive", CtlSock: "other", PID: os.Getpid()}); err != nil {
						t.Fatal(err)
					}
				}
				rec, err := ResolveRecipient(i.UUID)
				if err != nil || rec.Addr != i.MailAddress() {
					t.Fatal(rec, err)
				}
			}
			before := boardLen(t)
			res, err := Send(SendRequest{From: "sender", To: name, Topic: "mb", Body: "fixture"})
			if kind == "both" {
				if !Refusal(err) || boardLen(t) != before || sent != "" {
					t.Fatal("ambiguous send", res, err)
				}
				return
			}
			if err != nil || len(res.Deliveries) != 1 || res.Deliveries[0].State != StateDelivered || sent != "target" || lastPost(t).To != name {
				t.Fatalf("name %s room %s send %+v socket %q err %v", name, c.ID, res, sent, err)
			}
		})
	}
}

func TestDottedForemanLiveFrame(t *testing.T) {
	isolate(t)
	t.Setenv("BASHY_HOME", t.TempDir())
	instStore(t)
	name := "codex-gpt6.3-astra"
	oldNames := FleetNames
	t.Cleanup(func() { FleetNames = oldNames })
	FleetNames = func() []string { return []string{name} }
	socket := filepath.Join(t.TempDir(), "ctl")
	if len(socket) > 100 {
		t.Skip("unix socket path too long")
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	c := room.Card{ID: room.AgentClaimID(name), Nick: name, Mode: "foreman", PID: os.Getpid(), CtlSock: socket}
	if err := room.Join(c); err != nil {
		t.Fatal(err)
	}
	release, err := BindInstance(name, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	res, err := Send(SendRequest{From: "tester", To: name, Topic: "mb", Body: "urgent fixture"})
	if err != nil || len(res.Deliveries) != 1 || !res.Deliveries[0].Steered {
		t.Fatal(res, err)
	}
	ln.SetDeadline(time.Now().Add(2 * time.Second))
	conn, err := ln.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	frame, err := io.ReadAll(conn)
	if err != nil || !strings.Contains(string(frame), "urgent fixture") {
		t.Fatal(string(frame), err)
	}
}
