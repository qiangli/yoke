package home

import (
	"os"
	"path/filepath"
	"strings"
)

// RelocationRecord stores a flat checkout's new path relative to its src root.
func RelocationRecord(flat string) string {
	return filepath.Join(filepath.Dir(flat), ".relocated", filepath.Base(flat))
}

// RelocatedCheckout follows a completed move of a flat checkout. Callers
// holding persisted paths can continue to find the same checkout after it moves.
func RelocatedCheckout(flat string) string {
	root := filepath.Dir(flat)
	if filepath.Base(root) != "src" {
		return flat
	}
	if _, err := os.Lstat(flat); !os.IsNotExist(err) {
		return flat
	}
	raw, err := os.ReadFile(RelocationRecord(flat))
	if err != nil {
		return flat
	}
	rel := strings.TrimSpace(string(raw))
	local, err := filepath.Localize(rel)
	if err != nil || !strings.Contains(rel, "/") {
		return flat
	}
	dest := filepath.Join(root, local)
	if info, err := os.Lstat(filepath.Join(dest, ".git")); err == nil && info.IsDir() {
		return dest
	}
	return flat
}
