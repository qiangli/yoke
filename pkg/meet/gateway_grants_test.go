package meet

import (
	"encoding/json"
	"testing"
)

func TestGatewayRoomGrantUsesExistingAppAudience(t *testing.T) {
	var g gatewayRoomGrants
	if err := json.Unmarshal([]byte(`{
		"owner":"owner@example.test",
		"members":[{"email":"member@example.test","circle":"team"},{"email":"wrong@example.test","circle":"other"}],
		"groups":{"writers":["member@example.test","wrong@example.test"]},
		"apps":{"meet":[{"circles":["team"],"groups":["writers"]}],"bashy-mcp":[{}]}
	}`), &g); err != nil {
		t.Fatal(err)
	}
	for member, want := range map[string]bool{
		"owner@example.test": true, "member@example.test": true, "wrong@example.test": false, "stranger@example.test": false,
	} {
		if got := g.admits("meet", member); got != want {
			t.Errorf("%s: admitted = %v, want %v", member, got, want)
		}
	}
}
