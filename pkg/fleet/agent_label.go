package fleet

import (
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
}

func (l AgentLabel) Text() string {
	parts := []string{l.Nick}
	for _, v := range []string{l.Tool, l.Model} {
		if v != "" {
			parts = append(parts, v)
		}
	}
	if l.Level > 0 {
		parts = append(parts, "L"+strconv.Itoa(l.Level))
	}
	return strings.Join(parts, " · ")
}

// Labels caches only for one projection of the catalog.
func Labels() func(string) AgentLabel {
	cat := New()
	seen := map[string]AgentLabel{}
	return func(name string) AgentLabel {
		if l, ok := seen[name]; ok {
			return l
		}
		l := AgentLabel{Nick: name}
		if name != "" {
			if a, ok := cat.Agent(name); ok {
				l.Nick = firstNonEmpty(a.NickName(), a.Display, name)
				l.Level = a.Band
				if t, ok := cat.Tool(a.Tool); ok {
					l.Tool = t.Display
				}
				if m, ok := cat.Model(a.Model); ok {
					l.Model = m.Display
					if l.Level == 0 {
						l.Level = m.Band
					}
				}
			}
		}
		seen[name] = l
		return l
	}
}
