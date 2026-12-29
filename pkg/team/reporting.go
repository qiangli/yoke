// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package team

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/role"
)

// ReportLine is one row of "who reports to whom": a role, its parent, who
// holds it and whether that holder runs. It carries no session, lease or
// model identifier.
type ReportLine struct {
	Role        string `json:"role"`
	Kind        string `json:"kind"` // owner, assistant, steward, deputy, manager, worker or role
	ReportsTo   string `json:"reports_to,omitempty"`
	Sprint      int64  `json:"sprint,omitempty"`
	SprintTitle string `json:"sprint_title,omitempty"`
	Member      string `json:"member,omitempty"` // the name `team assign --to` takes
	Name        string `json:"name,omitempty"`   // the name to show
	Running     bool   `json:"running"`
	Task        string `json:"task,omitempty"`
}

// Reporting is the chain of command as the Team page shows it. It reads the
// record `team show` prints and leaves out sprints that are not in work.
func Reporting() ([]ReportLine, error) {
	now := time.Now()
	g, err := loadGraph(now)
	if err != nil {
		return nil, err
	}
	all, err := members(g)
	if err != nil {
		return nil, err
	}
	sprints := map[int64]role.SprintSeat{}
	if role.SprintSeats != nil {
		seats, err := role.SprintSeats(now)
		if err != nil {
			return nil, err
		}
		for _, s := range seats {
			sprints[s.Number] = s
		}
	}
	holder := func(label string) (Member, bool) {
		i := slices.IndexFunc(all, func(m Member) bool { return slices.Contains(m.Seats, label) })
		if i < 0 {
			return Member{}, false
		}
		return all[i], true
	}
	var out []ReportLine
	for _, label := range sortedLabels(g) {
		entry := g[label]
		line := ReportLine{Role: label, Kind: "role", ReportsTo: entry.ReportsTo}
		switch {
		case label == "owner", label == "assistant", label == "steward":
			line.Kind = label
		case strings.HasPrefix(label, "deputy:"):
			line.Kind = "deputy"
		case strings.HasPrefix(label, "conductor:"):
			line.Kind = "manager"
			if _, err := fmt.Sscanf(label, "conductor:%d", &line.Sprint); err != nil {
				continue
			}
			s := sprints[line.Sprint]
			if s.Ended || !s.Open && entry.Liveness != role.LivenessLive {
				continue
			}
			line.SprintTitle = s.Title
		}
		if m, ok := holder(label); ok {
			line.Member, line.Name = m.Name, memberName(m)
			line.Running = m.Session != ""
		} else if entry.Holder != "" && line.Kind != "owner" {
			// A holder that is no member of this computer. Its id stays here.
			line.Name = AssistantDisplayName(entry.Holder)
			if line.Name == "Assistant" {
				line.Name = "An agent outside your team"
			}
			line.Running = entry.Liveness == role.LivenessLive
		}
		out = append(out, line)
	}
	for _, m := range all {
		if m.Role != "worker" || m.Sprint == 0 {
			continue
		}
		parent := fmt.Sprintf("conductor:%d", m.Sprint)
		if !slices.ContainsFunc(out, func(l ReportLine) bool { return l.Role == parent }) {
			continue
		}
		out = append(out, ReportLine{Role: "worker", Kind: "worker", ReportsTo: parent, Sprint: m.Sprint,
			Member: m.Name, Name: memberName(m), Running: m.Session != "", Task: m.Task})
	}
	order := []string{"owner", "assistant", "steward", "deputy", "manager", "worker", "role"}
	slices.SortStableFunc(out, func(a, b ReportLine) int {
		// A sprint's workers follow its manager, the newest sprint first.
		rank := func(l ReportLine) int {
			if l.Kind == "worker" {
				return slices.Index(order, "manager")
			}
			return slices.Index(order, l.Kind)
		}
		return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(b.Sprint, a.Sprint),
			cmp.Compare(slices.Index(order, a.Kind), slices.Index(order, b.Kind)))
	})
	return out, nil
}

func memberName(m Member) string {
	return cmp.Or(strings.TrimSpace(m.Label), strings.TrimSpace(m.Nick), m.Name)
}
