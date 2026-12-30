package weave

import (
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/team"
)

// Use allowlisted display fields only. Never pass through arbitrary metadata,
// descriptions, continuity, session IDs, usernames or error messages.
var privateText = regexp.MustCompile(`(?i)[/@\\=]|\b(?:token|bearer|password|secret|api[_-]?key|localhost)\b|(?:sk|ghp|xox[baprs])[-_]|[a-z0-9_-]{24,}|\b(?:\d{1,3}\.){3}\d{1,3}\b`)
var memberName = regexp.MustCompile(`^[[:alnum:]][[:alnum:]_.-]{0,63}$`)

func displayText(s, human string) string {
	if privateText.MatchString(s) || strings.Contains(strings.ToLower(s), strings.ToLower(human)) {
		return "Private"
	}
	return s
}

func boardMembers(current []team.Member, human string) []map[string]any {
	rows := []map[string]any{}
	seen := map[string]bool{}
	now := time.Now()
	for _, m := range current {
		if !m.Bench || seen[m.Name] || !memberName.MatchString(m.Name) || displayText(m.Name, human) != m.Name {
			continue
		}
		seen[m.Name] = true
		row := map[string]any{"name": m.Name, "nick": displayText(m.Nick, human), "label": displayText(m.Label, human), "app": displayText(team.FriendlyToolName(m.Tool), human), "working": m.State == "leased", "sprint": m.Sprint}
		if !m.Since.IsZero() {
			row["since"] = m.Since
		}
		if m.Turn.Active(now) {
			row["stop_state"] = "stopped"
			if m.Turn.State == "limit" {
				row["stop_state"] = "limit"
			}
		}
		rows = append(rows, row)
	}
	return rows
}

// TodayBoardRead reads the stored brief board directly. Unlike the full
// console it never adopts a checkout's sprints or runs a command.
func TodayBoardRead(q meet.TodayRequest, human string) (any, error) {
	if !q.Valid() || !q.IsBoardRead() || human == "" {
		return nil, meet.ErrTodaySeat
	}
	dir, err := sprintStoreDir()
	if err != nil {
		return nil, err
	}
	board, err := loadBriefBoard(dir)
	if err != nil {
		return nil, err
	}
	open := board.Stories[:0]
	for _, s := range board.Stories {
		if s.Column == "doing" || s.Column == "backlog" {
			open = append(open, s)
		}
	}
	sort.Slice(open, func(i, j int) bool { return open[i].ID < open[j].ID })
	record := map[string]any{"ok": true, "read_only": true, "op": q.Op}
	if q.Op == "team" {
		current, _, err := team.TeamMemberList()
		if err != nil {
			return nil, err
		}
		record["members"] = boardMembers(current, human)
		ids := []int64{}
		for _, s := range open {
			ids = append(ids, s.ID)
		}
		record["sprint_ids"] = ids
	} else {
		todos, err := loadBoardTodos(open, false)
		if err != nil {
			return nil, err
		}
		rows := []map[string]any{}
		for i, s := range open {
			stories := []map[string]string{}
			for _, t := range todos[i] {
				status := "open"
				switch t.State {
				case "doing", "done", "wontfix", "closed", "cancelled", "canceled", "backlog", "review":
					status = t.State
				}
				stories = append(stories, map[string]string{"title": displayText(t.Title, human), "status": status})
			}
			rows = append(rows, map[string]any{"id": s.ID, "title": displayText(s.Title, human), "column": s.Column, "stories": stories})
		}
		record["sprints"] = rows
	}
	body, err := json.Marshal(record)
	if err != nil {
		return nil, err
	}
	// Account for JSON quoting in the result event too.
	wire, _ := json.Marshal(map[string]any{"text": string(body), "exit": 0})
	if len(wire) > 1<<20 {
		return map[string]any{"ok": false, "error": "board_too_large"}, nil
	}
	return record, nil
}
