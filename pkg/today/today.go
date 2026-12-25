// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

// Package today holds contract checks for the dhnt.today/v1 feed record.
package today

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Schema is the versioned record schema emitted by `bashy today --json`.
const Schema = "dhnt.today/v1"

// forbiddenChatKeys lists JSON object keys that must never appear in a
// dhnt.today/v1 record or hosted copy.
var forbiddenChatKeys = map[string]bool{
	"chat":           true,
	"chat_messages":  true,
	"assistant_chat": true,
	"today_chat":     true,
}

// CheckRecordNoChat verifies that raw is a valid dhnt.today/v1 JSON document
// carrying no chat fields anywhere in its object tree.
func CheckRecordNoChat(raw []byte) error {
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("decode today record: %w", err)
	}
	root, ok := doc.(map[string]any)
	if !ok {
		return fmt.Errorf("today record must be a JSON object")
	}
	if schema, _ := root["schema"].(string); schema != Schema {
		return fmt.Errorf("today record schema = %q, want %q", schema, Schema)
	}
	return walkNoChat(root, "$")
}

func walkNoChat(v any, path string) error {
	switch node := v.(type) {
	case map[string]any:
		for k, val := range node {
			if forbiddenChatKeys[strings.ToLower(k)] {
				return fmt.Errorf("today record carries forbidden chat key %q at %s", k, path)
			}
			if err := walkNoChat(val, path+"."+k); err != nil {
				return err
			}
		}
	case []any:
		for i, val := range node {
			if err := walkNoChat(val, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	}
	return nil
}
