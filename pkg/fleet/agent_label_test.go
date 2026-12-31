package fleet

import "testing"

// Every place that names an agent shows the level `agent list` shows, and says
// the same about how it is known.
func TestLabelsShowTheListedLevel(t *testing.T) {
	cat := New()
	ladder, err := cat.Ladder()
	if err != nil {
		t.Fatal(err)
	}
	standings, _ := cat.Standings(ladder)
	labels, checked := Labels(), 0
	for _, s := range standings {
		if a, _ := cat.Agent(s.Agent); a.Band > 0 {
			continue // a cascade is listed at the level it serves
		}
		if l := labels(s.Agent); l.Level != s.Band || l.Source != s.Source {
			t.Errorf("%s: label L%d %q, list L%d %q", s.Agent, l.Level, l.Source, s.Band, s.Source)
		}
		checked++
	}
	if checked == 0 {
		t.Fatal("no agent checked")
	}
	for source, want := range map[string]bool{"": false, BandDeclared: false, BandCascade: false, BandMeasured: true, BandDerived: true} {
		if got := (AgentLabel{Level: 3, Source: source}).Measured(); got != want {
			t.Errorf("source %q measured = %t", source, got)
		}
	}
}
