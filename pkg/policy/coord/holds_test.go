package coord

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestHoldHistoryTicketRefreshRelease(t *testing.T) {
	dir := ledger(t)
	s := store{dir}
	holder := queueOwner("worker")
	spec := acquireSpec{req: Request{Ref: ParseRef("slot"), Holder: holder, Intent: "private prompt"}}
	ticket, leave, err := s.enqueue(spec, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	defer leave()
	tickets, err := readQueue(dir)
	if err != nil {
		t.Fatal(err)
	}
	spec.ticket = ticket
	grant, err := s.acquire(spec)
	if err != nil {
		t.Fatal(err)
	}
	wait := grant.Claim.AcquiredAt.Sub(tickets[0].EnqueuedAt)
	if err := CancelWait(dir, ticket, holder); err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireResource(dir, "slot", holder, "", false); err != nil {
		t.Fatal(err)
	}
	rows, now, err := HoldHistory(dir)
	if err != nil || len(rows) != 1 || !rows[0].Active || rows[0].Wait != wait || rows[0].End != now {
		t.Fatalf("active %+v, %v", rows, err)
	}
	if err := ReleaseResource(dir, "slot", holder); err != nil {
		t.Fatal(err)
	}
	rows, _, err = HoldHistory(dir)
	if err != nil || len(rows) != 1 || rows[0].Active || rows[0].Wait != wait || rows[0].Holder != "worker" || rows[0].End.Before(now) || rows[0].Start != grant.Claim.AcquiredAt {
		t.Fatalf("completed %+v, %v", rows, err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "holds.history"))
	if err != nil || bytes.Contains(b, []byte("private")) {
		t.Fatalf("unsafe sample %s, %v", b, err)
	}
}

func TestHoldHistoryExpiryAndRedaction(t *testing.T) {
	start := time.Now()
	c := &Claim{Resource: "/private/path", Mode: ModeLease, Holder: queueOwner("sk-example-key"), AcquiredAt: start, Heartbeat: start}
	h, ok := measuredHold(c, start.Add(2*TTL))
	if !ok || h.Active || h.End.Sub(start) != TTL || h.Resource == "name:/private/path" || h.Holder == c.Holder.Name {
		t.Fatalf("%+v", h)
	}
	c.Mode = ModeAnnounce
	if _, ok := measuredHold(c, start.Add(time.Minute)); ok {
		t.Fatal("advisory claim counted")
	}
}
