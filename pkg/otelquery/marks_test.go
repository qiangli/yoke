package otelquery

import (
	"testing"
	"time"
)

func TestMarksWindowAndRate(t *testing.T) {
	for in, want := range map[string]time.Duration{"1d": 24 * time.Hour, "7d": 168 * time.Hour, "12h": 12 * time.Hour} {
		if got, err := ParseWindow(in); err != nil || got != want {
			t.Fatalf("ParseWindow(%q) = %v, %v", in, got, err)
		}
	}
	if _, err := ParseWindow("week"); err == nil {
		t.Fatal("a bad window was accepted")
	}
	saved := BoardMarks
	t.Cleanup(func() { BoardMarks = saved })
	BoardMarks = func(from, now time.Time) (Marks, error) { return Marks{Closed: 14, Source: MarksFromEvents}, nil }
	m, err := ReadMarks("7d", time.Now())
	if err != nil || m.ClosedPerDay != 2 || m.Schema != MarksSchema || m.Window != "7d" {
		t.Fatalf("marks = %+v, %v", m, err)
	}
}
