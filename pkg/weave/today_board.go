package weave

import (
	"encoding/json"
	"net/netip"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/hostauth"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/team"
)

// Use allowlisted display fields only. Never pass through arbitrary metadata,
// descriptions, continuity, session IDs, usernames or error messages.
var (
	// Identifiers used to prepare drafts retain stricter limits than prose.
	privateMember = regexp.MustCompile(`(?i)\b(?:token|bearer|password|secret|api[_-]?key|localhost)\b|(?:sk|ghp|xox[baprs])[-_]|[a-z0-9_-]{24,}`)
	memberName    = regexp.MustCompile(`^[[:alnum:]][[:alnum:]_.-]{0,63}$`)
	privatePath   = regexp.MustCompile(`(^|[[:space:]("'=:\x60])(?:~?/|[A-Za-z]:[/\\])[^/\\[:space:]<>"'\x60]+(?:[/\\][^/\\[:space:]<>"'\x60,;()]+)+`)
	emailAddress  = regexp.MustCompile(`[[:alnum:]_.%+-]+@[[:alnum:]_.-]*[[:alnum:]]`)
	ipv4Candidate = regexp.MustCompile(`(?:[0-9]{1,3}\.){3}[0-9]{1,3}`)
	ipv6Candidate = regexp.MustCompile(`(?:[0-9a-fA-F]{0,4}:){2,}[0-9a-fA-F:.]*`)
	keySetting    = regexp.MustCompile(`(?i)(\b(?:token|password|secret|(?:api[_-]?)?key)\s*[:=]\s*)(?:"[^"]+"|'[^']+'|[^[:space:],;]+)`)
	keyPrefix     = regexp.MustCompile(`(?i)\b(?:sk-|gh[pousr]_|github_pat_|xox[baprs]-|AKIA|ASIA|AIza|glpat-|npm_)[a-z0-9_-]{8,}`)
	longRun       = regexp.MustCompile(`[a-zA-Z0-9]{32,}`)
)

// Compile the account-specific match once per read. A login like "ann"
// must not remove the middle of "planning".
func titleFilter(login, fullName string) func(string) string {
	names := []string{regexp.QuoteMeta(login)}
	if fullName != "" {
		names = append([]string{regexp.QuoteMeta(fullName)}, names...)
	}
	person := regexp.MustCompile(`(?i)(?:` + strings.Join(names, "|") + `)`)
	return func(s string) string {
		s = keySetting.ReplaceAllString(s, "${1}[key]")
		s = privatePath.ReplaceAllString(s, "${1}[path]")
		s = emailAddress.ReplaceAllString(s, "[private]")
		s = ipv6Candidate.ReplaceAllStringFunc(s, redactIP)
		s = ipv4Candidate.ReplaceAllStringFunc(s, redactIP)
		s = keyPrefix.ReplaceAllString(s, "[key]")
		s = longRun.ReplaceAllStringFunc(s, func(token string) string {
			digits := strings.IndexAny(token, "0123456789") >= 0
			if digits && strings.Trim(token, "0123456789") != "" {
				return "[key]"
			}
			return token
		})
		var out strings.Builder
		last := 0
		for _, pos := range person.FindAllStringIndex(s, -1) {
			a, b := pos[0], pos[1]
			if a > 0 && isNameByte(s[a-1]) || b < len(s) && isNameByte(s[b]) {
				continue
			}
			out.WriteString(s[last:a])
			out.WriteString("[private]")
			last = b
		}
		if last == 0 {
			return s
		}
		out.WriteString(s[last:])
		return out.String()
	}
}

func boardMembers(current []team.Member, displayText func(string) string) []map[string]any {
	rows := []map[string]any{}
	seen := map[string]bool{}
	now := time.Now()
	for _, m := range current {
		if !m.Bench || seen[m.Name] || !memberName.MatchString(m.Name) || privateMember.MatchString(m.Name) || displayText(m.Name) != m.Name {
			continue
		}
		seen[m.Name] = true
		row := map[string]any{"name": m.Name, "nick": displayText(m.Nick), "label": displayText(m.Label), "app": displayText(team.FriendlyToolName(m.Tool)), "working": m.State == "leased", "sprint": m.Sprint}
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
	var seats map[string]int64
	if q.Op == "team" {
		seats = make(map[string]int64)
	}
	board, err := readStoredBriefBoard(dir, seats)
	if err != nil {
		return nil, err
	}
	open := board.Stories[:0]
	for _, s := range board.Stories {
		if s.Column == "review" {
			s.Column = "doing"
		}
		if s.Column == "doing" || s.Column == "backlog" {
			open = append(open, s)
		}
	}
	sort.Slice(open, func(i, j int) bool { return open[i].ID < open[j].ID })
	displayText := titleFilter(human, hostauth.CurrentDisplayName())
	record := map[string]any{"ok": true, "read_only": true, "op": q.Op}
	if q.Op == "team" {
		current, err := team.PeekMembers()
		if err != nil {
			return nil, err
		}
		for i, m := range current {
			if m.Sprint == 0 {
				current[i].Sprint = seats[m.Session]
				if current[i].Sprint == 0 {
					current[i].Sprint = seats[m.Name]
				}
			}
		}
		record["members"] = boardMembers(current, displayText)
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
				stories = append(stories, map[string]string{"title": displayText(t.Title), "status": status})
			}
			rows = append(rows, map[string]any{"id": s.ID, "title": displayText(s.Title), "column": s.Column, "stories": stories})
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

func isNameByte(b byte) bool {
	return b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '_'
}

// Check both families separately so a label or port next to an IPv4
// address cannot make the entire match look like an invalid IPv6 address.
func redactIP(token string) string {
	value := strings.TrimSuffix(token, ".")
	if _, err := netip.ParseAddr(value); err == nil {
		return "[private]" + strings.TrimPrefix(token, value)
	}
	return token
}
