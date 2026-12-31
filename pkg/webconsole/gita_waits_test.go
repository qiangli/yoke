package webconsole

import (
	"github.com/qiangli/yoke/pkg/team"
	"testing"
)

func TestGitaQuietWithoutLiveManager(t *testing.T) {
	old := currentAssistant
	currentAssistant = func() (string, string) { return "", "" }
	t.Cleanup(func() { currentAssistant = old })
	currentAssistant = func() (string, string) { return "assistant", "" }
	for _, c := range []struct {
		name string
		m    team.Member
		held bool
	}{
		{"sprint", team.Member{Name: "child", Sprint: 7}, true},
		{"idle starter", team.Member{Name: "child", Starter: "parent"}, true},
		{"person outside sprint with assistant", team.Member{Name: "child"}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			byName := startersByName([]team.Member{c.m, {Name: "assistant", State: "live"}, {Name: "parent", State: "idle"}})
			if c.m.Sprint > 0 {
				delete(byName, "assistant")
			}
			if got := heldAbove(c.m, byName); got != c.held {
				t.Errorf("heldAbove=%v want %v", got, c.held)
			}
		})
	}
}
