package meet

import (
	"io"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
)

func TestTellResolvesRoomRosterBeforeHostInstances(t *testing.T) {
	store := meetInstances(t)
	oldResolve := bus.FleetResolveName
	bus.FleetResolveName = canonAgent
	t.Cleanup(func() { bus.FleetResolveName = oldResolve })

	seats := []string{"roster-alpha", "roster-beta", "roster-gamma"}
	nicks := []string{"Ada", "Bea", "Cy"}
	st := boardWith(t, seats...)
	catalog := fleet.New()
	for i, seat := range seats {
		if err := catalog.SaveAgent(fleet.Agent{Name: seat, Nick: nicks[i], Tool: "claude", Model: "opus5"}); err != nil {
			t.Fatal(err)
		}
		family := fleet.Family{Name: seat, Policy: "single", Bindings: []string{"claude:opus5"}}
		if _, err := store.Open(family, fleet.OpenOptions{Label: nicks[i] + "-elsewhere"}); err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			if _, err := store.Open(family, fleet.OpenOptions{Label: nicks[i] + "-also-elsewhere"}); err != nil {
				t.Fatal(err)
			}
		}
	}

	for i, from := range seats {
		next := (i + 1) % len(seats)
		for _, to := range []string{seats[next], "@" + strings.ToLower(nicks[next])} {
			t.Run(from+"/"+to, func(t *testing.T) {
				before := transcriptLen(t, st)
				cmd := newTellCmd()
				cmd.SetOut(io.Discard)
				cmd.SetErr(io.Discard)
				cmd.SetArgs([]string{st.ID, "--as", from, "--to", to, "hello"})
				if err := cmd.Execute(); err != nil {
					t.Fatal(err)
				}
				events, err := readTranscript(st.ID)
				if err != nil || len(events) != before+1 {
					t.Fatalf("read transcript: got %d events, want %d (%v)", len(events), before+1, err)
				}
				if ev := events[before]; ev.Speaker != from || ev.To != seats[next] || ev.ToParty != nil {
					t.Fatalf("recorded %q to %q with party %+v, want %q to %q",
						ev.Speaker, ev.To, ev.ToParty, from, seats[next])
				}
			})
		}
	}

	t.Run("ambiguous room nickname", func(t *testing.T) {
		agent, ok := catalog.Agent(seats[1])
		if !ok {
			t.Fatalf("missing agent %q", seats[1])
		}
		agent.Nick = nicks[0]
		if err := catalog.SaveAgent(agent); err != nil {
			t.Fatal(err)
		}
		before := transcriptLen(t, st)
		_, err := PostAs(st.ID, seats[2], nicks[0], "do not send")
		if err == nil || !strings.Contains(err.Error(), "["+bus.ReasonAmbiguous+"]") ||
			!strings.Contains(err.Error(), "use --to") || !strings.Contains(err.Error(), seats[0]) ||
			!strings.Contains(err.Error(), seats[1]) || transcriptLen(t, st) != before {
			t.Fatalf("expected an actionable ambiguity with no transcript write, got %v", err)
		}
		for _, to := range seats[:2] {
			ev, err := PostAs(st.ID, seats[2], to, "exact name")
			if err != nil || ev.To != to {
				t.Fatalf("exact name %q: got %q (%v)", to, ev.To, err)
			}
		}
	})
}

func TestPostAs_RoomInstanceLabelAndMembership(t *testing.T) {
	store := meetInstances(t)
	seated := openInst(t, store, "claude+2")
	unseated := openInst(t, store, "Unseated")
	elsewhere := openInst(t, store, "Elsewhere")
	st := boardWith(t, "codex", seated.UUID)
	other := *st
	other.Topic = "Other room"
	other.ID = newID(other.Topic, fixedNow())
	other.Participants = []string{"codex", elsewhere.UUID}
	if err := other.save(); err != nil {
		t.Fatal(err)
	}

	ev, err := PostAs(st.ID, "codex", "@CLAUDE+2", "hello")
	if err != nil || ev.To != seated.UUID || ev.ToParty == nil || ev.ToParty.Label != seated.Label {
		t.Fatalf("instance label: got %q with party %+v (%v)", ev.To, ev.ToParty, err)
	}
	for _, target := range []fleet.Instance{unseated, elsewhere} {
		t.Run(target.Label, func(t *testing.T) {
			before, otherBefore := transcriptLen(t, st), transcriptLen(t, &other)
			_, err := PostAs(st.ID, "codex", target.Label, "do not send")
			want := roomRecipientNotSeated(st, target.UUID).Error()
			if err == nil || err.Error() != want {
				t.Fatalf("got %v, want %q", err, want)
			}
			if transcriptLen(t, st) != before || transcriptLen(t, &other) != otherBefore {
				t.Fatal("refused post wrote to a transcript")
			}
		})
	}
}
