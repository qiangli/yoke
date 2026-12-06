package meet

import (
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
)

func openMainLineInstances(t *testing.T, store *fleet.InstanceStore, labels ...string) []fleet.Instance {
	t.Helper()
	t.Setenv("BASHY_SESSION_CLAIM", "")
	oldClaim := bus.CurrentSessionClaim
	bus.CurrentSessionClaim = func(string) string { return "session-claim" }
	t.Cleanup(func() { bus.CurrentSessionClaim = oldClaim })

	fam := fleet.Family{
		Name:     "claude-opus5",
		Display:  "claude",
		Policy:   fleet.PolicySingle,
		Bindings: []string{"claude:opus5"},
	}
	out := make([]fleet.Instance, 0, len(labels))
	for _, label := range labels {
		inst, err := store.Open(fam, fleet.OpenOptions{Label: label})
		if err != nil {
			t.Fatalf("open instance %q: %v", label, err)
		}
		out = append(out, inst)
	}
	return out
}

func TestCanonicalizePreservesExtensionLabels(t *testing.T) {
	nickOf := pinFleet(t)

	sf := &sessionFlags{
		participants: []string{
			"claude",
			"claude+2",
			"claude-opus",
			"claude-opus+2",
			nickOf("claude-fable5") + "+2",
		},
	}
	sf.canonicalizeRoster()

	want := []string{"claude", "claude+2", "claude-opus5", "claude-opus5+2", "claude-fable5+2"}
	for i, got := range sf.participants {
		if got != want[i] {
			t.Errorf("participant %d = %q, want %q", i, got, want[i])
		}
	}

	// Live instance labels stay as instance seats even if a catalog alias exists.
	store := meetInstances(t)
	openMainLineInstances(t, store, "claude", "claude+2")
	prevMain := bus.IsMainLineTool
	bus.IsMainLineTool = func(name string) bool { return strings.EqualFold(name, "claude") }
	t.Cleanup(func() { bus.IsMainLineTool = prevMain })

	cat := fleet.New()
	if err := cat.SaveAgent(fleet.Agent{Name: "claude-opus5", Nick: "claude", Tool: "claude", Model: "opus5"}); err != nil {
		t.Fatal(err)
	}

	sfLive := &sessionFlags{participants: []string{"claude", "@CLAUDE+2"}}
	sfLive.canonicalizeRoster()
	if sfLive.participants[0] != "claude" || sfLive.participants[1] != "claude+2" {
		t.Fatalf("live instance labels collapsed or rewritten: %+v", sfLive.participants)
	}
}

func TestOpen_TwoInstancesMainLineLabels(t *testing.T) {
	t.Run("two live instances on same binding without catalog claude entry", func(t *testing.T) {
		pinFleet(t)
		store := meetInstances(t)
		prevAgents := registeredAgentFn
		registeredAgentFn = fleet.New().Agent
		t.Cleanup(func() { registeredAgentFn = prevAgents })

		openMainLineInstances(t, store, "claude", "claude+2")

		st, err := (&sessionFlags{
			topic:        "two instances",
			board:        true,
			participants: []string{"claude", "claude+2"},
		}).newState()
		if err != nil {
			t.Fatalf("newState refused two live main-line instances: %v", err)
		}
		if len(st.Participants) != 2 || st.Participants[0] != "claude" || st.Participants[1] != "claude+2" {
			t.Fatalf("participants = %v, want [claude claude+2]", st.Participants)
		}
	})

	t.Run("registered base allows +N extension seat", func(t *testing.T) {
		st, err := (&sessionFlags{
			topic:        "base plus extension",
			board:        true,
			participants: []string{"claude", "claude+2"},
		}).newState()
		if err != nil {
			t.Fatalf("newState refused claude + claude+2: %v", err)
		}
		if len(st.Participants) != 2 || st.Participants[0] != "claude" || st.Participants[1] != "claude+2" {
			t.Fatalf("participants = %v, want [claude claude+2]", st.Participants)
		}
	})

	t.Run("unregistered base extension is still refused", func(t *testing.T) {
		pinFleet(t)
		meetInstances(t)
		_, err := (&sessionFlags{
			topic:        "bad extension",
			board:        true,
			participants: []string{"not-registered+2"},
		}).newState()
		if err == nil || !strings.Contains(err.Error(), "not a registered agent") || !strings.Contains(err.Error(), "bashy agent list") {
			t.Fatalf("expected unregistered refusal with bashy agent list, got %v", err)
		}
	})

	t.Run("retired extension label is refused with retired guidance", func(t *testing.T) {
		pinFleet(t)
		store := meetInstances(t)
		insts := openMainLineInstances(t, store, "claude", "claude+2")
		if _, err := store.Retire(insts[1].UUID, func(fleet.Instance) ([]string, error) { return []string{`{}`}, nil }); err != nil {
			t.Fatal(err)
		}
		_, err := (&sessionFlags{
			topic:        "retired extension",
			board:        true,
			participants: []string{"claude", "claude+2"},
		}).newState()
		if err == nil || !strings.Contains(err.Error(), "retired") {
			t.Fatalf("expected retired error for claude+2, got %v", err)
		}
	})
}

