package weave

import (
	"encoding/json"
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
