package board

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/llmbudget"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/shape/state"
	"github.com/qiangli/yoke/pkg/steward"
	"github.com/qiangli/yoke/pkg/team"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type dashboardInputs struct {
	stalls  []sessionStall
	duties  []steward.DutyRun
	ages    []int64
	seat    []string
	summary string
	quota   []llmbudget.QuotaRow
	cards   []room.Card
}

type dashboardSource struct{}

func (dashboardSource) Name() string { return "dashboard" }
func (dashboardSource) Load(ctx context.Context, b *Board, opts Options) error {
	var err error
	b.dashboard.cards, err = room.PeekMembers()
	b.dashboard.cards = team.PageCards(b.dashboard.cards, b.GeneratedAt)
	if err == nil {
		counts := team.CountCards(b.dashboard.cards)
		for _, s := range b.Sprints {
			counts.AddSprint(s.Column, s.ManagerStatus)
		}
		b.PageCounts = &counts
	}
	if err != nil {
		b.Warnings = append(b.Warnings, "sessions: "+err.Error())
	}
	b.dashboard.quota, err = llmbudget.Quota(ctx, llmbudget.QuotaOptions{Now: b.GeneratedAt})
	if err != nil {
		b.Warnings = append(b.Warnings, "quota: "+err.Error())
	}
	dir, err := steward.DefaultDir()
	if err != nil {
		return err
	}
	auth, err := steward.PeekAuthority(dir)
	if err != nil {
		b.Warnings = append(b.Warnings, err.Error())
	}
	kept := steward.SeatKept(dir, steward.View{Authority: auth})
	var s struct {
		Agent, Tool, Model string
		Band               int
		PID                int `json:"supervisor_pid"`
	}
	session, err := os.ReadFile(filepath.Join(dir, "session.json"))
	if err != nil || json.Unmarshal(session, &s) != nil {
		if !os.IsNotExist(err) {
			b.Warnings = append(b.Warnings, "cannot read steward session, check bashy steward status")
		}
		session = []byte("null")
	}
	running := s.PID > 0 && room.PidAlive(s.PID)
	duties, err := steward.LastDuties(dir)
	if err != nil {
		b.Warnings = append(b.Warnings, err.Error())
	}
	b.dashboard.duties = duties
	if opts.Gauges {
		b.Trip = CollectTrip(ctx, b, b.GeneratedAt.Local())
		pending, err := ask.PendingNeeds()
		if err != nil {
			b.Warnings = append(b.Warnings, err.Error())
		}
		b.dashboard.ages = needsAges(pending, b.GeneratedAt)
	}
	runs, _ := json.Marshal(duties)
	home, _ := state.Home()
	b.dashboard.seat = []string{auth.Holder.Name, strconv.FormatUint(auth.Epoch, 10), strconv.FormatBool(kept), strconv.FormatBool(running), s.Agent, s.Tool, s.Model, strconv.Itoa(s.Band), strconv.FormatBool(state.AutoEnabled(home)), string(session), string(runs)}
	b.dashboard.summary = fmt.Sprintf("epoch %d, running %t, %d duties", auth.Epoch, running, len(duties))
	return nil
}

// needsAges is the age of each request that waits on the person's decision,
// oldest list order kept. It feeds the decisions gauge. A report needs no
// decision (ask.Request.ClearableReport), so the gauge does not count it: the person
// is told how many things wait on a choice, not how many cards they hold.
func needsAges(pending []ask.Request, now time.Time) []int64 {
	var ages []int64
	for _, r := range pending {
		if ask.NeedsHuman(r, now) && !r.ClearableReport() {
			ages = append(ages, int64(now.Sub(r.Created).Seconds()))
		}
	}
	return ages
}

func stewardPanel() Panel {
	return panel{id: "steward", build: func(b *Board) PanelView {
		v := PanelView{ID: "steward", Title: "Steward", Columns: []string{"holder", "epoch", "kept", "running", "agent", "tool", "model", "band", "shape_auto", "session", "duties"}}
		v.Collapsed = b.dashboard.summary
		if b.dashboard.seat != nil {
			v.Rows = [][]string{b.dashboard.seat}
			if badge := stewardSeatBadge(b); badge != nil {
				v.Badges = []*team.Badge{badge}
			}
		}
		return v
	}}
}

func stewardSeatBadge(b *Board) *team.Badge {
	seat := b.dashboard.seat
	if len(seat) < 8 {
		return nil
	}
	holder, running, agent, tool, model := seat[0], seat[3] == "true", seat[4], seat[5], seat[6]
	band, _ := strconv.Atoi(seat[7])
	name := cmp.Or(agent, holder)
	if name == "" {
		return nil
	}
	cat, labels, host := fleet.New(), fleet.Labels(), team.HostRoles(b.GeneratedAt)
	var label fleet.AgentLabel
	if m, ok := cat.Agent(name); ok {
		label = labels(m.Name)
		if model != "" && m.Model != "" && model != m.Model {
			// A-185: its level is the member's only while it runs the member's own model.
			stranger := strangerLabel(cat, tool, model, band)
			stranger.Nick, stranger.Tool = label.Nick, label.Tool
			label = stranger
		}
	} else {
		label = strangerLabel(cat, tool, model, band)
		label.Nick = name
		if t, ok := cat.Tool(tool); ok && t.Display != "" {
			label.Tool = t.Display
		}
	}
	kinds := host(name, holder)
	if (running || holder != "") && !slices.Contains(kinds, "steward") {
		kinds = append(kinds, "steward")
	}
	return team.NewBadge(label, kinds...)
}

func quotaPanel() Panel {
	return panel{id: "quota", build: func(b *Board) PanelView {
		v := PanelView{ID: "quota", Title: "Model quota", Columns: strings.Fields("account label limit configured provider plan lane window used_percent reset_at tokens balance balance_unit source observed_at stale limitations status classification headroom suggested_workers predict exhausts_at confidence immune")}
		rows := b.dashboard.quota
		for _, q := range rows {
			// Keep the CLI's timestamp, numeric and missing-value conventions in the table.
			data, err := json.Marshal(q)
			if err != nil {
				b.Warnings = append(b.Warnings, err.Error())
				continue
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(data, &fields); err != nil {
				continue
			}
			cells := make([]string, len(v.Columns))
			for i, k := range v.Columns {
				raw := fields[k]
				if len(raw) > 0 && raw[0] == '"' {
					_ = json.Unmarshal(raw, &cells[i])
				} else {
					cells[i] = string(raw)
				}
			}
			v.Rows = append(v.Rows, cells)
		}
		v.Collapsed = fmt.Sprintf("%d quota windows", len(v.Rows))
		return v
	}}
}
