package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/policy/coord"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/throttle"
)

var quotaNow = time.Now
var quotaLauncher = proveCaller

func quotaAlternative(cat *fleet.Catalog, spent string, band int, now time.Time) string {
	agents, err := cat.Agents()
	if err != nil {
		return ""
	}
	for _, a := range agents {
		if a.Name == spent {
			continue
		}
		_, _, model, err := cat.Binding(a.Name)
		if err != nil || model.Band < band {
			continue
		}
		if _, paused := throttle.Status(room.Dir(), a.Name, now); !paused {
			return a.Name
		}
	}
	return ""
}

func quotaAdmission(name string, opt Options) error {
	if opt.AllowPremium || opt.ExecArgv != nil {
		return nil
	}
	now := quotaNow()
	p, paused := throttle.Status(room.Dir(), name, now)
	if !paused {
		return nil
	}
	cat := opt.Catalog
	if cat == nil {
		cat = newCatalog()
	}
	band := 0
	if _, _, model, err := cat.Binding(name); err == nil {
		band = model.Band
	}
	alt := quotaAlternative(cat, name, band, now)
	hint := "no same-or-higher-level agent is currently unpaused"
	if alt != "" {
		hint = "next: bashy chat --agent " + alt
	}
	return fmt.Errorf("chat: %s quota exhausted until %s; %s; use --allow-premium to try anyway", name, p.Until.In(time.Local).Format(time.RFC1123), hint)
}

func quotaFinish(card room.Card, recipient, output string, code int) (bool, error) {
	// A child-scoped claim whose process ended belongs to the completed turn.
	// A claim with no process is only reclaimed when its story matches this task.
	members, _ := room.Members()
	storyShared := false
	for _, other := range members {
		if other.ID != card.ID && other.Member == card.Member && other.Todo == card.Todo {
			storyShared = true
			break
		}
	}
	_, claimErr := coord.ReclaimClaims(coord.DefaultDir(), func(c *coord.Claim) (string, bool) {
		if c.Holder.Name != card.Member {
			return "", false
		}
		if card.Todo != "" && !storyShared &&
			(c.Story == card.Todo || strings.HasSuffix(c.Story, "/"+card.Todo)) {
			return "one-shot ended", true
		}
		if c.PID != 0 {
			return "one-shot ended", !room.PidAlive(c.PID)
		}
		return "", false
	})
	until, exhausted := throttle.TerminalQuota(output, code, quotaNow())
	if !exhausted {
		return false, claimErr
	}
	if err := throttle.Record(room.Dir(), card.Member, throttle.Pause{Until: until, Cause: "quota-exhausted"}); err != nil {
		return true, err
	}
	if recipient == "" {
		return true, claimErr
	}
	noticeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := bus.PostMessageOnce(noticeCtx, "quota-oneshot-"+card.ID, bus.Post{
		From: card.Member, To: recipient, Topic: "quota",
		Body: fmt.Sprintf("%s is out of quota until %s. Unfinished task: %s", card.Member, until.In(time.Local).Format(time.RFC1123), card.Task),
	})
	return true, errors.Join(claimErr, err)
}
