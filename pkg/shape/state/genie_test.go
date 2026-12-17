package state

import (
	"testing"
	"time"
)

func TestGenieAccessAndLearn(t *testing.T) {
	for _, result := range []string{"kept", "retired", "reverted"} {
		home := t.TempDir()
		if err := SetAuto(home, true); err != nil {
			t.Fatal(err)
		}
		s, _ := OpenAt(home, "notes", "p")
		if err := s.Write(State{ActiveRevision: "a"}); err != nil {
			t.Fatal(err)
		}
		if err := StartGenie(home, "notes", "p", "a", "idea", "one line", false); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 5; i++ {
			n, e := GenieAccess(home, "notes", "p", "open", "")
			if e != nil || (n != nil) != (i == 0) {
				t.Fatal(i, n, e)
			}
		}
		st, _ := s.Read()
		if !st.Genie.Due(time.Now()) || st.Genie.First.IsZero() {
			t.Fatal(st)
		}
		if result == "kept" {
			if _, e := GenieAccess(home, "notes", "p", "keep", "a"); e != nil {
				t.Fatal(e)
			}
		} else {
			st.FinishGenie(result)
			if e := s.Write(st); e != nil {
				t.Fatal(e)
			}
		}
		if GeniePending(home, "notes", "p") || GenieWeight(home, "notes", "p", "idea") != map[string]int{"kept": 1, "retired": -1, "reverted": -1}[result] {
			t.Fatal(result)
		}
	}
}
