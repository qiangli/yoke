package ladder

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestValidPointsAndInitialRating(t *testing.T) {
	tests := []struct {
		points Points
		valid  bool
		rating float64
		split  bool
		err    bool
	}{
		{1, true, 1300, false, false},
		{2, true, 1450, false, false},
		{3, true, 1550, false, false},
		{5, true, 1700, false, false},
		{8, true, 1850, false, false},
		{0, false, 0, false, true},
		{4, false, 0, false, true},
		{13, false, 0, true, true},
		{21, false, 0, true, true},
	}
	for _, test := range tests {
		t.Run("points", func(t *testing.T) {
			if got := ValidPoints(test.points); got != test.valid {
				t.Fatalf("ValidPoints(%d) = %t, want %t", test.points, got, test.valid)
			}
			got, err := StoryInitialRating(test.points)
			if errors.Is(err, ErrSplit) != test.split || (err != nil) != test.err || got != test.rating {
				t.Fatalf("StoryInitialRating(%d) = (%v, %v), want rating %v, split %t, error %t", test.points, got, err, test.rating, test.split, test.err)
			}
		})
	}
}

func TestCapsAndWithinCap(t *testing.T) {
	tests := []struct {
		points Points
		cap    Cap
	}{
		{1, Cap{15, 5 * time.Minute}},
		{2, Cap{25, 8 * time.Minute}},
		{3, Cap{35, 12 * time.Minute}},
		{5, Cap{55, 20 * time.Minute}},
		{8, Cap{80, 30 * time.Minute}},
	}
	for _, test := range tests {
		got, ok := CapFor(test.points)
		if !ok || got != test.cap {
			t.Fatalf("CapFor(%d) = (%#v, %t), want (%#v, true)", test.points, got, ok, test.cap)
		}
		if !WithinCap(test.points, test.cap.Turns, test.cap.Wall) {
			t.Fatalf("WithinCap(%d, cap boundary) = false", test.points)
		}
		if WithinCap(test.points, test.cap.Turns+1, test.cap.Wall) || WithinCap(test.points, test.cap.Turns, test.cap.Wall+time.Nanosecond) {
			t.Fatalf("WithinCap(%d) accepted an over-cap value", test.points)
		}
	}
	if _, ok := CapFor(4); ok || WithinCap(4, 0, 0) {
		t.Fatal("invalid points have a cap")
	}
}

func TestOverCapFailure(t *testing.T) {
	tests := []struct {
		name   string
		points Points
		turns  int
		wall   time.Duration
		want   bool
	}{
		{"at double cap", 1, 30, 10 * time.Minute, false},
		{"over double turns", 1, 31, 10 * time.Minute, true},
		{"over double wall", 1, 30, 10*time.Minute + time.Nanosecond, true},
		{"under double cap", 8, 160, 60 * time.Minute, false},
		{"invalid points", 4, 0, 0, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := OverCapFailure(test.points, test.wall, test.turns); got != test.want {
				t.Fatalf("OverCapFailure(%d, %s, %d) = %t, want %t", test.points, test.wall, test.turns, got, test.want)
			}
		})
	}
}

func TestOutcomeScoresAndClassification(t *testing.T) {
	tests := []struct {
		name         string
		turns        int
		wall         time.Duration
		accepted     bool
		reworkRounds int
		falseDone    bool
		want         OutcomeKind
		score        float64
	}{
		{"accepted", 15, 5 * time.Minute, true, 0, false, OutcomeAccepted, 1},
		{"over turns", 16, 5 * time.Minute, true, 0, false, OutcomeAcceptedOverCap, .5},
		{"over wall", 15, 5*time.Minute + time.Nanosecond, true, 0, false, OutcomeAcceptedOverCap, .5},
		{"one rework wins over cap", 16, 5 * time.Minute, true, 1, false, OutcomeReworked, .5},
		{"two reworks fails", 15, 5 * time.Minute, true, 2, false, OutcomeFailed, 0},
		{"not accepted", 15, 5 * time.Minute, false, 0, false, OutcomeFailed, 0},
		{"false done wins", 15, 5 * time.Minute, true, 0, true, OutcomeFalseDone, 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := ClassifyDelivery(1, test.turns, test.wall, test.accepted, test.reworkRounds, test.falseDone)
			if got != test.want || OutcomeScore(got) != test.score {
				t.Fatalf("ClassifyDelivery = %v / score %v, want %v / %v", got, OutcomeScore(got), test.want, test.score)
			}
		})
	}
	if OutcomeScore(OutcomeAbandoned) != 0 {
		t.Fatal("abandoned outcome must score zero")
	}
}

func TestEstimateMissAndPenalty(t *testing.T) {
	tests := []struct {
		name      string
		estimated Points
		turns     int
		wall      time.Duration
		want      int
	}{
		{"one point hit", 1, 15, 5 * time.Minute, 0},
		{"one point just over", 1, 16, 5 * time.Minute, 1},
		{"two point lower-bound turn", 2, 16, 8 * time.Minute, 0},
		{"two point lower-bound wall", 2, 25, 5*time.Minute + time.Nanosecond, 0},
		{"two point fits one", 2, 15, 5 * time.Minute, 1},
		{"five point fits two", 5, 25, 8 * time.Minute, 2},
		{"three point to five", 3, 36, 12 * time.Minute, 1},
		{"eight point beyond", 8, 81, 30 * time.Minute, 1},
		{"one point beyond eight", 1, 81, 30 * time.Minute, 5},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := EstimateMiss(test.estimated, test.turns, test.wall); got != test.want {
				t.Fatalf("EstimateMiss(%d, %d, %s) = %d, want %d", test.estimated, test.turns, test.wall, got, test.want)
			}
		})
	}
	for _, test := range []struct {
		miss int
		want float64
	}{{0, 0}, {1, .5}, {2, 1}, {8, 1}} {
		if got := EstimatePenalty(test.miss); got != test.want {
			t.Fatalf("EstimatePenalty(%d) = %v, want %v", test.miss, got, test.want)
		}
	}
}

func TestEstimateMissInvalidFailsClosed(t *testing.T) {
	if got := EstimateMiss(13, 1, time.Minute); got != 5 {
		t.Fatalf("invalid estimate miss = %d, want 5", got)
	}
}

func TestPointScaleTextComesFromTheLadder(t *testing.T) {
	text := PointScaleText()
	for _, p := range []Points{1, 2, 3, 5, 8} {
		limit, ok := CapFor(p)
		if !ok {
			t.Fatalf("missing cap for %d points", p)
		}
		want := fmt.Sprintf("%d = %d min", p, limit.Wall/time.Minute)
		if !strings.Contains(text, want) {
			t.Errorf("point scale %q missing %q", text, want)
		}
	}
}
