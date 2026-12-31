package team

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/steward"
)

func TestBossOf(t *testing.T) {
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
	liveManager := Member{Name: "solvei", State: "leased", Sprint: 7, Seats: []string{"conductor:7"}}
	idleManager := Member{Name: "solvei", State: "idle", Sprint: 7, Seats: []string{"conductor:7"}}
	liveParent := Member{Name: "parent", State: "live"}
	idleParent := Member{Name: "parent", State: "idle"}
	liveGrand := Member{Name: "grand", State: "live"}
	idleParentWithGrand := Member{Name: "parent", State: "idle", Starter: "grand"}

	cases := []struct {
		name        string
		m           Member
		ctx         BossContext
		wantKind    string
		wantRole    string
		wantMember  string
		wantRunning bool
		wantWatched bool
		wantAgent   bool
	}{
		{
			name:        "sprint worker with live manager",
			m:           Member{Name: "child", Sprint: 7, Starter: "parent"},
			ctx:         BossContext{Members: byName(liveManager, liveParent, liveSteward, liveAssistant), Steward: "greta", Assistant: "rilke"},
			wantKind:    "manager",
			wantRole:    "conductor:7",
			wantMember:  "solvei",
			wantRunning: true,
			wantWatched: true,
			wantAgent:   true,
		},
		{
			name:        "sprint worker with idle manager and live steward",
			m:           Member{Name: "child", Sprint: 7},
			ctx:         BossContext{Members: byName(idleManager, liveSteward, liveAssistant), Steward: "greta", Assistant: "rilke"},
			wantKind:    "manager",
			wantRole:    "conductor:7",
			wantMember:  "solvei",
			wantRunning: false,
			wantWatched: true,
			wantAgent:   true,
		},
		{
			name:        "sprint worker with nobody running above",
			m:           Member{Name: "child", Sprint: 7},
			ctx:         BossContext{Members: byName(idleManager, idleSteward, idleAssistant), Steward: "greta", Assistant: "rilke"},
			wantKind:    "manager",
			wantRole:    "conductor:7",
			wantMember:  "solvei",
			wantRunning: false,
			wantWatched: false,
			wantAgent:   true,
		},
		{
			name:        "sprint worker with vacant manager and nobody running above",
			m:           Member{Name: "child", Sprint: 7},
			ctx:         BossContext{Members: byName()},
			wantKind:    "manager",
			wantRole:    "conductor:7",
			wantMember:  "",
			wantRunning: false,
			wantWatched: false,
			wantAgent:   true,
		},
		{
			name:        "sprint manager reports to running steward, never itself",
			m:           liveManager,
			ctx:         BossContext{Members: byName(liveManager, liveSteward, liveAssistant), Steward: "greta", Assistant: "rilke"},
			wantKind:    "steward",
			wantRole:    "steward",
			wantMember:  "greta",
			wantRunning: true,
			wantWatched: true,
			wantAgent:   true,
		},
		{
			name:        "sprint manager with no steward reports to running assistant",
			m:           liveManager,
			ctx:         BossContext{Members: byName(liveManager, idleSteward, liveAssistant), Steward: "greta", Assistant: "rilke"},
			wantKind:    "assistant",
			wantRole:    "assistant",
			wantMember:  "rilke",
			wantRunning: true,
			wantWatched: true,
			wantAgent:   true,
		},
		{
			name:        "explicit assigned boss outside sprint",
			m:           Member{Name: "child", AssignedBoss: "conductor:7"},
			ctx:         BossContext{Members: byName(liveManager), Steward: "", Assistant: ""},
			wantKind:    "assigned",
			wantRole:    "conductor:7",
			wantMember:  "solvei",
			wantRunning: true,
			wantWatched: true,
			wantAgent:   true,
		},
		{
			name:        "no sprint with running starter beats steward",
			m:           Member{Name: "child", Starter: "parent"},
			ctx:         BossContext{Members: byName(liveParent, liveSteward, liveAssistant), Steward: "greta", Assistant: "rilke"},
			wantKind:    "starter",
			wantRole:    "member:parent",
			wantMember:  "parent",
			wantRunning: true,
			wantWatched: true,
			wantAgent:   true,
		},
		{
			name:        "no sprint with departed starter whose own starter runs",
			m:           Member{Name: "child", Starter: "parent"},
			ctx:         BossContext{Members: byName(idleParentWithGrand, liveGrand, liveSteward), Steward: "greta"},
			wantKind:    "starter",
			wantRole:    "member:grand",
			wantMember:  "grand",
			wantRunning: true,
			wantWatched: true,
			wantAgent:   true,
		},
		{
			name:        "no sprint with departed starter falls to running steward",
			m:           Member{Name: "child", Starter: "parent"},
			ctx:         BossContext{Members: byName(idleParent, liveSteward, liveAssistant), Steward: "greta", Assistant: "rilke"},
			wantKind:    "steward",
			wantRole:    "steward",
			wantMember:  "greta",
			wantRunning: true,
			wantWatched: true,
			wantAgent:   true,
		},
		{
			name:        "no sprint with unknown starter falls to running steward",
			m:           Member{Name: "child", Starter: "ghost"},
			ctx:         BossContext{Members: byName(liveSteward, liveAssistant), Steward: "greta", Assistant: "rilke"},
			wantKind:    "steward",
			wantRole:    "steward",
			wantMember:  "greta",
			wantRunning: true,
			wantWatched: true,
			wantAgent:   true,
		},
		{
			name:        "owner-opened session without sprint goes to running steward",
			m:           Member{Name: "child", Starter: "the-person"},
			ctx:         BossContext{Members: byName(liveSteward, liveAssistant), Steward: "greta", Assistant: "rilke"},
			wantKind:    "steward",
			wantRole:    "steward",
			wantMember:  "greta",
			wantRunning: true,
			wantWatched: true,
			wantAgent:   true,
		},
		{
			name:        "owner-opened session without sprint and no steward goes to running assistant",
			m:           Member{Name: "child"},
			ctx:         BossContext{Members: byName(idleSteward, liveAssistant), Steward: "greta", Assistant: "rilke"},
			wantKind:    "assistant",
			wantRole:    "assistant",
			wantMember:  "rilke",
			wantRunning: true,
			wantWatched: true,
			wantAgent:   true,
		},
		{
			name:        "no sprint with steward live via session record even without room card",
			m:           Member{Name: "child"},
			ctx:         BossContext{Members: byName(), Steward: "greta", StewardRunning: true},
			wantKind:    "steward",
			wantRole:    "steward",
			wantMember:  "greta",
			wantRunning: true,
			wantWatched: true,
			wantAgent:   true,
		},
		{
			name:        "no sprint with nobody running above goes to owner",
			m:           Member{Name: "child"},
			ctx:         BossContext{Members: byName(idleSteward, idleAssistant), Steward: "greta", Assistant: "rilke"},
			wantKind:    "owner",
			wantRole:    "owner",
			wantMember:  "",
			wantRunning: false,
			wantWatched: false,
			wantAgent:   false,
		},
		{
			name:        "steward itself goes to running assistant, never self",
			m:           liveSteward,
			ctx:         BossContext{Members: byName(liveSteward, liveAssistant), Steward: "greta", StewardRunning: true, Assistant: "rilke"},
			wantKind:    "assistant",
			wantRole:    "assistant",
			wantMember:  "rilke",
			wantRunning: true,
			wantWatched: true,
			wantAgent:   true,
		},
		{
			name:        "steward keeps its idle assistant as boss without a live watcher",
			m:           liveSteward,
			ctx:         BossContext{Members: byName(liveSteward, idleAssistant), Steward: "greta", StewardRunning: true, Assistant: "rilke"},
			wantKind:    "assistant",
			wantRole:    "assistant",
			wantMember:  "rilke",
			wantRunning: false,
			wantWatched: false,
			wantAgent:   true,
		},
		{
			name:        "assistant itself always goes to owner, never circle",
			m:           Member{Name: "rilke", State: "live", Sprint: 7, Starter: "parent", Seats: []string{"assistant"}},
			ctx:         BossContext{Members: byName(liveAssistant, liveSteward, liveParent, liveManager), Steward: "greta", StewardRunning: true, Assistant: "rilke"},
			wantKind:    "owner",
			wantRole:    "owner",
			wantMember:  "",
			wantRunning: false,
			wantWatched: false,
			wantAgent:   false,
		},
		{
			name:        "starter cycle falls through without looping",
			m:           Member{Name: "a", Starter: "b"},
			ctx:         BossContext{Members: byName(Member{Name: "a", State: "live", Starter: "b"}, Member{Name: "b", State: "idle", Starter: "a"}, liveAssistant), Assistant: "rilke"},
			wantKind:    "assistant",
			wantRole:    "assistant",
			wantMember:  "rilke",
			wantRunning: true,
			wantWatched: true,
			wantAgent:   true,
		},
		{
			name:        "identity normalization strips prefix and ignores case",
			m:           Member{Name: "Child", Starter: "  dhnt:agent/PARENT  "},
			ctx:         BossContext{Members: byName(liveParent)},
			wantKind:    "starter",
			wantRole:    "member:parent",
			wantMember:  "parent",
			wantRunning: true,
			wantWatched: true,
			wantAgent:   true,
		},
		{
			name:        "never self-boss on case mismatch",
			m:           Member{Name: "Greta", Starter: "dhnt:agent/greta"},
			ctx:         BossContext{Members: byName(liveSteward), Steward: "GRETA", StewardRunning: true},
			wantKind:    "owner",
			wantRole:    "owner",
			wantMember:  "",
			wantRunning: false,
			wantWatched: false,
			wantAgent:   false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := BossOf(tc.m, tc.ctx)
			if got.Role == "" {
				t.Fatalf("BossOf returned empty Role: %+v", got)
			}
			if got.Kind != tc.wantKind || got.Role != tc.wantRole || got.Member != tc.wantMember ||
				got.Running != tc.wantRunning || got.Watched != tc.wantWatched || got.IsAgent() != tc.wantAgent {
				t.Fatalf("BossOf = %+v (IsAgent=%v), want kind=%q role=%q member=%q running=%v watched=%v agent=%v",
					got, got.IsAgent(), tc.wantKind, tc.wantRole, tc.wantMember, tc.wantRunning, tc.wantWatched, tc.wantAgent)
			}
		})
	}
}

