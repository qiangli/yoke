package board

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/team"
	"github.com/qiangli/yoke/pkg/weave"
)

// Keep the room id even when several running sessions share one agent.
func sessionsPanel() Panel {
	return panel{id: "sessions", build: func(b *Board) PanelView {
		v := PanelView{ID: "sessions", Title: "Sessions", Columns: strings.Fields("id tool model band mode task reach sprint state last_progress attachable role")}
		cards := b.dashboard.cards
		b.dashboard.stalls = nil
		labels, cat, host := fleet.Labels(), fleet.New(), team.HostRoles(b.GeneratedAt)
		if len(cards) > 0 {
			v.Columns = append(v.Columns, "age_seconds", "display_name", "activity")
		}
		limit, _ := time.ParseDuration(os.Getenv("BASHY_SESSION_STALL_AFTER"))
		if limit <= 0 {
			limit = 10 * time.Minute
		}
		agents := make(map[string]Agent, len(b.Agents))
		for _, a := range b.Agents {
			agents[strings.ToLower(a.Name)] = a
		}
		var waits map[string]string
		if len(cards) > 0 && team.PendingActivity != nil {
			waits = team.PendingActivity(b.GeneratedAt)
		}
		for i, s := range chat.SummarizeSessions(cards).Sessions {
			c := cards[i]
			name := team.CardMember(c)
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
			// A child has its own assignment. Never inherit the parent seat.
			child := c.Mode == "oneshot" || c.Mode == "external" || c.Mode == "weave"
			if child {
				role, sprint = "worker", c.Sprint
			} else if c.Sprint > 0 && c.Sprint != sprint {
				role, sprint = "worker", c.Sprint
			}
			// A room heartbeat proves liveness only. Until the first progress
			// signal, age the session from its assignment.
			last, _ := time.Parse(time.RFC3339, c.Joined)
			observe := func(at time.Time) {
				if at.After(last) {
					last = at
				}
			}
			observe(run.StartedAt)
			attachable := false
			if info, err := os.Stat(c.LogPath); err == nil && info.Mode().IsRegular() {
				attachable = true
				observe(info.ModTime())
			}
			sprint = cmp.Or(run.SprintID, sprint)
			if !child {
				sprint = cmp.Or(sprint, a.Sprint)
			}
			state := cmp.Or(run.State, a.State, "live")
			for _, sp := range b.Sprints {
				if sprint == 0 || sp.ID != sprint || sp.Column != "doing" {
					continue
				}
				for _, event := range sp.thread {
					if event.Author != "" && event.Kind != "stalled" && (strings.EqualFold(event.Author, name) || strings.EqualFold(event.Author, s.Nick) || role == "manager" && strings.EqualFold(event.Author, sp.LeaseHolder)) {
						observe(event.At)
					}
				}
				observe(sessionHead(cmp.Or(run.Workspace, c.Cwd)))
				if !last.IsZero() && b.GeneratedAt.Sub(last) > limit {
					state = "stalled"
					b.dashboard.stalls = append(b.dashboard.stalls, sessionStall{sprint, s.ID, last})
				}
				break
			}
			progress, age := "", ""
			if !last.IsZero() {
				progress = last.UTC().Format(time.RFC3339)
				age = itoa(max(0, int64(b.GeneratedAt.Sub(last).Seconds())))
			}
			_, model, _ := strings.Cut(s.Binding, ":")
			label := labels(a.Name)
			if ran := cmp.Or(s.Model, model, run.Model); a.Name == "" || ran != "" && ran != a.Model {
				// The member's level holds for its own model only.
				stranger := strangerLabel(cat, s.Tool, ran, cmp.Or(s.Band, run.Band))
				if a.Name != "" {
					stranger.Nick, stranger.Tool = label.Nick, label.Tool
				}
				label = stranger
			}
			display := cmp.Or(c.Nick, name)
			if member, known := cat.Agent(name); known {
				display = member.NickName()
				label.Nick = display
			}
			activity := team.SessionActivity(c, waits, b.GeneratedAt)
			if run.State == "working" && activity == "idle" {
				activity = "working"
			}
			kinds := append(host(name, a.Name, s.ID, c.Instance), cmp.Or(role, "worker"))
			v.Badges = append(v.Badges, team.NewBadge(label, kinds...))
			v.Rows = append(v.Rows, []string{
				s.ID, cmp.Or(s.Tool, a.Tool), cmp.Or(s.Model, model, a.Model), strconv.Itoa(cmp.Or(s.Band, a.Band, run.Band)),
				s.Mode, cmp.Or(s.Task, a.Task), s.Reach, itoa(sprint), state,
				progress, strconv.FormatBool(attachable), cmp.Or(role, "worker"), age, display, activity,
			})
		}
		v.Collapsed = fmt.Sprintf("%d live sessions", len(v.Rows))
		return v
	}}
}

// strangerLabel describes a session of no registered agent by display names from
// the catalog only: its ID, and a binding with a path or a credential, stay out.
func strangerLabel(cat *fleet.Catalog, tool, model string, band int) fleet.AgentLabel {
	l := fleet.AgentLabel{Nick: "Agent", Level: band}
	if t, ok := cat.Tool(tool); ok && t.Display != "" {
		l.Nick = t.Display
	}
	if m, ok := cat.Model(model); ok {
		l.Model = m.Display
		if band == 0 || band == m.Band {
			l.Level, l.Source = m.Band, m.BandSource
		}
	}
	return l
}

// A session can have no repository yet, or a repository without a commit.
func sessionHead(dir string) time.Time {
	if dir == "" {
		return time.Time{}
	}
	repo, err := git.PlainOpen(dir)
	if err != nil {
		return time.Time{}
	}
	head, err := repo.Head()
	if err != nil {
		return time.Time{}
	}
	commit, err := repo.CommitObject(head.Hash())
	if err != nil {
		return time.Time{}
	}
	return commit.Committer.When
}

type sessionStall struct {
	sprint  int64
	session string
	last    time.Time
}

// NotifyStalls runs only on a gauge refresh. Panel reads stay observational.
func NotifyStalls(b *Board) error {
	var err error
	for _, s := range b.dashboard.stalls {
		err = errors.Join(err, weave.NotifySessionStall(s.sprint, s.session, s.last))
	}
	return err
}
