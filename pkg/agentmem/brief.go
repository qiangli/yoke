// Copyright (c) 2026 qiangli
// See LICENSE for licensing information.

package agentmem

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"unicode/utf8"
)

const (
	maxBriefBytes = 24 << 10
	maxRoomBytes  = 8 << 10
	maxRoomTurns  = 20
	trimmed       = "[trimmed]"
)

// Brief assembles Markdown from the notes and pointers belonging to store.
// Missing source records are skipped. Other lookup failures are returned.
func Brief(store *Store, src Sources) (string, error) {
	noteData, err := store.read(notesFile)
	if err != nil {
		return "", err
	}
	notes := string(noteData)
	var continuity, next, sprint, room string
	if src != nil {
		index, err := store.LoadIndex()
		if err != nil {
			return "", err
		}
		if index.LatestHandoff != "" {
			continuity, next, err = src.HandoffBrief(index.LatestHandoff)
			if errors.Is(err, fs.ErrNotExist) {
				continuity, next = "", ""
			} else if err != nil {
				return "", fmt.Errorf("agentmem: handoff %q: %w", index.LatestHandoff, err)
			}
		}
		if index.SprintUUID != "" {
			sprint, err = src.SprintContinuity(index.SprintUUID)
			if errors.Is(err, fs.ErrNotExist) {
				sprint = ""
			} else if err != nil {
				return "", fmt.Errorf("agentmem: sprint %q: %w", index.SprintUUID, err)
			}
		}
		room, err = recentConversation(index.Rooms, src)
		if err != nil {
			return "", err
		}
	}

	room = trimText(room, maxRoomBytes, true)
	if next != "" {
		next = "**Next action**\n\n" + next
	}
	headings := []string{
		"## Notes\n\n", "## Latest handoff\n\n", "## Sprint continuity\n\n", "## Recent conversation\n\n",
	}
	bodies := [][]*string{{&notes}, {&continuity, &next}, {&sprint}, {&room}}

	// Include Markdown headings and separators in the byte budget.
	size := 0
	for i, parts := range bodies {
		heading := headings[i]
		for _, part := range parts {
			if *part != "" {
				size += len(heading) + len(*part) + 2
				heading = ""
			}
		}
	}
	for _, part := range []*string{&room, &sprint, &continuity, &next, &notes} {
		if size <= maxBriefBytes {
			break
		}
		before := len(*part)
		*part = trimText(*part, max(len(trimmed), before-(size-maxBriefBytes)), part == &room)
		size -= before - len(*part)
	}

	var out strings.Builder
	out.Grow(size)
	for i, parts := range bodies {
		heading := headings[i]
		for _, part := range parts {
			if *part != "" {
				out.WriteString(heading)
				out.WriteString(*part)
				out.WriteString("\n\n")
				heading = ""
			}
		}
	}
	return out.String(), nil
}

func recentConversation(rooms []string, src Sources) (string, error) {
	// A tail is already rendered, so a single room can supply the complete
	// turn budget. Walk backwards to skip stale or empty room pointers.
	for i := len(rooms) - 1; i >= 0; i-- {
		if rooms[i] == "" {
			continue
		}
		tail, err := src.RoomTail(rooms[i], maxRoomTurns, maxRoomBytes)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("agentmem: room %q: %w", rooms[i], err)
		}
		if tail != "" {
			return tail, nil
		}
	}
	return "", nil
}

// trimText keeps whole UTF-8 runes and includes the marker in its byte budget.
func trimText(s string, limit int, keepTail bool) string {
	if len(s) <= limit {
		return s
	}
	if limit <= len(trimmed)+1 {
		return trimmed
	}
	keep := limit - len(trimmed) - 1
	if keepTail {
		s = strings.TrimPrefix(s, trimmed+"\n")
		start := len(s) - keep
		for start < len(s) && !utf8.RuneStart(s[start]) {
			start++
		}
		return trimmed + "\n" + s[start:]
	}
	for keep > 0 && !utf8.RuneStart(s[keep]) {
		keep--
	}
	return s[:keep] + "\n" + trimmed
}
