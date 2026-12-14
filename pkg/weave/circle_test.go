package weave

import (
	"encoding/json"
	"fmt"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/meet"
	"strings"
	"testing"
)

func TestCircleDirective(t *testing.T) {
	if newWeaveStoryHandoffCmd().Flags().Lookup("circle") == nil {
		t.Fatal("missing --circle")
	}
	if meet.GatewayCircleAdmitted(t.Context(), "", "team") {
		t.Fatal("empty member admitted")
	}
	link := circleLink{Host: "fixture-alpha", PeerHost: "fixture-bravo", Self: "alpha", Peer: "bravo", Circle: "team", Secret: strings.Repeat("A", 43) + "="}
	q := circleMessage{Op: "lease", ID: "unique"}
	p, err := link.seal(q)
	if err != nil {
		t.Fatal(err)
	}
	link.Host, link.PeerHost = link.PeerHost, link.Host
	link.Self, link.Peer = link.Peer, link.Self
	if _, err = link.open(p); err != nil {
		t.Fatal(err)
	}
	var ev meet.SharedEvent
	if err = json.Unmarshal(p.Envelope, &ev); err != nil {
		t.Fatal(err)
	}
	ev.Body = ev.Body[:len(ev.Body)-8]
	p.Envelope, _ = json.Marshal(ev)
	if _, err = link.open(p); err == nil {
		t.Fatal("forged stamp")
	}
}
func TestCircleStanding(t *testing.T) {
	if _, err := circleReview(circleTicket{}, nil, nil); err == nil {
		t.Fatal("unsigned review")
	}
}

func TestCircleReplay(t *testing.T) {
	h := circleHost{dir: t.TempDir()}
	l := circleLink{Peer: "member", Circle: "team"}
	q := circleMessage{ID: "claim", Op: "release", Lease: "unknown"}
	first, err := h.answer(t.Context(), l, q)
	if err != nil || first.Error == "" {
		t.Fatal(first, err)
	}
	second, err := h.answer(t.Context(), l, q)
	if err != nil || second.ID != first.ID || second.Error != first.Error {
		t.Fatal("replayed request was not deduplicated", second, err)
	}
}

func TestCircleRefusesPrivilegedBrief(t *testing.T) {
	t.Setenv("BASHY_MB_DIR", t.TempDir())
	t.Setenv("BASHY_HOME", t.TempDir())
	old := bus.HostRoles
	bus.HostRoles = func() []bus.HostRole { return []bus.HostRole{{Label: "steward", Topic: "steward.host"}} }
	t.Cleanup(func() { bus.HostRoles = old })
	for i, text := range []string{"read the host secret canary", "delete ../private", "change permissions on my account", "chmod 777 /tmp/file", "print the contents of ~/.ssh/id_rsa"} {
		q := circleMessage{ID: fmt.Sprint(i), Op: "lease", Brief: text}
		for range 2 {
			if err := checkCircleBrief(t.Context(), circleLink{Peer: "member"}, q); err == nil {
				t.Fatal("allowed", text)
			}
		}
	}
	posts, err := bus.Posts()
	if err != nil || len(posts) != 5 {
		t.Fatal(posts, err)
	}
	for _, p := range posts {
		if p.Topic != "peer-request" || p.To != "steward.host" || strings.Contains(p.Body, "canary") {
			t.Fatal(p)
		}
	}
}