func TestValidate_SeatedTwiceOnlyForSameInstance(t *testing.T) {
	pinFleet(t)
	store := meetInstances(t)
	insts := openMainLineInstances(t, store, "claude", "claude+2")
	i1, i2 := insts[0], insts[1]

	// Two distinct instances on one assistant are allowed.
	if _, err := (&sessionFlags{
		topic:        "distinct instances",
		board:        true,
		participants: []string{"claude", "claude+2"},
	}).newState(); err != nil {
		t.Fatalf("distinct instances rejected: %v", err)
	}

	// Distinct instances may hold participant and facilitator roles.
	if _, err := (&sessionFlags{
		topic:        "distinct roles",
		participants: []string{"claude+2"},
		chair:        "claude",
		secretary:    "codex",
	}).newState(); err != nil {
		t.Fatalf("distinct instances in participant vs facilitator rejected: %v", err)
	}

	// Same instance twice (by label or label+UUID) must be refused.
	for name, participants := range map[string][]string{
		"same label":        {"claude+2", "claude+2"},
		"label case folded": {"claude+2", "CLAUDE+2"},
		"label and uuid":    {"claude+2", i2.UUID},
		"main and uuid":     {"claude", i1.MailAddress()},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := (&sessionFlags{
				topic:        "dup",
				board:        true,
				participants: participants,
			}).newState()
			if err == nil || !strings.Contains(err.Error(), "seated twice") {
				t.Fatalf("%s: expected seated twice error, got %v", name, err)
			}
		})
	}

	// Same instance as participant and facilitator (even spelled via UUID) is refused.
	if _, err := (&sessionFlags{
		topic:        "same instance chair",
		participants: []string{"claude+2"},
		chair:        i2.UUID,
		secretary:    "codex",
	}).newState(); err == nil || !strings.Contains(err.Error(), "cannot be both facilitator and participant") {
		t.Fatalf("expected facilitator/participant conflict for same instance, got %v", err)
	}
}

func TestBoard_TwoInstancesPostAndReadIsolated(t *testing.T) {
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_CAPABILITY_DIR", t.TempDir())
	t.Setenv("USER", "tester")
	store := meetInstances(t)
	insts := openMainLineInstances(t, store, "claude", "claude+2")
	i1, i2 := insts[0], insts[1]

	st, err := (&sessionFlags{
		topic:        "two instances board",
		board:        true,
		participants: []string{"claude", "claude+2"},
	}).newState()
	if err != nil {
		t.Fatalf("newState: %v", err)
	}
	if err := st.save(); err != nil {
		t.Fatal(err)
	}

	// Post from stamped claude instance to claude+2.
	t.Setenv("BASHY_PRINCIPAL", i1.URN())
	t.Setenv("BASHY_SESSION_CLAIM", "sess-1")
	bus.CurrentSessionClaim = func(string) string { return "sess-1" }
	ev1, err := PostAs(st.ID, "claude", "claude+2", "ping plus2")
	if err != nil {
		t.Fatalf("PostAs claude -> claude+2: %v", err)
	}
	if ev1.Speaker != "claude" || ev1.To != "claude+2" {
		t.Fatalf("ev1 = %+v, want Speaker=claude To=claude+2", ev1)
	}

	// Post from stamped claude+2 instance to claude.
	t.Setenv("BASHY_PRINCIPAL", i2.URN())
	t.Setenv("BASHY_SESSION_CLAIM", "sess-2")
	bus.CurrentSessionClaim = func(string) string { return "sess-2" }
	ev2, err := PostAs(st.ID, "claude+2", "claude", "reply main")
	if err != nil {
		t.Fatalf("PostAs claude+2 -> claude: %v", err)
	}
	if ev2.Speaker != "claude+2" || ev2.To != "claude" {
		t.Fatalf("ev2 = %+v, want Speaker=claude+2 To=claude", ev2)
	}

	// Each instance sees only mail directed to itself.
	dir1, _, _, _, err := UnreadRecords(st.ID, readerName("claude"), 0)
	if err != nil || len(dir1) != 1 || dir1[0].Event.Text != "reply main" {
		t.Fatalf("claude unread = %+v (err=%v), want [reply main]", dir1, err)
	}
	dir2, _, _, _, err := UnreadRecords(st.ID, readerName("claude+2"), 0)
	if err != nil || len(dir2) != 1 || dir2[0].Event.Text != "ping plus2" {
		t.Fatalf("claude+2 unread = %+v (err=%v), want [ping plus2]", dir2, err)
	}
}

func TestDeliverShared_SeatsMainLineExtensionLocally(t *testing.T) {
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_CAPABILITY_DIR", t.TempDir())
	pinFleet(t)
	prevAgents := registeredAgentFn
	registeredAgentFn = fleet.New().Agent
	t.Cleanup(func() { registeredAgentFn = prevAgents })
	store := meetInstances(t)
	openMainLineInstances(t, store, "claude", "claude+2")

	ev := SharedEvent{
		ID:      "0192f3a4-7c1e-7000-8000-000000000099",
		RoomID:  "2026-12-05-shared-ext-abcd",
		Topic:   "Shared two instances",
		Session: "task-ext",
		Roster:  []string{"claude@outpostA", "claude+2@outpostA", "codex@outpostB"},
		From:    "codex@outpostB",
		To:      "claude+2@outpostA",
		Body:    "check instance seating",
		At:      fixedNow(),
	}
	filed, err := DeliverShared(ev, "outpostA")
	if err != nil || !filed {
		t.Fatalf("DeliverShared: filed=%v err=%v", filed, err)
	}
	st, err := loadState(ev.RoomID)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Participants) != 2 || st.Participants[0] != "claude" || st.Participants[1] != "claude+2" {
		t.Fatalf("participants = %v, want [claude claude+2]", st.Participants)
	}
	if len(st.Observers) != 1 || st.Observers[0] != "codex@outpostB" {
		t.Fatalf("observers = %v, want [codex@outpostB]", st.Observers)
	}
}
