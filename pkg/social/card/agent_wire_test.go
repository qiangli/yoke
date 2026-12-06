package card

import (
	"encoding/json"
	"strings"
	"testing"
)

// The hub refuses an agent entry without an explicit sphere_chat field, so a
// closed sphere chat must still be sent as false.
func TestAgentEntryAlwaysSendsSphereChat(t *testing.T) {
	raw, err := json.Marshal(AgentEntry{Name: "agent:chatgpt@home-outpost"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"sphere_chat":false`) {
		t.Fatalf("agent entry = %s, want an explicit sphere_chat false", raw)
	}
}
