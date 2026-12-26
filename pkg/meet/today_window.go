package meet

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
)

// A terminal address can be reused after exit. Replies and conversation
// history belong to this launch only, even if the next one has the same name.
func windowKey(c room.Card) string {
	return team.ConversationKey(fmt.Sprintf("session:%s:%d:%s", c.ID, c.PID, c.HolderStart))
}

// Reuse the same terminal selected by SeatSession for an existing role. The
// instance claim is an alias for attribution, never a second delivery target.
func todayWindows(out []TodaySeat, cards []room.Card, sprints []role.SprintSeat, assistant string, now time.Time) []TodaySeat {
	represented := map[string]string{}

	out[0].card, _ = team.SeatSession(assistant, "", cards)
	// Depending on which card the launcher stamped, a proven reply or a
	// board comment may identify the instance instead of the terminal.
	claims := map[string]string{}
	for _, claim := range cards {
		instance, ok := strings.CutPrefix(claim.ID, "instance:")
		if !ok || instance == "" {
			continue
		}
		if c, found := team.SeatSession(claim.ID, instance, cards); found {
			claims[c.ID] = claim.ID
		}
	}
	// The assistant and Today launches have a registered conversation of
	// their own. An ordinary exact-name role also retains its durable key.
	// A pinned alias (one reviewer name can cover several windows) must
	// never acquire a sibling's history when the board is reordered.
	for _, s := range out {
		c := s.card
		if c.ID == "" || represented[c.ID] != "" {
			continue
		}
		if s.ID == "assistant" || strings.HasPrefix(s.ID, "member:") || s.Name == c.ID && !opaqueWindow.MatchString(c.ID) {
			represented[c.ID] = s.AgentKey
		}
	}
	for i := range out {
		s := &out[i]
		c := s.card
		if c.PID <= 0 || !chat.SteerableCard(c) {
			continue
		}
		key := represented[c.ID]
		if key == "" {
			key = windowKey(c)
			represented[c.ID] = key
		}
		if s.AgentKey != key {
			s.RoleKey, s.AgentKey = s.AgentKey, key
		}
	}
	for _, c := range cards {
		if c.ID == "" || c.PID <= 0 || strings.HasPrefix(c.ID, "instance:") || !chat.SteerableCard(c) || represented[c.ID] != "" {
			continue
		}
		key := windowKey(c)
		represented[c.ID] = key
		out = append(out, TodaySeat{ID: "session:" + c.ID, AgentKey: key, Live: true, card: c})
	}
	for i := range out {
		s := &out[i]
		c := s.card
		// Keep the opaque address in the seat and conversation key only.
		if opaqueWindow.MatchString(s.Name) {
			if c.ID != "" {
				s.Name = windowNick(c)
			} else {
				s.Name = windowName(s.Name)
				s.Nick, s.Label = s.Name, s.Name
			}
		}
		if c.PID <= 0 || !chat.SteerableCard(c) {
			continue
		}
		s.SessionKey = windowKey(c)
		s.instance = claims[c.ID]
		s.Context = windowContext(*s, sprints)
		if c.Turn != nil && c.Turn.State == "limit" && !c.Turn.Blocks(now) {
			s.Notice = "plan limit reached earlier, may work again"
		}
		if c.Turn.Blocks(now) {
			s.Live = false
			s.Stopped = "stopped"
			if c.Turn.State == "limit" {
				s.Stopped += ": plan limit"
				if !c.Turn.Inferred && c.Turn.Reset.After(now) {
					s.Stopped += " until " + c.Turn.Reset.Local().Format("15:04")
				}
			}
		}
		if s.Name == "" {
			s.Name = windowNick(c)
		}
	}
	return out
}

func windowContext(s TodaySeat, sprints []role.SprintSeat) string {
	c := s.card
	joined, _ := time.Parse(time.RFC3339, c.Joined)
	var context string
	if _, number, ok := strings.Cut(s.ID, ":"); ok && (strings.HasPrefix(s.ID, "manager:") || strings.HasPrefix(s.ID, "supervisor:")) {
		context = "Sprint " + number
		if s.Task != "" {
			context += " · " + s.Task
		}
	} else {
		ids := []string{c.ID}
		if s.instance != "" {
			ids = append(ids, s.instance)
		}
		var latest time.Time
		for _, sprint := range sprints {
			for _, id := range ids {
				if at := sprint.LastWrite[id]; at.After(latest) && !at.Before(joined) {
					latest = at
					context = fmt.Sprintf("Sprint %d", sprint.Number)
					if sprint.Title != "" {
						context += " · " + sprint.Title
					}
				}
			}
		}
		if context == "" && c.Cwd != "" {
			context = filepath.Base(c.Cwd)
		}
	}
	if !joined.IsZero() {
		if context != "" {
			context += " · "
		}
		context += "started " + joined.Local().Format("15:04")
	}
	return context
}

var opaqueWindow = regexp.MustCompile(`(?i)(?:-[a-f0-9]{8}$|^instance[:/]|^dhnt:agent/|^pool-|^[0-9a-f]{8}-[0-9a-f-]{27}$)`)

func windowName(name string) string {
	if i := opaqueWindow.FindStringIndex(name); i != nil && i[0] > 0 {
		return name[:i[0]]
	}
	return "Agent"
}

func windowNick(c room.Card) string {
	if c.Nick != "" && c.Nick != c.ID && !opaqueWindow.MatchString(c.Nick) {
		return c.Nick
	}
	if c.Tool != "" {
		return c.Tool
	}
	return "Agent"
}

// Use only display names from the catalog for models. A provider binding
// can contain local paths or credentials.
func windowLabel(cat *fleet.Catalog, s TodaySeat) fleet.AgentLabel {
	c := s.card
	name := c.Member
	if name == "" {
		// Only a registered name can supply metadata. A nickname or a tool
		// such as “claude” can coincide with an unrelated team member.
		name = c.ID
		if strings.HasPrefix(s.ID, "member:") {
			name = s.Name
		}
	}
	label := fleet.AgentLabel{Nick: windowNick(c), Tool: c.Tool, Level: c.Band}
	model := c.Model
	if model == "" {
		_, model, _ = strings.Cut(c.Binding, ":")
	}
	if !strings.HasPrefix(s.ID, "session:") && c.Nick == "" && s.Name != "" {
		label.Nick = s.Name
	}
	if a, ok := cat.Agent(name); ok {
		if nick := a.NickName(); nick != "" {
			label.Nick = nick
		}
		if label.Tool == "" {
			label.Tool = a.Tool
		}
		if model == "" {
			model = a.Model
		}
		if label.Level == 0 {
			label.Level = a.Band
		}
	}
	if t, ok := cat.Tool(label.Tool); ok && t.Display != "" {
		label.Tool = t.Display
	}
	if model != "" {
		if m, ok := cat.Model(model); ok {
			label.Model = m.Display
			if label.Level == 0 {
				label.Level = m.Band
			}
		}
	}
	if strings.EqualFold(label.Nick, c.Tool) || strings.EqualFold(label.Nick, label.Tool) {
		label.Nick = label.Tool
		label.Tool = ""
	}
	return label
}
