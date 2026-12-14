package board

import (
	"cmp"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/chat"
)

// Keep the room id even when several running sessions share one agent.
func sessionsPanel() Panel {
	return panel{id: "sessions", build: func(b *Board) PanelView {
		v := PanelView{ID: "sessions", Title: "Sessions", Columns: strings.Fields("id tool model band mode task reach sprint state last_progress attachable role")}
		cards := b.dashboard.cards
		agents := make(map[string]Agent, len(b.Agents))
		for _, a := range b.Agents {
			agents[strings.ToLower(a.Name)] = a
		}
		for i, s := range chat.SummarizeSessions(cards).Sessions {
			c := cards[i]
			name := s.ID
			var run Run
			if c.Mode == "weave" {
				// Run numbers are queue-local. Match the workspace too.
				name = cmp.Or(c.Principal, name)
				for _, r := range b.Runs {
					if r.Workspace != "" && r.Workspace == c.Cwd && c.ID == fmt.Sprintf("weave-%d-%d", r.ID, c.PID) {
						run = r
						name = cmp.Or(r.Agent, name)
						break
					}
				}
			}
			a, ok := agents[strings.ToLower(name)]
			if !ok {
				a = agents[strings.ToLower(s.Nick)]
			}
			role, sprint := sessionRole(b, name)
			if role == "" {
				role, sprint = sessionRole(b, s.Nick)
			}
			progress := cmp.Or(c.Updated, c.Joined)
			attachable := false
			if info, err := os.Stat(c.LogPath); err == nil && info.Mode().IsRegular() {
				attachable = true
				progress = info.ModTime().UTC().Format(time.RFC3339)
			}
			_, model, _ := strings.Cut(s.Binding, ":")
			v.Rows = append(v.Rows, []string{
				s.ID, cmp.Or(s.Tool, a.Tool), cmp.Or(s.Model, model, a.Model), strconv.Itoa(cmp.Or(s.Band, a.Band, run.Band)),
				s.Mode, cmp.Or(s.Task, a.Task), s.Reach, itoa(cmp.Or(run.SprintID, sprint, a.Sprint)), cmp.Or(run.State, a.State, "live"),
				progress, strconv.FormatBool(attachable), cmp.Or(role, "worker"),
			})
		}
		v.Collapsed = fmt.Sprintf("%d live sessions", len(v.Rows))
		return v
	}}
}
