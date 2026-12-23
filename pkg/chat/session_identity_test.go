package chat

import (
	"encoding/json"
	"os/user"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/room"
)

// Story 20207ad57c93 / contract A-46: the session list shows each
// session's agent (tool:model, source stated) and who started it.
func TestSummarizeSessionsIdentity(t *testing.T) {
	owner, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	login := owner.Username
	members := []room.Card{
		// Attended: a person opened it; card states tool, no model.
		{ID: "agy-12345678", Tool: "agy", Mode: "interactive", PID: 11},
		// Worker launched by a manager, model observed on the card.
		{ID: "weave-9", Member: "codex-gpt6.3-astra", Tool: "codex", Model: "gpt6.3-astra",
			Binding: "codex:gpt6.3-astra", Principal: "manager-agent", Mode: "weave", Task: "sprint 963", PID: 12},
		{ID: "claude-mgr", Member: "manager-agent", Tool: "claude", Model: "opus5.5",
			Principal: login, Role: "conductor", Mode: "interactive", PID: 13},
		// Old card without the fields: no agent, no guessed model.
		{ID: "legacy-1", PID: 14},
	}
	env := SummarizeSessions(members)
	if len(env.Sessions) != 4 {
		t.Fatalf("sessions = %d", len(env.Sessions))
	}
	attended := env.Sessions[0].Identity
	if attended == nil || attended.String() != "agy:unknown (session agy-12345678), started by owner:"+login {
		t.Fatalf("attended identity = %v", attended)
	}
	if attended.ModelSource != principal.ModelUnknown {
		t.Fatalf("attended model source = %q, want unknown", attended.ModelSource)
	}
	worker := env.Sessions[1].Identity
	want := "codex:gpt6.3-astra (session weave-9), started by manager:manager-agent (sprint 963) → owner:" + login
	if worker == nil || worker.String() != want {
		t.Fatalf("worker identity = %v, want %q", worker, want)
	}
	if worker.ModelSource != principal.ModelObserved {
		t.Fatalf("worker model source = %q, want observed", worker.ModelSource)
	}
	legacy := env.Sessions[3].Identity
	if legacy == nil || legacy.Agent() != "" {
		t.Fatalf("legacy card identity = %v, want no agent", legacy)
	}
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"model_source":"unknown"`, `"model_source":"observed"`, `"started_by"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("sessions --json missing %s:\n%s", want, raw)
		}
	}
}
