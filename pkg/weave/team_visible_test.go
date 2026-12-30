package weave

import (
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/team"
)

func TestTeamVisible(t *testing.T) {
	since := time.Now()
	rows := boardMembers([]team.Member{{Name: "Lark", Bench: true, State: "live", Activity: "quiet", Sprint: 27, Since: since, Task: "/home/secret/name", Starter: "secret", Session: "oneshot-secret"}, {Name: "Other", State: "live"}}, titleFilter("owner", ""))
	if len(rows) != 1 || rows[0]["state"] != "quiet" || rows[0]["working"] != true || rows[0]["sprint"] != int64(27) || rows[0]["since"] != since {
		t.Fatal(rows)
	}
	for _, key := range []string{"session", "task", "starter", "window", "last_output"} {
		if _, ok := rows[0][key]; ok {
			t.Fatal(key)
		}
	}
}
