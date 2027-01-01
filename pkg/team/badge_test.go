// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package team

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/steward"
)

func TestBadgeLevels(t *testing.T) {
	for _, c := range []struct {
		level                      int
		source, how, text, inATerm string
	}{
		{5, "", "estimate", "L5", "L5~  [★★]"},
		{4, fleet.BandDeclared, "estimate", "L4", "L4~  [★]"},
		{3, fleet.BandOperator, "estimate", "L3", "L3~  |||"},
		{2, fleet.BandMeasured, "measured", "L2", "L2   ||"},
		{1, fleet.BandDerived, "measured", "L1", "L1   |"},
		{4, fleet.BandCascade, "with help", "X4", "X4   [★]"},
		{0, "", "", "–", "-"},
		{9, "", "", "–", "-"},
	} {
		b := NewBadge(fleet.AgentLabel{Nick: "Moss", Level: c.level, Source: c.source}, "worker")
		if b.How != c.how || b.LevelText != c.text || b.LevelWord == "" || b.Care == "" {
			t.Errorf("level %d from %q: %+v", c.level, c.source, b)
		}
		if got := strings.TrimSpace(b.Text()); strings.TrimSpace(strings.TrimPrefix(got, "[worker]")) != c.inATerm {
			t.Errorf("level %d from %q in a terminal: %q, want %q", c.level, c.source, got, c.inATerm)
		}
		if estimate := strings.Contains(b.Care, "estimate"); estimate != (c.how == "estimate") {
			t.Errorf("level %d from %q: %s", c.level, c.source, b.Care)
		}
		if b.Level == 0 && b.LevelWord != "Level not known" {
			t.Errorf("an unknown level reads %q", b.LevelWord)
		}
	}
}

func TestBadgeRoles(t *testing.T) {
	lines := []ReportLine{
		{Role: "owner", Kind: "owner", Name: "you"},
		{Role: "assistant", Kind: "assistant", Member: "moss", Name: "Moss"},
		{Role: "steward", Kind: "steward", Name: "An agent outside your team"},
		{Role: "deputy:a", Kind: "deputy", Member: "reed", Name: "Reed"},
		{Role: "conductor:7", Kind: "manager", Member: "moss", Name: "Moss", Sprint: 7, SprintTitle: "Secret garden", Task: "Dig"},
		{Role: "conductor:8", Kind: "manager", Member: "lark", Name: "Lark", Sprint: 8},
		{Role: "conductor:9", Kind: "manager", Sprint: 9},
		{Role: "worker", Kind: "worker", Member: "wren", Name: "Wren"},
		{Role: "gardener", Kind: "role", Member: "fern", Name: "Fern"},
	}
	all := []Member{}
	for name, level := range map[string]int{"moss": 5, "reed": 4, "lark": 3, "wren": 2, "fern": 3} {
		all = append(all, Member{Name: name, display: fleet.AgentLabel{Nick: strings.ToUpper(name[:1]) + name[1:], Level: level}})
	}
	setBadges(lines, all)
	for _, want := range []struct {
		row               int
		role, word, roles string
		level             int
		note              bool
	}{
		{1, "assistant", "Personal assistant", "Personal assistant,Sprint manager", 5, false},
		{2, "steward", "Steward", "", 0, false},
		{3, "steward", "Deputy steward", "", 4, false},
		{4, "manager", "Sprint manager", "Personal assistant,Sprint manager", 5, false},
		{5, "manager", "Sprint manager", "", 3, true},
		{7, "worker", "Worker", "", 2, false},
		{8, "", "", "", 3, false},
	} {
		b := lines[want.row].Badge
		if b == nil {
			t.Errorf("row %d has no badge", want.row)
			continue
		}
		if b.Role != want.role || b.RoleWord != want.word || strings.Join(b.Roles, ",") != want.roles || b.Level != want.level || (b.Note != "") != want.note {
			t.Errorf("row %d: %+v", want.row, b)
		}
	}
	if lines[0].Badge != nil || lines[6].Badge != nil {
		t.Error("the owner or an empty role has a badge")
	}
	// Outside its row an agent shows its highest role, a free member none.
	moss := MemberBadge(Member{Name: "moss"}, lines)
	if moss.Role != "assistant" || len(moss.Roles) != 2 {
		t.Errorf("two roles: %+v", moss)
	}
	if free := MemberBadge(Member{Name: "ash"}, lines); free.Role != "" || free.Name != "ash" {
		t.Errorf("a free member: %+v", free)
	}
	raw, _ := json.Marshal(moss)
	if s := string(raw); strings.Contains(s, "garden") || strings.Contains(s, "Dig") {
		t.Errorf("the badge names a sprint or a task: %s", s)
	}
}

