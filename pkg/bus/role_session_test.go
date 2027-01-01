package bus

import (
	"os"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/room"
)

func TestRoleSession(t *testing.T) {
	worker := room.Card{ID: "oneshot-1", Mode: "oneshot", Member: "fern", PID: os.Getpid()}
	live := room.Card{ID: "fern-live", Nick: "fern", Mode: "interactive"}
	for _, tc := range []struct {
		name, target string
		extra        room.Card
		refuse       bool
	}{
		{"unrelated worker", "other", room.Card{}, false},
		{"task id remains a task", "oneshot-1", live, true},
		{"interactive sibling", "fern", live, false},
		{"another task", "fern", room.Card{ID: "oneshot-2", Member: "fern", Mode: "oneshot"}, true},
		{"watch only", "fern", room.Card{ID: "watch", Member: "fern", Mode: "peek", CtlSock: "watch"}, true},
		{"ended external inbox", "fern", room.Card{ID: "expired", Mode: "external", Member: "fern", LeaseUntil: "2000-01-01T00:00:00Z", Caps: []string{room.CapInboxStream}}, true},
		{"external inbox", "fern", room.Card{ID: "external", Mode: "external", LeaseUntil: "2999-01-01T00:00:00Z", Member: "fern", Caps: []string{room.CapInboxStream}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkRoleSession(tc.target, []room.Card{worker, tc.extra})
			if (err != nil) != tc.refuse || err != nil && !strings.Contains(err.Error(), "bashy chat -i --agent fern") {
				t.Fatalf("refuse %t, got %v", tc.refuse, err)
			}
		})
	}
	worker.HarnessPID = os.Getpid()
	worker.HarnessStart = "different process"
	if err := checkRoleSession("fern", []room.Card{worker, live}); err != nil {
		t.Fatalf("reused PID: %v", err)
	}
}
