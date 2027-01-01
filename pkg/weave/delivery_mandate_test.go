package weave

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/room"
	todopkg "github.com/qiangli/yoke/pkg/todo"
)

func TestDeliveryMandate(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	old, caller, confirm := bus.HostRoles, deliveryCaller, deliveryConfirm
	t.Cleanup(func() { bus.HostRoles, deliveryCaller, deliveryConfirm = old, caller, confirm })
	holder := "agent-a"
	bus.HostRoles = func() []bus.HostRole {
		return []bus.HostRole{{Label: "assistant", Holder: holder}, {Label: "steward", Holder: "chief"}}
	}
	if err := room.Join(room.Card{ID: "window", Member: holder, PID: os.Getpid(), Mode: "interactive"}); err != nil {
		t.Fatal(err)
	}
	it := addSprintStory(t, f, "fix this")
	check := func(target, action string) error { return checkDeliveryMandate(1, it.ID, target, action) }
	for _, target := range []string{"assistant", "role:assistant", "member:agent-a", "agent-a", "window", "tool-a:model-a", "chief", "steward"} {
		if err := check(target, "claim"); err == nil {
			t.Fatalf("allowed default %s", target)
		}
	}
	if err := check("worker", "claim"); err != nil {
		t.Fatal(err)
	}
	deliveryCaller = func() (bus.ProvenCaller, error) { return bus.ProvenCaller{Session: "window"}, nil }
	asks := 0
	deliveryConfirm = func(_ context.Context, key, title string, _ func(ask.Request)) (string, error) {
		asks++
		if !strings.Contains(title, "agent-a") || !strings.Contains(title, it.ID) || !strings.Contains(title, "repair the parser") {
			t.Fatal(title)
		}
		return "", errors.New("owner refused")
	}
	order := func(extra ...string) error {
		_, _, err := f.run(t, append([]string{"personal", "1", it.ID, "--role", "assistant", "--action", "claim"}, extra...)...)
		return err
	}
	scope := []string{"--scope", "repair the parser"}
	if order() == nil || asks != 0 {
		t.Fatal("missing scope")
	}
	if order(scope...) == nil || asks != 1 || check(holder, "claim") == nil {
		t.Fatal("agent words created an order", asks)
	}
	deliveryConfirm = func(_ context.Context, key, title string, _ func(ask.Request)) (string, error) {
		return "owner-answer", nil
	}
	if err := order(scope...); err != nil || check(holder, "claim") != nil || check(holder, "claim") == nil {
		t.Fatal("owner answer must cover exactly one claim", err)
	}
	deliveryCaller = func() (bus.ProvenCaller, error) { return bus.ProvenCaller{Person: true}, nil }
	allow := func() {
		t.Helper()
		if err := order(scope...); err != nil {
			t.Fatal(err)
		}
	}
	allow()
	if check(holder, "review") == nil || checkDeliveryMandate(1, f.story.ID, holder, "claim") == nil {
		t.Fatal("escaped scope")
	}
	if err := check(holder, "claim"); err != nil {
		t.Fatal(err)
	}
	if check(holder, "claim") == nil {
		t.Fatal("spent order reused")
	}
	allow()
	if err := order("--cancel"); err != nil || check(holder, "claim") == nil {
		t.Fatal("cancellation", err)
	}
	allow()
	holder = "other"
	if check(holder, "claim") == nil {
		t.Fatal("inherited by successor")
	}
	holder = "agent-a"
	allow()
	it.Assignee = "another"
	if _, err := todopkg.RepoStore(f.storyRoot).Save(it); err != nil {
		t.Fatal(err)
	}
	if check(holder, "claim") == nil {
		t.Fatal("survived story transfer")
	}
	allow()
	it.Status = todopkg.StatusDone
	if _, err := todopkg.RepoStore(f.storyRoot).Save(it); err != nil {
		t.Fatal(err)
	}
	if check(holder, "claim") == nil || order(scope...) == nil {
		t.Fatal("completed task")
	}
	m := deliveryMandate{Sprint: 1, Role: "assistant", Holder: holder, Action: "manage", Scope: "manage this sprint", OwnerDecision: "terminal", Issued: time.Now().Add(-time.Hour)}
	var err error
	if m.Revision, err = m.revision(); err != nil {
		t.Fatal(err)
	}
	if err = m.change("issue"); err != nil {
		t.Fatal(err)
	}
	if checkDeliveryMandate(1, "", holder, "manage") == nil {
		t.Fatal("expired order")
	}
}

func TestDeliveryStallAfterHandover(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	old := bus.HostRoles
	t.Cleanup(func() { bus.HostRoles = old })
	bus.HostRoles = func() []bus.HostRole { return []bus.HostRole{{Label: "assistant", Holder: "old-reviewer"}} }
	if err := withWeaveQueueLock(f.board, func(q *weaveQueue) error { findWeaveStory(q, 1).Reviewer = "old-reviewer"; return nil }); err != nil {
		t.Fatal(err)
	}
	last := time.Now().Add(-time.Hour)
	for range 2 {
		if err := NotifySessionStall(1, "stuck", last); err != nil {
			t.Fatal(err)
		}
	}
	q, err := loadWeaveQueue(f.board)
	if err != nil {
		t.Fatal(err)
	}
	var stalls, blockers int
	for _, c := range findWeaveStory(q, 1).Thread {
		if c.Kind == "stalled" {
			stalls++
		}
		if strings.Contains(c.Body, "choose an independent reviewer") {
			blockers++
		}
	}
	if stalls != 1 || blockers != 1 {
		t.Fatal(stalls, blockers)
	}
}
