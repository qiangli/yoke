// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package today

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A-10: bashy today --json (dhnt.today/v1) and the hosted copy contain no chat text.
func TestRecordCarriesNoChat(t *testing.T) {
	// Check the shipped fixture and template in the sibling bashy checkout when present.
	// This keeps the test self-contained in GOWORK and standalone runs alike.
	sample := filepath.Join("..", "..", "..", "bashy", "examples", "today", "testdata", "today.json")
	if raw, err := os.ReadFile(sample); err == nil {
		if err := CheckRecordNoChat(raw); err != nil {
			t.Fatalf("testdata/today.json: %v", err)
		}
	}

	pageHTML := filepath.Join("..", "..", "..", "bashy", "examples", "today", "page.html")
	if raw, err := os.ReadFile(pageHTML); err == nil {
		lower := strings.ToLower(string(raw))
		for _, forbidden := range []string{"today-chat", "chat-slot", "assistant-chat", "chat_messages"} {
			if strings.Contains(lower, forbidden) {
				t.Fatalf("hosted template page.html must not contain chat marker %q", forbidden)
			}
		}
	}

	clean, err := json.Marshal(map[string]any{
		"schema":   "dhnt.today/v1",
		"sections": []any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckRecordNoChat(clean); err != nil {
		t.Fatalf("clean record rejected: %v", err)
	}

	dirty, err := json.Marshal(map[string]any{
		"schema":   "dhnt.today/v1",
		"chat":     []map[string]string{{"from": "owner", "body": "secret"}},
		"sections": []any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckRecordNoChat(dirty); err == nil {
		t.Fatalf("expected record carrying chat field to be rejected")
	}
}
