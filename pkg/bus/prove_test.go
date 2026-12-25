package bus

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/room"
)

// The caller comes from the process tree and the live launch records. Every
// row names what the environment or the caller could have claimed instead.
func TestProveCaller(t *testing.T) {
	cards := []room.Card{
		{ID: "outer", PID: 10, HolderStart: "s10", Tool: "claude", Mode: "interactive"},
		{ID: "pool-inner", PID: 20, HolderStart: "s20", Tool: "codex", Mode: "interactive", Principal: "dhnt:agent/7249fcad-dc08-43d8-8319-36d8d3d2f8a8"},
		{ID: "shell:30", PID: 30, Tool: "bashy"},
	}
	cards = append(cards, room.Card{ID: "earlier", PID: 40, HolderStart: "old"}, room.Card{ID: "undated", PID: 50})
	old := pidStart
	t.Cleanup(func() { pidStart = old })
	pidStart = func(pid int) (string, bool) { return fmt.Sprintf("s%d", pid), true }
	none := func() (ProcessSpeaker, bool, error) { return ProcessSpeaker{}, false, nil }
	for _, tc := range []struct {
		name    string
		tree    []int // this process's ancestors, nearest first
		speaker func() (ProcessSpeaker, bool, error)
		marked  bool
		tty     bool
		session string
		person  bool
		refused bool
	}{
		{name: "plain terminal", tree: []int{30, 2}, speaker: none, tty: true, person: true},
		{name: "no terminal", tree: []int{2}, speaker: none, refused: true},
		{name: "marker without a session", tree: []int{2}, speaker: none, marked: true, tty: true, refused: true},
		{name: "reused process number", tree: []int{40}, speaker: none, refused: true},
		{name: "record without a start time", tree: []int{50}, speaker: none, refused: true},
		{name: "launched session", tree: []int{20, 10}, speaker: none, tty: true, session: "pool-inner"},
		{name: "session that dropped its markers", tree: []int{30, 10}, speaker: none, tty: true, session: "outer"},
		{name: "attended vendor tool is not the person", tree: []int{5}, tty: true,
			speaker: func() (ProcessSpeaker, bool, error) { return ProcessSpeaker{"someone", "claude"}, true, nil }},
		{name: "service", tree: []int{5}, tty: true, refused: true,
			speaker: func() (ProcessSpeaker, bool, error) { return ProcessSpeaker{"host", "service"}, true, nil }},
		{name: "detached vendor tool", tree: []int{5}, tty: true, refused: true,
			speaker: func() (ProcessSpeaker, bool, error) { return ProcessSpeaker{}, false, errors.New("detached") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			walk := func(match func(int) bool) int {
				for _, pid := range tc.tree {
					if match(pid) {
						return pid
					}
				}
				return 0
			}
			c, err := proveCaller(cards, walk, tc.speaker, tc.marked, tc.tty)
			if (err != nil) != tc.refused || c.Person != tc.person || c.Session != tc.session {
				t.Fatalf("got %+v %v", c, err)
			}
		})
	}
}

// A child is not known by the launcher its Principal names.
func TestCardNamesAreTheSessionsOwn(t *testing.T) {
	const boss, own = "7249fcad-dc08-43d8-8319-36d8d3d2f8a8", "00000000-0000-4000-8000-000000000001"
	names := CardNames(room.Card{ID: "pool-child", Principal: "dhnt:agent/" + boss, Instance: own})
	if strings.Contains(strings.Join(names, " "), boss) || !strings.Contains(strings.Join(names, " "), own) {
		t.Fatal(names)
	}
}

func TestTerminalProgram(t *testing.T) {
	for name, want := range map[string]bool{"login": true, "gnome-terminal-": true, "iterm2": true, "tmux": false, "code": false, "node": false, "": false} {
		if terminalProgram(name) != want {
			t.Errorf("%q: %v", name, !want)
		}
	}
}
