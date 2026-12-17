// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

package todo

import (
	"strings"
	"testing"
)

// Sprint 908: prepare is the one way a story becomes ready, it records who,
// when and a digest of the text, and an edit of the text returns it to todo.
func TestPrepareRecordsReadyAndEditReturnsToTodo(t *testing.T) {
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
	if !Unprepared(items[0]) {
		t.Fatal("a filed story must be unprepared")
	}

	out, err := runTodo(t, "prepare", id[:8], "--as", "stand-in-preparer")
	if err != nil || !strings.Contains(out, "ready "+id[:8]) {
		t.Fatalf("prepare: %v %q", err, out)
	}
	it, err := ResolveRef(st, id)
	if err != nil {
		t.Fatal(err)
	}
	if it.Status != StatusReady || it.PreparedBy != "stand-in-preparer" || it.Prepared == nil || it.PreparedDigest != StoryDigest(it) {
		t.Fatalf("prepare record: status=%q by=%q at=%v digest=%q", it.Status, it.PreparedBy, it.Prepared, it.PreparedDigest)
	}
	if Unprepared(it) {
		t.Fatal("a prepared story must pass the gate")
	}
	if out, err := runTodo(t, "show", id[:8]); err != nil || !strings.Contains(out, "prepared") || !strings.Contains(out, "by stand-in-preparer") {
		t.Fatalf("show must name the preparer: %v %q", err, out)
	}

	// An edit that leaves the text alone keeps it ready.
	if out, err := runTodo(t, "edit", id[:8], "--priority", "p1"); err != nil || strings.Contains(out, "status unchanged") {
		t.Fatalf("priority edit: %v %q", err, out)
	}
	if it, _ = ResolveRef(st, id); it.Status != StatusReady {
		t.Fatalf("priority edit changed status to %q", it.Status)
	}
	// An edit of the text leaves the status alone: it marks the prepare
	// record stale and says so, naming the command that refreshes it.
	out, err = runTodo(t, "edit", id[:8], "--note", "the scope grew")
	if err != nil || !strings.Contains(out, "status unchanged") || !strings.Contains(out, "bashy todo prepare") {
		t.Fatalf("text edit: %v %q", err, out)
	}
	if it, _ = ResolveRef(st, id); it.Status != StatusReady || !ReadyStale(it) || !Unprepared(it) {
		t.Fatalf("after text edit: status=%q stale=%v", it.Status, ReadyStale(it))
	}

	// A direct edit of the file (no verb) makes a ready story stale.
	if _, err := Prepare(st, id, "stand-in-preparer"); err != nil {
		t.Fatal(err)
	}
	it, _ = ResolveRef(st, id)
	it.Body = "edited in the file"
	if _, err := st.Save(it); err != nil {
		t.Fatal(err)
	}
	if it, _ = ResolveRef(st, id); !ReadyStale(it) || !Unprepared(it) {
		t.Fatal("a ready story edited in its file must read as stale")
	}
}

func TestReadyAndSubmittedHaveOneWriterEach(t *testing.T) {
	isolatedHome(t)
	if out, err := runTodo(t, "add", "seed story", "--no-sprint"); err != nil {
		t.Fatalf("todo add: %v\n%s", err, out)
	}
	st, _ := UserStore(DefaultOwner)
	items, _ := List(st, "")
	id := items[0].ID
	for status, fix := range map[string]string{StatusReady: "bashy todo prepare", StatusSubmitted: "bashy sprint submit"} {
		out, err := runTodo(t, "status", id[:8], status)
		if err == nil || !strings.Contains(err.Error(), fix) {
			t.Fatalf("status %s: want refusal naming %q, got %v %q", status, fix, err, out)
		}
		out, err = runTodo(t, "add", "another", "--no-sprint", "--status", status)
		if err == nil || !strings.Contains(err.Error(), "todo prepare") {
			t.Fatalf("add --status %s: want refusal, got %v %q", status, err, out)
		}
	}
	// A story in someone's hands is past preparation.
	if _, err := SetStatus(st, id, StatusDoing); err != nil {
		t.Fatal(err)
	}
	if _, err := Prepare(st, id, "x"); err == nil || !strings.Contains(err.Error(), "not yet started") {
		t.Fatalf("prepare of a doing story: %v", err)
	}
	if !IsOpen(StatusReady) || !IsOpen(StatusSubmitted) || IsClosed(StatusSubmitted) {
		t.Fatal("ready and submitted are open states")
	}
}

func TestRequeueKeepsAValidPrepareRecord(t *testing.T) {
	isolatedHome(t)
	if out, err := runTodo(t, "add", "seed story", "--no-sprint"); err != nil {
		t.Fatalf("todo add: %v\n%s", err, out)
	}
	st, _ := UserStore(DefaultOwner)
	items, _ := List(st, "")
	it := items[0]
	if RequeueStatus(it) != StatusTodo {
		t.Fatal("a never-prepared story requeues as todo")
	}
	it, err := Prepare(st, it.ID, "stand-in-preparer")
	if err != nil {
		t.Fatal(err)
	}
	it.Status = StatusAssigned
	if RequeueStatus(it) != StatusReady {
		t.Fatal("an unchanged prepared story requeues as ready")
	}
	it.Body = "changed while assigned"
	if RequeueStatus(it) != StatusTodo {
		t.Fatal("a story whose text changed requeues as todo")
	}
}
