package team

import (
	"slices"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/role"
)

// Above reports whether a session known by the caller names holds a seat
// above one the target holds, in the target's own chain.
func Above(caller, target []string, now time.Time) (bool, error) {
	g, err := loadGraph(now)
	if err != nil {
		return false, err
	}
	held := func(names []string) []string {
		var labels []string
		for _, label := range sortedLabels(g) {
			entry := g[label]
			if label != "owner" && slices.ContainsFunc(names, func(n string) bool {
				actor := namedCaller(n)
				return n != "" && entry.heldBy(actor)
			}) {
				labels = append(labels, label)
			}
		}
		return labels
	}
	mine := held(caller)
	if len(mine) == 0 {
		return false, nil
	}
	theirs := held(target)
	for _, label := range theirs {
		if slices.Contains(mine, label) {
			return false, nil // the same holder under another name
		}
	}
	for _, label := range theirs {
		path, err := g.walk(label, "owner")
		if err != nil {
			continue
		}
		for _, link := range path[1:] {
			if slices.Contains(mine, link.Label) {
				return true, nil
			}
		}
	}
	return false, nil
}

func namedCaller(name string) caller {
	if id, ok := bus.ExplicitInstanceID(name); ok {
		return caller{instance: id}
	}
	return caller{name: strings.TrimSpace(name)}
}

func init() { agentpool.SeatRank, agentpool.LapsedSeat = seatRank, lapsedSeat }

// lapsedSeat grants nothing: it only words the refusal for a manager whose
// seat ran out, who would otherwise be told to ask a manager.
func lapsedSeat(names []string) (label, retake string) {
	g, err := loadGraph(time.Now())
	if err != nil {
		return "", ""
	}
	for _, label := range sortedLabels(g) {
		entry := g[label]
		number, sprint := strings.CutPrefix(label, "conductor:")
		if !sprint || entry.Liveness != role.LivenessLapsed {
			continue
		}
		entry.Liveness = role.LivenessLive
		if slices.ContainsFunc(names, func(n string) bool { return n != "" && entry.heldBy(namedCaller(n)) }) {
			return label, "bashy sprint take " + number + " --owner " + entry.Holder
		}
	}
	return "", ""
}

func seatRank(names []string) string {
	g, err := loadGraph(time.Now())
	if err != nil {
		return ""
	}
	rank := ""
	for _, label := range sortedLabels(g) {
		if !slices.ContainsFunc(names, func(n string) bool { return n != "" && g[label].heldBy(namedCaller(n)) }) {
			continue
		}
		switch {
		case label == "assistant" || label == "steward":
			return "host"
		case strings.HasPrefix(label, "conductor:"):
			rank = "manager"
		}
	}
	return rank
}
