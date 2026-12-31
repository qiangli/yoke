package team

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/role"
)

func TestReporting(t *testing.T) {
	fixture(t)
	dir := filepath.Join(os.Getenv("BASHY_HOME"), "fleet", "pool")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"settings.json": `{"bindings":["tm-builder","tm-worker","tm-helper"]}`,
		"state.json": `{"sessions":[
			{"id":"pool-a","agent":{"name":"tm-builder"},"state":"leased","lease":"SECRET-TOKEN","request":{"band":4,"repo":"x","role":"manager","sprint":7}},
			{"id":"pool-b","agent":{"name":"tm-worker"},"state":"leased","lease":"SECRET-TOKEN","request":{"band":4,"repo":"x","role":"worker","sprint":7,"task":"Paint"}}]}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, a := range []fleet.Agent{
		{Name: "tm-builder", Nick: "Bea", Tool: "codex", Model: "secret-model"},
		{Name: "tm-worker", Nick: "Wim", Tool: "claude", Model: "secret-model"},
		{Name: "tm-helper", Nick: "Hal", Tool: "claude", Model: "secret-model"},
	} {
		if err := fleet.New().SaveAgent(a); err != nil {
			t.Fatal(err)
		}
	}
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{
			{Number: 7, Open: true, Title: "Garden", Holder: "pool-a", Liveness: role.LivenessLive},
			{Number: 8, Open: true, Title: "Shed", Liveness: role.LivenessVacant},
			{Number: 6, Title: "Old", Holder: "pool-a", Liveness: role.LivenessLapsed},
			{Number: 5, Ended: true, Title: "Done", Holder: "pool-a", Liveness: role.LivenessLive},
		}, nil
	}
	if _, err := AssignAssistant("test-owner", "tm-helper"); err != nil {
		t.Fatal(err)
	}
	rows, err := Reporting()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range rows {
		state := "stopped"
		if r.Running {
			state = "running"
		}
		who, _, _ := strings.Cut(r.Name, " ")
		got = append(got, strings.Join([]string{r.Role, r.ReportsTo, who, r.Member, state, r.SprintTitle, r.Task}, "|"))
	}
	want := []string{
		"owner||||stopped||",
		"assistant|owner|Hal|tm-helper|stopped||",
		"steward|assistant|||stopped||",
		"conductor:8|steward|||stopped|Shed|",
		"conductor:7|steward|Bea|tm-builder|running|Garden|",
		"worker|conductor:7|Wim|tm-worker|running||Paint",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	data, _ := json.Marshal(rows)
	for _, secret := range []string{"SECRET-TOKEN", "secret-model", "pool-a", "pool-b"} {
		if strings.Contains(string(data), secret) {
			t.Fatalf("the rows reveal %q: %s", secret, data)
		}
	}
}

func TestTeamHostSeatBeforeSprint(t *testing.T) {
	fixture(t)
	dir := filepath.Join(os.Getenv("BASHY_HOME"), "fleet", "pool")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"bindings":["tm-helper"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := fleet.New().SaveAgent(fleet.Agent{Name: "tm-helper", Nick: "Hal", Tool: "claude", Model: "fixture"}); err != nil {
		t.Fatal(err)
	}
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{{Number: 975, Open: true, Holder: "tm-helper", Liveness: role.LivenessLapsed}, {Number: 959, Ended: true, Holder: "tm-helper", Liveness: role.LivenessLive}}, nil
	}
	if _, err := AssignAssistant("test-owner", "tm-helper"); err != nil {
		t.Fatal(err)
	}
	members, _, err := TeamMemberList()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range members {
		if m.Name == "tm-helper" {
			found = true
			if slices.Contains(m.Seats, "conductor:959") || m.ReportsTo != "owner" || BossOf(m, BossContext{}).Role != "owner" || !slices.Contains(m.Seats, "assistant") || !slices.Contains(m.Seats, "conductor:975") {
				t.Errorf("assistant with sprint: %+v", m)
			}
		}
	}
	if !found {
		t.Fatal("assistant missing")
	}
	lines, err := Reporting()
	if err != nil {
		t.Fatal(err)
	}
	for _, view := range []string{run(t, "show", "--json"), func() string { b, _ := json.Marshal(lines); return string(b) }()} {
		if strings.Contains(view, "conductor:959") || !strings.Contains(view, "conductor:975") {
			t.Errorf("completed or missing manager: %s", view)
		}
	}
	for _, l := range lines {
		if l.Member == "tm-helper" && l.ReportsTo != "owner" {
			t.Errorf("organization: %+v", l)
		}
	}
}
