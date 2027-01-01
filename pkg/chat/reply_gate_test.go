package chat

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/qiangli/yoke/pkg/room"
)

func TestReplyTextIsNoGate(t *testing.T) {
	p := filepath.Join(t.TempDir(), "log")
	text := "Codex asks this on first start:\n\nDo you trust the contents of this directory?\n\n› 1. Yes, continue\n  2. No, quit\n\nPress enter to continue\n"
	if err := os.WriteFile(p, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	c := room.Card{ID: "x", LogPath: p}
	if checkSessionPrompt(c) == nil {
		t.Fatal("terminal trust prompt ignored")
	}
	c.Caps = []string{room.CapReplyText}
	if err := checkSessionPrompt(c); err != nil {
		t.Fatal(err)
	}
}