// The roles on this computer, by member name or by instance, read without
// touching a hold.
func TestHostRoles(t *testing.T) {
	fixture(t)
	oldSteward, oldSeats := StewardMember, hostSeats
	t.Cleanup(func() { StewardMember, hostSeats = oldSteward, oldSeats })
	StewardMember = func(time.Time) string { return "tm-reed" }
	hostSeats = func(time.Time) (bus.HostRole, steward.Liveness, []steward.DeputyOccupancy) {
		return bus.HostRole{Label: "steward"}, steward.LivenessVacant, []steward.DeputyOccupancy{{Address: "deputy:a", Holder: "one"}, {Address: "deputy:b", Vacant: true}}
	}
	path, err := storePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := save(path, roster{Assistant: "tm-moss"}); err != nil {
		t.Fatal(err)
	}
	host := HostRoles(time.Now())
	// A hold that ended is over at once, also before anybody tidies the store.
	if err := save(path, roster{Assistant: "tm-moss", Holds: []assistantHold{{Holder: "tm-gone", Expires: time.Now().Add(-time.Hour)}}}); err != nil {
		t.Fatal(err)
	}
	if after := HostRoles(time.Now()); len(after("tm-gone")) != 0 || len(after("tm-moss")) != 1 {
		t.Errorf("an ended hold shows: %v %v", after("tm-gone"), after("tm-moss"))
	}
	if r, err := load(path); err != nil || len(r.Holds) != 1 {
		t.Errorf("a display changed the store: %+v %v", r, err)
	}
	for ids, want := range map[string]string{"tm-moss": "assistant", "TM-Reed": "steward", "instance:one": "deputy", "tm-lark": "", "": ""} {
		if got := strings.Join(host(ids), "+"); got != want {
			t.Errorf("%q has the roles %q, want %q", ids, got, want)
		}
	}
}

func TestBadgeLabel(t *testing.T) {
	t.Setenv("BASHY_FLEET_DIR", t.TempDir())
	cat := fleet.New()
	if err := cat.SaveTool(fleet.Tool{Name: "codex-t", Display: "Codex"}); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveModel(fleet.Model{Name: "astra-raw", Display: "Astra", Provider: "openai", Band: 4, BandSource: fleet.BandMeasured}); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveModel(fleet.Model{Name: "mini-raw", Display: "Mini", Provider: "openai", Band: 2}); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveAgent(fleet.Agent{Name: "reed", Nick: "Reed", Tool: "codex-t", Model: "astra-raw", Band: 4, BandSource: fleet.BandMeasured}); err != nil {
		t.Fatal(err)
	}
	labels := fleet.Labels()

	// Registered member on its own model keeps display name and measured level.
	if got := BadgeLabel(cat, labels, "reed", "codex-t", "astra-raw", 4); got != (fleet.AgentLabel{Nick: "Reed", Tool: "Codex", Model: "Astra", Level: 4, Source: fleet.BandMeasured}) {
		t.Fatalf("registered own model: %+v", got)
	}
	// Registered member on another model drops its own level for the running model.
	if got := BadgeLabel(cat, labels, "reed", "codex-t", "mini-raw", 2); got != (fleet.AgentLabel{Nick: "Reed", Tool: "Codex", Model: "Mini", Level: 2}) {
		t.Fatalf("registered other model: %+v", got)
	}
	// Unregistered identity with known tool falls back to tool display name, never raw id.
	if got := BadgeLabel(cat, labels, "instance:synthetic-private-session-42", "codex-t", "/private/key=secret", 0); got != (fleet.AgentLabel{Nick: "Codex"}) {
		t.Fatalf("unregistered known tool: %+v", got)
	}
	// Unregistered identity with unknown tool falls back to "Agent".
	if got := BadgeLabel(cat, labels, "instance:synthetic-private-session-42", "unknown-tool", "/private/key=secret", 0); got != (fleet.AgentLabel{Nick: "Agent"}) {
		t.Fatalf("unregistered unknown tool: %+v", got)
	}
}
