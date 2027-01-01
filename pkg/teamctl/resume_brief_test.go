package teamctl

import (
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/teamrun"
)

func TestResumeBriefOnlyForOwnerFacingRoles(t *testing.T) {
	for _, a := range []teamrun.Agent{{Name: "assistant", Rank: teamrun.Assistant}, {Name: "steward", Rank: teamrun.Steward}, {Name: "worker", Kind: "interactive"}} {
		a.Note = "prior note"
		for _, text := range []string{welcome(a), resumeBrief(a, a.Note)} {
			if strings.Contains(text, role.DeliveryBrief) != (a.Name != "worker") || !strings.Contains(text, a.Note) {
				t.Errorf("%s: %s", a.Name, text)
			}
		}
	}
}
