package agentpool

import (
	"encoding/json"
	"github.com/qiangli/yoke/pkg/dispatch"
	"os"
	"path/filepath"
	"testing"
)

func TestTodayLegacyPool(t *testing.T) {
	p := Pool{Dir: t.TempDir()}
	s := Session{ID: "session", Agent: dispatch.Agent{Name: "member"}, Lease: "first", Request: &Request{Member: "member", Today: true}}
	if err := p.save(&Status{Sessions: []Session{s}}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(p.Dir, "state.json")
	var old struct {
		Sessions []struct {
			ID, Lease string
			Agent     dispatch.Agent
			Request   *struct{ Member string }
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(b, &old); err != nil {
		t.Fatal(err)
	}
	check := func(want int) {
		t.Helper()
		data, err := json.Marshal(old)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		_, sessions, err := p.Inventory()
		if err != nil {
			t.Fatal(err)
		}
		seats, err := TodaySessions(sessions)
		if err != nil || len(seats) != want {
			t.Fatal("Today seats", seats, err)
		}
	}
	check(1)
	old.Sessions[0].Lease = "another"
	check(0)
	old.Sessions[0].Lease = "first"
	old.Sessions[0].Agent.Name = "another"
	check(0)
}
