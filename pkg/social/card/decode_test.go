package card

import (
	"encoding/json"
	"strings"
	"testing"
)

// A card stored before the content rules (or planted by another client) must
// stay readable so callers can judge it: decode relaxes only the active-scheme
// check on Links, still refuses control characters, and ValidateCard still
// refuses active content for every write path (story 92fc2509ba0c).
func TestCardDecodeKeepsLegacyBadCardReadable(t *testing.T) {
	raw := []byte(`{"display_name":"Retail","links":["javascript:alert(1)"]}`)
	var c Card
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatalf("decode must keep a legacy bad card readable: %v", err)
	}
	if len(c.Links) != 1 || c.Links[0] != "javascript:alert(1)" {
		t.Fatalf("links = %v, want the stored value preserved for judging", c.Links)
	}
	if err := ValidateCard(c); err == nil || !strings.Contains(err.Error(), "active content") {
		t.Fatalf("ValidateCard = %v, want the active-content refusal for writes", err)
	}
}

func TestCardDecodeRefusesControlCharsInLinks(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"escape", `{"display_name":"Retail","links":["https://example.com/\u001b[31mred"]}`},
		{"newline", `{"display_name":"Retail","links":["https://example.com\nverified by dns"]}`},
		{"cr", `{"display_name":"Retail","links":["https://example.com\rfake"]}`},
		{"nul", `{"display_name":"Retail","links":["https://example.com\u0000fake"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var c Card
			if err := json.Unmarshal([]byte(tc.raw), &c); err == nil {
				t.Fatalf("decode accepted %s control char in Links: %v", tc.name, c.Links)
			}
		})
	}
}
