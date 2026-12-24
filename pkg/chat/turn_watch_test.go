package chat

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/room"
)

var failedAt = time.Date(2026, 12, 24, 1, 13, 58, 848000000, time.UTC)

const limitMessage = "Usage limit reached for 5 hour. Your limit will reset at 2026-12-24 11:44:58"

func fakeWatch(t *testing.T, tool string) *turnWatch {
	t.Helper()
	home := t.TempDir()
	for k, v := range map[string]string{"HOME": home, "BASHY_HOME": home, "BASHY_ROOM_DIR": home + "/room", "BASHY_MB_DIR": home + "/mb", "BASHY_PRINCIPAL": "starter"} {
		t.Setenv(k, v)
	}
	saved := ResolveTurnBrief
	t.Cleanup(func() { ResolveTurnBrief = saved })
	ResolveTurnBrief = func(room.Card) TurnBrief { return TurnBrief{970, "story", "reviewer"} }
	c := room.Card{ID: "worker", PID: os.Getpid(), Joined: time.Now().UTC().Format(time.RFC3339Nano), Tool: tool, Cwd: "/work", Caps: []string{newSteerInboxCap()}, CtlSock: home}
	if err := room.Join(c); err != nil {
		t.Fatal(err)
	}
	w := newTurnWatch(c)
	w.pid = 42
	w.start = failedAt.Add(-3 * time.Second)
	return w
}

