package todo

import (
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/bus"
)

// A story the outpost's gateway prepares for the signed-in owner is prepared
// by that owner, never by the computer's login; an argument naming another
// preparer changes nothing (card 840f8f3eab1c).
func TestPrepareThroughGatewayIsTheOwners(t *testing.T) {
	isolatedHome(t)
	if out, err := runTodo(t, "add", "seed story", "--no-sprint"); err != nil {
		t.Fatalf("todo add: %v\n%s", err, out)
	}
	st, err := UserStore(DefaultOwner)
	if err != nil {
		t.Fatal(err)
	}
	items, err := List(st, "")
	if err != nil || len(items) != 1 {
		t.Fatalf("list: %v %d", err, len(items))
	}
	id := items[0].ID
	bus.SetGatewayRecord("owner@example.test", "Duet")
	t.Cleanup(func() { bus.SetGatewayRecord("", "") })
	if out, err := runTodo(t, "prepare", id[:8], "--as", "someone-else"); err == nil || !strings.Contains(err.Error(), "different speaker") {
		t.Fatalf("prepare as another name: %v %q", err, out)
	}
	if it, _ := ResolveRef(st, id); it.PreparedBy != "" || it.Status != StatusTodo {
		t.Fatalf("a refused prepare wrote a record: %+v", it)
	}
	out, err := runTodo(t, "prepare", id[:8])
	if err != nil || !strings.Contains(out, "prepared by owner@example.test") {
		t.Fatalf("prepare: %v %q", err, out)
	}
	it, err := ResolveRef(st, id)
	if err != nil || it.PreparedBy != "owner@example.test via Duet" {
		t.Fatalf("prepare record: %v %+v", err, it)
	}
}

func TestLocalPrepareKeepsCaller(t *testing.T) {
	isolatedHome(t)
	who, _ := bus.ResolveAuthoredActor("")
	t.Setenv("BASHY_GATEWAY_CALLER", "owner@example.test")
	t.Setenv("BASHY_GATEWAY_CLIENT", "Duet")
	if out, err := runTodo(t, "add", "local", "--no-sprint"); err != nil {
		t.Fatal(out, err)
	}
	st, err := UserStore(DefaultOwner)
	if err != nil {
		t.Fatal(err)
	}
	items, err := List(st, "")
	if err != nil || len(items) != 1 {
		t.Fatal(err)
	}
	it, err := Prepare(st, items[0].ID, "")
	if err != nil || it.PreparedBy != who || who == "" {
		t.Fatal(it, err, who)
	}
}

func TestGatewayTodoReporter(t *testing.T) {
	isolatedHome(t)
	bus.SetGatewayRecord("owner@example.test", "Duet")
	t.Cleanup(func() { bus.SetGatewayRecord("", "") })
	if out, err := runTodo(t, "add", "remote", "--no-sprint", "--reporter", "other"); err != nil {
		t.Fatal(out, err)
	}
	st, err := UserStore(DefaultOwner)
	if err != nil {
		t.Fatal(err)
	}
	items, err := List(st, "")
	if err != nil || len(items) != 1 || items[0].Reporter != "owner@example.test via Duet" {
		t.Fatal(items, err)
	}
}

func TestGatewayAssistantWithoutOwnerNamesAssistant(t *testing.T) {
	for _, name := range []string{
		"BASHY_PRINCIPAL", "WEAVE_CONDUCTOR", "BASHY_AGENT_ID", "BASHY_AGENT", "WEAVE_AGENT",
		"BASHY_INSTANCE_UUID", "BASHY_INSTANCE", "BASHY_SESSION_CLAIM",
	} {
		t.Setenv(name, "")
	}
	isolatedHome(t)
	bus.SetGatewayAssistant()
	t.Cleanup(func() { bus.SetGatewayRecord("", "") })
	if out, err := runTodo(t, "add", "win-story", "--no-sprint", "--reporter", "owner@example.test"); err != nil {
		t.Fatalf("todo add: %v\n%s", err, out)
	}
	st, err := UserStore(DefaultOwner)
	if err != nil {
		t.Fatal(err)
	}
	items, err := List(st, "")
	if err != nil || len(items) != 1 || items[0].Reporter != "assistant via gateway" {
		t.Fatalf("reporter: %+v %v", items, err)
	}
	id := items[0].ID
	if out, err := runTodo(t, "prepare", id[:8], "--as", "owner@example.test"); err == nil || !strings.Contains(err.Error(), "different speaker") {
		t.Fatalf("prepare --as should refuse: %v %q", err, out)
	}
	out, err := runTodo(t, "prepare", id[:8])
	if err != nil || !strings.Contains(out, "prepared by assistant via gateway") {
		t.Fatalf("prepare: %v %q", err, out)
	}
	it, err := ResolveRef(st, id)
	if err != nil || it.PreparedBy != "assistant via gateway" {
		t.Fatalf("prepare record: %v %+v", err, it)
	}
}
