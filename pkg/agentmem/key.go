// Copyright (c) 2026 qiangli
// See LICENSE for licensing information.

// Package agentmem stores and assembles host-local memory for a single identity.
package agentmem

import (
	"encoding/base32"
	"fmt"
	"strings"
)

// Key identifies a role, fleet agent, or private human-to-role conversation.
type Key struct {
	value string
}

var slugEncoding = base32.HexEncoding.WithPadding(base32.NoPadding)

// ParseKey parses a memory address. Role addresses may have colon-separated
// scopes. In a DM address the first component after "dm:" is the human.
func ParseKey(s string) (Key, error) {
	kind, address, _ := strings.Cut(s, ":")
	parts := strings.Split(address, ":")
	valid := false
	switch kind {
	case "role":
		valid = true
	case "agent":
		valid = len(parts) == 1
	case "dm":
		valid = len(parts) >= 2
	}
	for _, part := range parts {
		valid = valid && validComponent(part)
	}
	// Leave room for the prefix in a portable 255-byte filename component.
	if !valid || 2+slugEncoding.EncodedLen(len(s)) > 255 {
		return Key{}, fmt.Errorf("agentmem: invalid key %q", s)
	}
	return Key{value: s}, nil
}

func validComponent(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
			c >= '0' && c <= '9' || strings.ContainsRune("._-@+", c)) {
			return false
		}
	}
	return true
}

// String returns the original memory address.
func (k Key) String() string { return k.value }

// Slug encodes the full key as a single filename component. Its alphabet has
// one case, so distinct keys stay distinct on case-insensitive filesystems.
func (k Key) Slug() string {
	return "k-" + slugEncoding.EncodeToString([]byte(k.value))
}