func sample(t *testing.T, w *turnWatch, lines ...string) {
	t.Helper()
	path := ".zcode/cli/log/zcode-day.jsonl"
	if w.tool == "muse" {
		path = ".local/share/muse/sessions/year/month/day/fake/session.jsonl"
	}
	path = filepath.Join(w.home, path)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, l := range lines {
		if _, err := fmt.Fprintln(f, l); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(path, failedAt, failedAt); err != nil {
		t.Fatal(err)
	}
}

const zStart = `{"timestamp":"2026-12-24T01:13:57Z","sessionId":"fake","event":"bootstrap.app.startup.runtime_config.completed","context":{"workingDirectory":"/work"}}`
const zFailure = `{"timestamp":"2026-12-24T01:13:58.848Z","sessionId":"fake","event":"turn.failed","status":"failed","error":{"cause":{"code":"model_rate_limited","message":"` + limitMessage + `"}}}`
const zSuccess = `{"timestamp":"2026-12-24T01:14:02Z","sessionId":"fake","event":"turn.completed"}`

func assertStopped(t *testing.T, w *turnWatch, state, to string) room.Card {
	t.Helper()
	for i := 4; i <= 56; i += 4 {
		w.poll(failedAt.Add(time.Duration(i) * time.Second))
	}
	// A geometry refresh must not erase the stop.
	c := w.card
	c.Turn = nil
	if err := room.Join(c); err != nil {
		t.Fatal(err)
	}
	c, ok, err := room.Find(c.ID)
	if err != nil || !ok || c.Turn == nil || c.Turn.State != state {
		t.Fatalf("card %v %v %v", c.Turn, ok, err)
	}
	if !strings.Contains(SummarizeSessions([]room.Card{c}).Sessions[0].Reach, "stopped ("+state+")") {
		t.Fatal("sessions")
	}
	p, err := bus.Posts()
	if err != nil || len(p) != 1 || p[0].To != to || !strings.Contains(p[0].Body, c.Turn.String()) || !strings.Contains(p[0].Body, c.ID) {
		t.Fatalf("board %+v %v", p, err)
	}
	if to == "reviewer" && !strings.Contains(p[0].Body, "sprint 970 story story") {
		t.Fatal(p)
	}
	events, _ := room.Timeline(0)
	n := 0
	for _, e := range events {
		if e.Type == room.EventNotify && e.To == to {
			n++
		}
	}
	if n != 1 {
		t.Fatal(events)
	}
	return c
}
func TestStoppedTurnLimit(t *testing.T) {
	w := fakeWatch(t, "zcode")
	sample(t, w, zStart, zFailure)
	c := assertStopped(t, w, "limit", "reviewer")
	s := c.Turn
	if !s.Since.Equal(failedAt) || !s.Inferred || s.Reset.Format(time.RFC3339) != "2026-12-24T03:44:58Z" || !strings.Contains(s.String(), "inferred") {
		t.Fatal(s)
	}
	// Exercise the real steer path with a clock-independent future refusal.
	copy := *s
	copy.Reset = time.Now().Add(time.Hour)
	c.Turn = &copy
	if _, err := SteerSession(c, "sender", "retry"); err == nil || !strings.Contains(err.Error(), "Usage limit") {
		t.Fatal(err)
	}
	if p, _ := bus.Posts(); len(p) != 1 {
		t.Fatal("queued")
	}
	for _, stamp := range []string{"2026-12-24T04:44:58+01:00", "1798083898"} {
		got := zcodeLimit(failedAt, strings.Replace(limitMessage, "2026-12-24 11:44:58", stamp, 1), 0)
		if got.Inferred || !got.Reset.Equal(s.Reset) {
			t.Fatalf("explicit %s: %v", stamp, got)
		}
	}
	if got := zcodeLimit(failedAt, limitMessage, failedAt.Add(time.Hour).UnixMilli()); got.Inferred || !got.Reset.Equal(failedAt.Add(time.Hour)) {
		t.Fatal(got)
	}
	if got := zcodeLimit(failedAt, "Usage limit reached for 5 hour. Private detail", 0); !got.Blocks(failedAt) || got.Blocks(failedAt.Add(5*time.Hour)) || strings.Contains(got.String(), "Private") {
		t.Fatal(got)
	}
	for _, hour := range []string{"08", "18"} {
		unknown := zcodeLimit(failedAt, strings.Replace(limitMessage, "11:", hour+":", 1), 0)
		if !unknown.Reset.IsZero() || !strings.Contains(unknown.String(), hour+":44:58") || !unknown.Blocks(failedAt) || unknown.Blocks(failedAt.Add(5*time.Hour)) {
			t.Fatal(unknown)
		}
	}
}
func TestStoppedTurnError(t *testing.T) {
	w := fakeWatch(t, "zcode")
	sample(t, w, "{}", "malformed")
	w.Write([]byte("✖ Turn failed\nPress Enter to retry"))
	w.lastWrite = failedAt
	c := assertStopped(t, w, "error", "reviewer")
	if rec, err := SteerSession(c, "sender", "retry"); err != nil || !rec.Queued {
		t.Fatal(rec, err)
	}
}
func museRow(event string) string {
	return fmt.Sprintf(`{"recorded_at":%d,"record_type":"event","stream":{"kind":"session","id":"fake"},"payload_type":"runtime.session","payload":{"kind":"run","run_id":"test","event":%s}}`, failedAt.UnixMicro(), event)
}

var mStart = fmt.Sprintf(`{"recorded_at":%d,"record_type":"event","stream":{"kind":"session","id":"fake"},"payload_type":"runtime.session_start.intake_v3","payload":{"payload":{"route_facts":{"pid":42}}}}`, failedAt.UnixMicro())
var hard = museRow(`{"kind":"context_compaction_fallback","reason":"hard_threshold_failed","can_continue":false}`)
var failed = museRow(`{"kind":"terminal","terminal":"failed","reason":"403"}`)

func TestStoppedTurnTerminal(t *testing.T) {
	w := fakeWatch(t, "muse")
	sample(t, w, mStart, hard, failed)
	c := assertStopped(t, w, "terminal", "reviewer")
	if _, err := SteerSession(c, "sender", "retry"); err == nil || !strings.Contains(err.Error(), "hard_threshold_failed") {
		t.Fatal(err)
	}
	p, _ := bus.Posts()
	if len(p) != 1 || !strings.Contains(p[0].Body, "bashy sprint take 970") {
		t.Fatal(p)
	}
	w = fakeWatch(t, "muse")
	ResolveTurnBrief = func(room.Card) TurnBrief { return TurnBrief{} }
	sample(t, w, mStart, hard, failed)
	assertStopped(t, w, "terminal", "starter")
}
func TestStoppedTurnSilent(t *testing.T) {
	w := fakeWatch(t, "zcode")
	sample(t, w, zStart, zFailure, zSuccess, strings.Replace(zFailure, "fake", "other", 1))
	for _, tail := range []string{"Tool output:\n✖ Turn failed\nPress Enter to retry", "I saw " + limitMessage, "│ ✖ Turn failed\nPress Enter to retry", limitMessage} {
		w.Write([]byte(tail))
		w.lastWrite = failedAt
		w.poll(failedAt.Add(10 * time.Second))
		w.poll(failedAt.Add(30 * time.Second))
	}
	if p, _ := bus.Posts(); len(p) != 0 || w.current != nil {
		t.Fatal(p)
	}
	w = fakeWatch(t, "muse")
	sample(t, w, mStart, hard)
	w.poll(failedAt)
	w.poll(failedAt.Add(time.Minute))
	if w.current != nil {
		t.Fatal("no failed terminal")
	}
	for _, line := range []string{strings.Replace(hard, "false", "true", 1), strings.Replace(hard, "test", "another", 1), strings.Replace(hard, "hard_threshold_failed", "summary_failed", 1)} {
		w.hardRun = ""
		w.muse([]byte(line), "fake")
		if w.muse([]byte(failed), "fake").stop.State != "error" {
			t.Fatal("spurious permanent stop")
		}
	}
}
func TestStoppedTurnRecovery(t *testing.T) {
	w := fakeWatch(t, "zcode")
	sample(t, w, zStart, zFailure)
	c := assertStopped(t, w, "limit", "reviewer")
	now := c.Turn.Reset
	w.poll(now)
	if !c.Turn.Blocks(now.Add(-time.Second)) {
		t.Fatal("early permission")
	}
	if w.current == nil || w.current.Blocks(now) {
		t.Fatal("inference is not proof")
	}
	sample(t, w, strings.Replace(zFailure, "01:13:58", "03:45:00", 1))
	w.poll(now.Add(time.Minute))
	w.poll(now.Add(2 * time.Minute))
	if p, _ := bus.Posts(); len(p) != 2 {
		t.Fatal(p)
	}
	sample(t, w, strings.Replace(zSuccess, "01:14:02", "03:48:00", 1))
	w.poll(now.Add(4 * time.Minute))
	c, _, _ = room.Find(c.ID)
	if c.Turn != nil || reachLabel(c) != "steerable" {
		t.Fatal(c.Turn)
	}
	if r, err := SteerSession(c, "sender", "retry"); err != nil || !r.Queued {
		t.Fatal(r, err)
	}
	w.observe(turnEvent{stop: &room.TurnStop{State: "limit", Since: now, Reset: now.Add(time.Hour)}}, now)
	w.poll(now.Add(time.Minute))
	w.poll(now.Add(time.Hour))
	if w.current != nil {
		t.Fatal("confirmed reset")
	}
}