type stewardTestVerifier struct{}

func (stewardTestVerifier) Name() string { return "test-verifier" }
func (stewardTestVerifier) VerifyCapability(_ context.Context, _ steward.Capability) (steward.Attestation, error) {
	return steward.Attestation{Verifier: "test-verifier", Channel: "test", Grade: steward.GradeVerified, Approved: true, At: time.Now().UTC()}, nil
}

// c6da00c708d7: when the steward seat is held under a session id, members() and
// Reporting() resolve the running steward's member from steward/session.json
// when the supervisor PID is live and its epoch equals the seat's epoch.
func TestStewardMemberFromSessionRecord(t *testing.T) {
	fixture(t)
	stewDir := filepath.Join(os.Getenv("BASHY_HOME"), "steward")
	t.Setenv("BASHY_STEWARD_DIR", stewDir)
	t.Setenv("BASHY_HOST_ID", "steward-session-test-host")

	if err := fleet.New().SaveAgent(fleet.Agent{Name: "tm-greta", Nick: "Greta", Tool: "claude", Model: "m1"}); err != nil {
		t.Fatal(err)
	}
	st, err := steward.Open(stewDir, steward.WithVerifier(stewardTestVerifier{}), steward.WithRegistryRoot(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	holder := principal.Ref{Kind: principal.KindAgent, Name: "session-9f8e7d6c"}
	now := time.Now().UTC()
	grant, err := st.Authorize(context.Background(), steward.GrantRequest{
		Action: steward.ActionClaim, Grantee: holder, Actor: "test-owner", Reason: "test", Attended: true,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	view, err := st.Claim(context.Background(), holder, steward.SeatRequest{
		Intent: "steward window start", GrantID: grant.ID, Attended: true,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	hostSeats = func(time.Time) (bus.HostRole, steward.Liveness, []steward.DeputyOccupancy) {
		return bus.HostRole{Label: "steward", Holder: holder.Name}, steward.LivenessLive, nil
	}

	writeSession := func(agent string, pid int, epoch uint64) {
		t.Helper()
		b, _ := json.Marshal(map[string]any{
			"schema_version": "bashy-steward-session-v1",
			"agent":          agent,
			"supervisor_pid": pid,
			"epoch":          epoch,
			"seat_held":      true,
		})
		if err := os.WriteFile(filepath.Join(stewDir, "session.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Live supervisor with matching epoch: resolves to tm-greta, working, seats [steward].
	writeSession("tm-greta", os.Getpid(), view.Authority.Epoch)
	g, err := loadGraph(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// Authority stays on the session, never replaced by the display member.
	if g["steward"].Holder != holder.Name {
		t.Fatalf("steward authority holder = %q, want %q", g["steward"].Holder, holder.Name)
	}
	rows, err := members(g)
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(rows, func(m Member) bool { return m.Name == "tm-greta" })
	if idx < 0 {
		t.Fatalf("tm-greta missing from members: %+v", rows)
	}
	if !slices.Equal(rows[idx].Seats, []string{"steward"}) || !rows[idx].Working() || rows[idx].Activity != "working" {
		t.Fatalf("steward member = %+v, want seats=[steward] working activity=working", rows[idx])
	}
	lines, err := Reporting()
	if err != nil {
		t.Fatal(err)
	}
	stewLineIdx := slices.IndexFunc(lines, func(l ReportLine) bool { return l.Role == "steward" })
	if stewLineIdx < 0 {
		t.Fatalf("missing steward line: %+v", lines)
	}
	stewLine := lines[stewLineIdx]
	if stewLine.Member != "tm-greta" || !strings.Contains(stewLine.Name, "Greta") || !stewLine.Running {
		t.Fatalf("steward report line = %+v, want member=tm-greta name=Greta running=true", stewLine)
	}
	if strings.Contains(stewLine.Name, "An agent outside your team") {
		t.Fatalf("unexpected outside-team label: %+v", stewLine)
	}

	// 2. Wrong epoch: as today ("An agent outside your team", no steward seat on tm-greta).
	writeSession("tm-greta", os.Getpid(), view.Authority.Epoch+1)
	lines, err = Reporting()
	if err != nil {
		t.Fatal(err)
	}
	stewLine = lines[slices.IndexFunc(lines, func(l ReportLine) bool { return l.Role == "steward" })]
	if stewLine.Member != "" || stewLine.Name != "An agent outside your team" {
		t.Fatalf("wrong epoch: got %+v, want outside-team fallback", stewLine)
	}

	// 3. Dead supervisor PID: as today.
	writeSession("tm-greta", 99999999, view.Authority.Epoch)
	lines, err = Reporting()
	if err != nil {
		t.Fatal(err)
	}
	stewLine = lines[slices.IndexFunc(lines, func(l ReportLine) bool { return l.Role == "steward" })]
	if stewLine.Member != "" || stewLine.Name != "An agent outside your team" {
		t.Fatalf("dead pid: got %+v, want outside-team fallback", stewLine)
	}

	// 4. No session record: as today.
	if err := os.Remove(filepath.Join(stewDir, "session.json")); err != nil {
		t.Fatal(err)
	}
	lines, err = Reporting()
	if err != nil {
		t.Fatal(err)
	}
	stewLine = lines[slices.IndexFunc(lines, func(l ReportLine) bool { return l.Role == "steward" })]
	if stewLine.Member != "" || stewLine.Name != "An agent outside your team" {
		t.Fatalf("missing record: got %+v, want outside-team fallback", stewLine)
	}
}

func TestRouteRequestFollowsBoss(t *testing.T) {
	fixture(t)
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	for _, a := range []fleet.Agent{
		{Name: "tm-asst", Nick: "Rilke", Tool: "claude", Model: "m1"},
		{Name: "tm-stew", Nick: "Greta", Tool: "claude", Model: "m1"},
		{Name: "tm-lead", Nick: "Moss", Tool: "claude", Model: "m1"},
		{Name: "tm-mgr", Nick: "Solvei", Tool: "claude", Model: "m1"},
		{Name: "tm-w-asst", Nick: "Wren", Tool: "claude", Model: "m1"},
		{Name: "tm-w-lead", Nick: "Lark", Tool: "claude", Model: "m1"},
		{Name: "tm-w-sprint", Nick: "Fern", Tool: "claude", Model: "m1"},
	} {
		if err := fleet.New().SaveAgent(a); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(os.Getenv("BASHY_HOME"), "fleet", "pool")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"bindings":["tm-asst","tm-stew","tm-lead","tm-mgr"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := AssignAssistant("test-owner", "tm-asst"); err != nil {
		t.Fatal(err)
	}
	hostSeats = func(time.Time) (bus.HostRole, steward.Liveness, []steward.DeputyOccupancy) {
		return bus.HostRole{Label: "steward", Holder: "tm-stew"}, steward.LivenessLive, nil
	}
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{{Number: 7, Open: true, Holder: "tm-mgr", Liveness: role.LivenessLive}}, nil
	}
	now := time.Now().UTC()
	for _, c := range []room.Card{
		{ID: "sess-asst", Member: "tm-asst", Mode: "interactive"},
		{ID: "sess-stew", Member: "tm-stew", Mode: "interactive"},
		{ID: "sess-lead", Member: "tm-lead", Mode: "interactive"},
		{ID: "sess-mgr", Member: "tm-mgr", Mode: "interactive", Sprint: 7},
		{ID: "sess-w-asst", Member: "tm-w-asst", Mode: "oneshot", LaunchedBy: "sess-asst"},
		{ID: "sess-w-lead", Member: "tm-w-lead", Mode: "oneshot", LaunchedBy: "sess-lead"},
		{ID: "sess-w-sprint", Member: "tm-w-sprint", Mode: "oneshot", LaunchedBy: "sess-asst", Sprint: 7},
	} {
		c.PID, c.Joined = os.Getpid(), now.Format(time.RFC3339)
		if err := room.Join(c); err != nil {
			t.Fatal(err)
		}
		defer room.Leave(c.ID)
	}

	// 1. Unsprinted worker started by assistant routes directly to assistant, skipping steward.
	useAgent(t, "tm-w-asst")
	r, _, err := RouteRequest("", RequestScope{Kind: "decision", Delegate: "tm-stew", Delegation: &Decisions{Kinds: []string{"decision"}}}, now)
	if err != nil {
		t.Fatal(err)
	}
	if r.CurrentLink != "assistant" || r.Holder != "tm-asst" {
		t.Fatalf("assistant-started worker routed to %+v, want assistant/tm-asst", r)
	}

	// 2. Unsprinted worker started by another unseated member routes to member:tm-lead,
	//    while owner-only final tags still bypass member:tm-lead to owner.
	useAgent(t, "tm-w-lead")
	r, _, err = RouteRequest("", RequestScope{Kind: "decision"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if r.CurrentLink != "member:tm-lead" || r.Holder != "tm-lead" {
		t.Fatalf("lead-started worker routed to %+v, want member:tm-lead/tm-lead", r)
	}
	rOwner, _, err := RouteRequest("", RequestScope{Kind: "approval", Risk: []string{"security"}, FinalTags: []string{"security"}}, now)
	if err != nil {
		t.Fatal(err)
	}
	if rOwner.CurrentLink != "owner" {
		t.Fatalf("owner-only risk request routed to %+v, want owner", rOwner)
	}

	// 3. Sprint worker started by assistant still routes to its sprint manager first.
	useAgent(t, "tm-w-sprint")
	r, _, err = RouteRequest("", RequestScope{Kind: "decision", Sprint: "7"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if r.CurrentLink != "conductor:7" || r.Holder != "tm-mgr" {
		t.Fatalf("sprint worker routed to %+v, want conductor:7/tm-mgr", r)
	}
}

func TestReportingFollowsBoss(t *testing.T) {
	fixture(t)
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	for _, a := range []fleet.Agent{
		{Name: "tm-asst", Nick: "Rilke", Tool: "claude", Model: "m1"},
		{Name: "tm-stew", Nick: "Greta", Tool: "claude", Model: "m1"},
		{Name: "tm-solo", Nick: "Fern", Tool: "claude", Model: "m1"},
		{Name: "tm-w-asst", Nick: "Wren", Tool: "claude", Model: "m1"},
	} {
		if err := fleet.New().SaveAgent(a); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(os.Getenv("BASHY_HOME"), "fleet", "pool")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"bindings":["tm-asst","tm-stew","tm-solo","tm-w-asst"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := AssignAssistant("test-owner", "tm-asst"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	join := func(c room.Card) {
		c.PID, c.Joined = os.Getpid(), now.Format(time.RFC3339)
		if err := room.Join(c); err != nil {
			t.Fatal(err)
		}
	}
	join(room.Card{ID: "sess-solo", Member: "tm-solo", Mode: "interactive"})
	defer room.Leave("sess-solo")
	join(room.Card{ID: "sess-asst", Member: "tm-asst", Mode: "interactive"})
	defer room.Leave("sess-asst")
	join(room.Card{ID: "sess-w-asst", Member: "tm-w-asst", Mode: "oneshot", LaunchedBy: "sess-asst"})
	defer room.Leave("sess-w-asst")

	reportOf := func(member string) string {
		t.Helper()
		lines, err := Reporting()
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range lines {
			if l.Member == member {
				return l.ReportsTo
			}
		}
		t.Fatalf("%s missing from Reporting(): %+v", member, lines)
		return ""
	}

	// No steward running, assistant running: owner-opened solo session reports to assistant.
	if got := reportOf("tm-solo"); got != "assistant" {
		t.Fatalf("solo with running assistant: reports_to=%q, want assistant", got)
	}
	if got := reportOf("tm-w-asst"); got != "assistant" {
		t.Fatalf("assistant-started worker: reports_to=%q, want assistant", got)
	}

	// Steward starts running: solo session now reports to steward; assistant-started stays on assistant.
	hostSeats = func(time.Time) (bus.HostRole, steward.Liveness, []steward.DeputyOccupancy) {
		return bus.HostRole{Label: "steward", Holder: "tm-stew"}, steward.LivenessLive, nil
	}
	join(room.Card{ID: "sess-stew", Member: "tm-stew", Mode: "interactive"})
	defer room.Leave("sess-stew")
	if got := reportOf("tm-solo"); got != "steward" {
		t.Fatalf("solo with running steward: reports_to=%q, want steward", got)
	}
	if got := reportOf("tm-w-asst"); got != "assistant" {
		t.Fatalf("assistant-started worker with steward: reports_to=%q, want assistant", got)
	}
}
