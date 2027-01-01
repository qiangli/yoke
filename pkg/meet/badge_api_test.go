package meet

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/fleet/fleettest"
)

func TestAPIAgentListIncludesBadges(t *testing.T) {
	fleettest.Ring(t)
	cat := fleet.New()
	if err := cat.SaveTool(fleet.Tool{Name: "codex-t", Display: "Codex"}); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveModel(fleet.Model{Name: "astra-raw", Display: "Astra", Provider: "openai", Band: 4, BandSource: fleet.BandMeasured}); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveAgent(fleet.Agent{Name: "reed", Nick: "Reed", Tool: "codex-t", Model: "astra-raw", Band: 4, BandSource: fleet.BandMeasured}); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveAgent(fleet.Agent{Name: "finch", Nick: "Finch", Tool: "codex-t"}); err != nil {
		t.Fatal(err)
	}
	oldOp, oldRoles := operableFn, todayHostRoles
	operableFn = func(string) (bool, string) { return true, "" }
	todayHostRoles = func(time.Time) func(...string) []string {
		return func(ids ...string) []string {
			for _, id := range ids {
				if id == "reed" {
					return []string{"steward"}
				}
			}
			return nil
		}
	}
	t.Cleanup(func() { operableFn, todayHostRoles = oldOp, oldRoles })

	srv := serveTest(t)
	resp, body := doJSON(t, srv, "GET", "/api/agents", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body %s", resp.StatusCode, body)
	}
	var agents []AgentOption
	if err := json.Unmarshal(body, &agents); err != nil {
		t.Fatalf("decode: %v (%s)", err, body)
	}
	byName := map[string]AgentOption{}
	for _, a := range agents {
		byName[a.Name] = a
	}
	reed := byName["reed"].Badge
	if reed == nil || reed.Role != "steward" || reed.Level != 4 || reed.How != "measured" || reed.About != "Codex · Astra" {
		t.Fatalf("reed badge = %+v", reed)
	}
	if reed.Record != "Accepted the first time: not known yet." {
		t.Fatalf("reed record = %q, want not-known-yet preserved", reed.Record)
	}
	if raw, _ := json.Marshal(reed); strings.Contains(string(raw), "astra-raw") || strings.Contains(string(raw), "codex-t") {
		t.Fatalf("badge leaked raw ids: %s", raw)
	}
	finch := byName["finch"].Badge
	if finch == nil || finch.Role != "" || finch.Level != 0 || finch.LevelWord != "Level not known" {
		t.Fatalf("finch unknown-level badge = %+v", finch)
	}
}

func TestStewardStatusIncludesBadges(t *testing.T) {
	dmEnv(t)
	fleettest.Ring(t)
	cat := fleet.New()
	if err := cat.SaveTool(fleet.Tool{Name: "claude-t", Display: "Claude Code"}); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveModel(fleet.Model{Name: "opus-raw", Display: "Opus", Provider: "anthropic", Band: 5}); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveModel(fleet.Model{Name: "mini-raw", Display: "Mini", Provider: "anthropic", Band: 2}); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveAgent(fleet.Agent{Name: "moss", Nick: "Moss", Tool: "claude-t", Model: "opus-raw", Band: 5}); err != nil {
		t.Fatal(err)
	}
	oldRoles := todayHostRoles
	todayHostRoles = func(time.Time) func(...string) []string {
		return func(...string) []string { return nil }
	}
	t.Cleanup(func() { todayHostRoles = oldRoles })

	host := &fakeStewardHost{status: StewardStatus{
		Seat:    "live",
		Running: true,
		Agent:   "moss",
		Agents: []StewardAgentOption{
			{Name: "moss", Tool: "claude-t", Model: "opus-raw", Band: 5, Current: true},
			{Name: "stranger", Tool: "claude-t"},
			{Name: "moss", Tool: "claude-t", Model: "mini-raw", Band: 2},
		},
	}}
	installFakeStewardHost(t, host)
	h := newServeHandler(context.Background(), MountOptions{})

	w := meetAPIRequest(t, h, http.MethodGet, "/api/steward", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status code=%d body=%s", w.Code, w.Body.String())
	}
	var st StewardStatus
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if st.Badge == nil || st.Badge.Role != "steward" || st.Badge.Level != 5 || st.Badge.About != "Claude Code · Opus" || st.Badge.Record != "Accepted the first time: not known yet." {
		t.Fatalf("running steward badge = %+v", st.Badge)
	}
	if st.Agents[0].Badge == nil || st.Agents[0].Badge.Role != "steward" || st.Agents[0].Badge.Level != 5 {
		t.Fatalf("current agent badge = %+v", st.Agents[0].Badge)
	}
	if st.Agents[1].Badge == nil || st.Agents[1].Badge.Name != "Claude Code" || st.Agents[1].Badge.About != "" || st.Agents[1].Badge.Level != 0 || st.Agents[1].Badge.LevelWord != "Level not known" {
		t.Fatalf("stranger agent badge = %+v", st.Agents[1].Badge)
	}
	if st.Agents[2].Badge == nil || st.Agents[2].Badge.Level != 2 || st.Agents[2].Badge.About != "Claude Code · Mini" {
		t.Fatalf("member on different model badge = %+v", st.Agents[2].Badge)
	}

	// Stopped/empty steward has no status badge, while selectable candidates still carry badges.
	host.status.Running = false
	host.status.Seat = "vacant"
	host.status.Agent = ""
	host.status.Agents = []StewardAgentOption{{Name: "moss", Tool: "claude-t", Model: "opus-raw", Band: 5}}
	w = meetAPIRequest(t, h, http.MethodGet, "/api/steward", "")
	var stopped StewardStatus
	if err := json.Unmarshal(w.Body.Bytes(), &stopped); err != nil {
		t.Fatalf("decode stopped: %v", err)
	}
	if stopped.Badge != nil {
		t.Fatalf("stopped steward must have no badge, got %+v", stopped.Badge)
	}
	if len(stopped.Agents) != 1 || stopped.Agents[0].Badge == nil || stopped.Agents[0].Badge.Level != 5 {
		t.Fatalf("stopped candidate badge = %+v", stopped.Agents)
	}
}

