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
	"github.com/qiangli/yoke/pkg/weave"
)

// Keep the room id even when several running sessions share one agent.
func sessionsPanel() Panel {
	return panel{id: "sessions", build: func(b *Board) PanelView {
		v := PanelView{ID: "sessions", Title: "Sessions", Columns: strings.Fields("id tool model band mode task reach sprint state last_progress attachable role")}
		cards := b.dashboard.cards
		b.dashboard.stalls = nil
		if len(cards) > 0 {
			v.Columns = append(v.Columns, "age_seconds")
		}
		limit, _ := time.ParseDuration(os.Getenv("BASHY_SESSION_STALL_AFTER"))
		if limit <= 0 {
			limit = 10 * time.Minute
		}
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
			sprint = cmp.Or(run.SprintID, sprint, a.Sprint)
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
			v.Rows = append(v.Rows, []string{
				s.ID, cmp.Or(s.Tool, a.Tool), cmp.Or(s.Model, model, a.Model), strconv.Itoa(cmp.Or(s.Band, a.Band, run.Band)),
				s.Mode, cmp.Or(s.Task, a.Task), s.Reach, itoa(sprint), state,
				progress, strconv.FormatBool(attachable), cmp.Or(role, "worker"), age,
			})
		}
		v.Collapsed = fmt.Sprintf("%d live sessions", len(v.Rows))
		return v
	}}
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
