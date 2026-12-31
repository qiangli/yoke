package fleet

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// AgentLabel is presentation only. Keep the registered address separate for
// routing and never show provider targets or credentials as model names.
type AgentLabel struct {
	Nick  string
	Tool  string
	Model string
	Level int
	// Source says where Level comes from (BandMeasured, BandDerived, …). Empty
	// is an estimate, as everywhere in the catalog.
	Source string
}

// Measured reports whether the level was earned on work that was checked. Any
// other level is an estimate.
func (l AgentLabel) Measured() bool {
	return l.Level > 0 && (l.Source == BandMeasured || l.Source == BandDerived)
}

func (l AgentLabel) Text() string {
	parts := []string{l.Nick}
	for _, v := range []string{l.Tool, l.Model} {
		if v != "" {
			parts = append(parts, v)
		}
	}
	if l.Level > 0 && l.Source == BandCascade {
		parts = append(parts, "X"+strconv.Itoa(l.Level))
	} else if l.Level > 0 {
		parts = append(parts, "L"+strconv.Itoa(l.Level))
	}
	return strings.Join(parts, " · ")
}

// listedStandings is Standings for the pages: they ask every few seconds, so it
// is worked out again only when the catalog or the ladder changed.
func (c *Catalog) listedStandings() []Standing {
	ladder, _ := c.Ladder()
	key, _ := json.Marshal(ladder)
	out, _ := memoized(c, "standings"+string(key), []string{dirAgents, dirModels, dirTools}, func() ([]Standing, []error) {
		byName, errs := c.Standings(ladder)
		return slices.Collect(maps.Values(byName)), errs
	})
	return out
}

// Labels caches only for one projection of the catalog. The level is the one
// `agent list` shows, so no two places disagree about an agent.
func Labels() func(string) AgentLabel {
	cat := New()
	seen := map[string]AgentLabel{}
	var standings map[string]Standing
	return func(name string) AgentLabel {
		if l, ok := seen[name]; ok {
			return l
		}
		l := AgentLabel{Nick: name}
		if name != "" {
			if a, ok := cat.Agent(name); ok {
				l.Nick = firstNonEmpty(a.NickName(), a.Display, name)
				l.Level, l.Source = a.Band, a.BandSource
				if l.Level == 0 {
					if standings == nil {
						standings = map[string]Standing{}
						for _, s := range cat.listedStandings() {
							standings[s.Agent] = s
						}
					}
					l.Level, l.Source = standings[a.Name].Band, standings[a.Name].Source
				}
				if t, ok := cat.Tool(a.Tool); ok {
					l.Tool = t.Display
				}
				if m, ok := cat.Model(a.Model); ok {
					l.Model = m.Display
				}
			}
		}
		seen[name] = l
		return l
	}
}