func TestIndependentUnknownStewardBadgeHidesIdentity(t *testing.T) {
	fleettest.Ring(t)
	t.Setenv("BASHY_HOME", t.TempDir())
	cat := fleet.New()
	if err := cat.SaveTool(fleet.Tool{Name: "codex-t", Display: "Codex"}); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveModel(fleet.Model{Name: "astra-raw", Display: "Astra", Provider: "openai", Band: 4, BandSource: fleet.BandMeasured}); err != nil {
		t.Fatal(err)
	}

	const id = "instance:synthetic-private-session-42"
	st := StewardStatus{
		Running: true,
		Agent:   id,
		Agents:  []StewardAgentOption{{Name: id}},
	}
	populateStewardBadges(&st)
	if st.Badge == nil {
		t.Fatal("missing badge")
	}
	if raw, _ := json.Marshal(st.Badge); strings.Contains(string(raw), id) {
		t.Fatalf("A-185 unregistered identity in badge: %s", raw)
	}
	if st.Badge.Name != "Agent" || st.Badge.About != "" || st.Badge.Role != "steward" || st.Badge.Level != 0 || st.Badge.LevelWord != "Level not known" {
		t.Fatalf("unknown steward badge = %+v", st.Badge)
	}
	if st.Agents[0].Badge == nil {
		t.Fatal("missing agent option badge")
	}
	if raw, _ := json.Marshal(st.Agents[0].Badge); strings.Contains(string(raw), id) {
		t.Fatalf("A-185 unregistered identity in option badge: %s", raw)
	}
	if st.Agents[0].Badge.Name != "Agent" {
		t.Fatalf("unknown option badge name = %q, want Agent", st.Agents[0].Badge.Name)
	}

	// Known tool display name is used when the holder is unregistered, without leaking raw ids.
	stKnownTool := StewardStatus{
		Running: true,
		Agent:   id,
		Agents:  []StewardAgentOption{{Name: id, Tool: "codex-t", Model: "/private/secret-model"}},
	}
	populateStewardBadges(&stKnownTool)
	if stKnownTool.Badge == nil {
		t.Fatal("missing badge for known-tool steward")
	}
	if raw, _ := json.Marshal(stKnownTool.Badge); strings.Contains(string(raw), id) || strings.Contains(string(raw), "codex-t") || strings.Contains(string(raw), "/private/secret-model") {
		t.Fatalf("A-185 raw identifier leaked in badge: %s", raw)
	}
	if stKnownTool.Badge.Name != "Codex" || stKnownTool.Badge.About != "" || stKnownTool.Badge.Role != "steward" || stKnownTool.Badge.Level != 0 {
		t.Fatalf("known-tool unknown steward badge = %+v", stKnownTool.Badge)
	}

	// Known tool and model display names appear without duplicating tool into About.
	stKnownModel := StewardStatus{
		Running: true,
		Agent:   id,
		Agents:  []StewardAgentOption{{Name: id, Tool: "codex-t", Model: "astra-raw", Band: 4}},
	}
	populateStewardBadges(&stKnownModel)
	if stKnownModel.Badge == nil || stKnownModel.Badge.Name != "Codex" || stKnownModel.Badge.About != "Astra" || stKnownModel.Badge.Level != 4 || stKnownModel.Badge.How != "measured" {
		t.Fatalf("known-tool+model unknown steward badge = %+v", stKnownModel.Badge)
	}
}
