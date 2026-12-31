package team

import "testing"

// TestReviewLiveStarterCycle is Gita's regression test from gita-cycle-test.go:
// two live members naming one another as starter must not resolve as mutual
// bosses leaving no way up.
func TestReviewLiveStarterCycle(t *testing.T) {
	a := Member{Name: "first", State: "live", Starter: "second"}
	b := Member{Name: "second", State: "live", Starter: "first"}
	ctx := BossContext{Members: map[string]Member{a.Name: a, b.Name: b}}
	x, y := BossOf(a, ctx), BossOf(b, ctx)
	if x.Member == b.Name && y.Member == a.Name {
		t.Fatalf("mutual bosses leave no way up: %+v and %+v", x, y)
	}
}

func TestBossOfCycles(t *testing.T) {
	byName := func(ms ...Member) map[string]Member {
		out := make(map[string]Member, len(ms))
		for _, m := range ms {
			out[m.Name] = m
		}
		return out
	}

	liveSteward := Member{Name: "greta", State: "live", Seats: []string{"steward"}}
	idleSteward := Member{Name: "greta", State: "idle", Seats: []string{"steward"}}
	liveAssistant := Member{Name: "rilke", State: "live", Seats: []string{"assistant"}}
	idleAssistant := Member{Name: "rilke", State: "idle", Seats: []string{"assistant"}}

	t.Run("live starter pair falls back to steward then assistant then owner", func(t *testing.T) {
		a := Member{Name: "first", State: "live", Starter: "second"}
		b := Member{Name: "second", State: "live", Starter: "first"}

		// Steward running -> steward
		ctxStew := BossContext{Members: byName(a, b, liveSteward, liveAssistant), Steward: "greta", StewardRunning: true, Assistant: "rilke"}
		for _, m := range []Member{a, b} {
			got := BossOf(m, ctxStew)
			if got.Kind != "steward" || got.Role != "steward" || got.Member != "greta" || !got.Watched {
				t.Fatalf("with steward: BossOf(%s) = %+v, want steward/greta", m.Name, got)
			}
		}

		// Steward idle, assistant running -> assistant
		ctxAsst := BossContext{Members: byName(a, b, idleSteward, liveAssistant), Steward: "greta", Assistant: "rilke"}
		for _, m := range []Member{a, b} {
			got := BossOf(m, ctxAsst)
			if got.Kind != "assistant" || got.Role != "assistant" || got.Member != "rilke" || !got.Watched {
				t.Fatalf("with assistant: BossOf(%s) = %+v, want assistant/rilke", m.Name, got)
			}
		}

		// Nobody running above -> owner
		ctxOwner := BossContext{Members: byName(a, b, idleSteward, idleAssistant), Steward: "greta", Assistant: "rilke"}
		for _, m := range []Member{a, b} {
			got := BossOf(m, ctxOwner)
			if got.Kind != "owner" || got.Role != "owner" || got.Watched || got.IsAgent() {
				t.Fatalf("nobody above: BossOf(%s) = %+v, want owner", m.Name, got)
			}
		}
	})

	t.Run("assigned boss cycle running and idle", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			aState string
			bState string
		}{
			{"both live", "live", "live"},
			{"one idle", "live", "idle"},
			{"both idle", "idle", "idle"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				a := Member{Name: "alpha", State: tc.aState, AssignedBoss: "beta"}
				b := Member{Name: "beta", State: tc.bState, AssignedBoss: "alpha"}

				ctxStew := BossContext{Members: byName(a, b, liveSteward), Steward: "greta", StewardRunning: true}
				if got := BossOf(a, ctxStew); got.Kind != "steward" || got.Member != "greta" {
					t.Fatalf("BossOf(alpha) with steward = %+v, want steward/greta", got)
				}
				if got := BossOf(b, ctxStew); got.Kind != "steward" || got.Member != "greta" {
					t.Fatalf("BossOf(beta) with steward = %+v, want steward/greta", got)
				}

				ctxOwner := BossContext{Members: byName(a, b)}
				if got := BossOf(a, ctxOwner); got.Kind != "owner" || got.Role != "owner" {
					t.Fatalf("BossOf(alpha) without upper = %+v, want owner", got)
				}
				if got := BossOf(b, ctxOwner); got.Kind != "owner" || got.Role != "owner" {
					t.Fatalf("BossOf(beta) without upper = %+v, want owner", got)
				}
			})
		}
	})

	t.Run("mixed assigned and starter cycle", func(t *testing.T) {
		a := Member{Name: "alpha", State: "live", AssignedBoss: "beta"}
		b := Member{Name: "beta", State: "live", Starter: "alpha"}
		ctx := BossContext{Members: byName(a, b, liveAssistant), Assistant: "rilke"}
		if got := BossOf(a, ctx); got.Kind != "assistant" || got.Member != "rilke" {
			t.Fatalf("BossOf(alpha) = %+v, want assistant/rilke", got)
		}
		if got := BossOf(b, ctx); got.Kind != "assistant" || got.Member != "rilke" {
			t.Fatalf("BossOf(beta) = %+v, want assistant/rilke", got)
		}
	})

	t.Run("loop of three starters all live", func(t *testing.T) {
		a := Member{Name: "one", State: "live", Starter: "two"}
		b := Member{Name: "two", State: "live", Starter: "three"}
		c := Member{Name: "three", State: "live", Starter: "one"}
		ctxOwner := BossContext{Members: byName(a, b, c)}
		for _, m := range []Member{a, b, c} {
			if got := BossOf(m, ctxOwner); got.Kind != "owner" || got.Role != "owner" {
				t.Fatalf("loop of 3 (owner): BossOf(%s) = %+v, want owner", m.Name, got)
			}
		}
		ctxStew := BossContext{Members: byName(a, b, c, liveSteward), Steward: "greta", StewardRunning: true}
		for _, m := range []Member{a, b, c} {
			if got := BossOf(m, ctxStew); got.Kind != "steward" || got.Member != "greta" {
				t.Fatalf("loop of 3 (steward): BossOf(%s) = %+v, want steward/greta", m.Name, got)
			}
		}
	})

	t.Run("loop of three with idle middle row", func(t *testing.T) {
		a := Member{Name: "one", State: "live", Starter: "two"}
		b := Member{Name: "two", State: "idle", Starter: "three"}
		c := Member{Name: "three", State: "live", Starter: "one"}
		ctx := BossContext{Members: byName(a, b, c, liveAssistant), Assistant: "rilke"}
		for _, m := range []Member{a, b, c} {
			if got := BossOf(m, ctx); got.Kind != "assistant" || got.Member != "rilke" {
				t.Fatalf("loop of 3 mixed idle/live: BossOf(%s) = %+v, want assistant/rilke", m.Name, got)
			}
		}
	})

	t.Run("loop of three assigned bosses with idle row", func(t *testing.T) {
		a := Member{Name: "one", State: "live", AssignedBoss: "two"}
		b := Member{Name: "two", State: "idle", AssignedBoss: "three"}
		c := Member{Name: "three", State: "live", AssignedBoss: "one"}
		ctx := BossContext{Members: byName(a, b, c)}
		for _, m := range []Member{a, b, c} {
			if got := BossOf(m, ctx); got.Kind != "owner" || got.Role != "owner" {
				t.Fatalf("loop of 3 assigned: BossOf(%s) = %+v, want owner", m.Name, got)
			}
		}
	})
}
