package meet

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/handoff"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/room"
)

func TestOldAssistantIsAskedForItsNote(t *testing.T) {
	cards := todayFixture(t)
	*cards = []room.Card{
		{ID: "old-session", Nick: "Orchid", CtlSock: "a", Caps: []string{room.CapInboxDelivery}},
		{ID: "old-in-a-meeting", Nick: "Orchid", CtlSock: "c"},
		{ID: "old-oneshot", Nick: "Orchid"},
		{ID: "another", Nick: "Maple", CtlSock: "b", Caps: []string{room.CapInboxDelivery}},
	}
	steer := assistantSteer
	t.Cleanup(func() { assistantSteer = steer })
	asked := make(chan string, 3)
	assistantSteer = func(id, _, text string) (chat.SteerReceipt, error) {
		asked <- id + " " + text
		return chat.SteerReceipt{}, nil
	}
	roles := func(ids ...string) []string {
		if slices.Contains(ids, "Orchid") {
			return []string{"assistant"}
		}
		return nil
	}
	askAssistantForNote(roles, "Willow")
	select {
	case got := <-asked:
		if !strings.Contains(got, "Personal execution permission ends") || !strings.HasPrefix(got, "old-session ") || !strings.Contains(got, "Willow is now") || !strings.Contains(got, "bashy handoff --as role:assistant") {
			t.Fatal(got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the old assistant was not asked")
	}
	time.Sleep(50 * time.Millisecond)
	if len(asked) != 0 {
		t.Fatal("somebody else was asked too: ", <-asked)
	}
}

func TestNewAssistantReadsTheNote(t *testing.T) {
	todayFixture(t)
	now := time.Now()
	for id, r := range map[string]handoff.Record{
		"20260101T000000Z-00000001": {Role: "role:assistant", CreatedAt: now.Add(-8 * 24 * time.Hour), Continuity: "long over"},
		"20260101T000000Z-00000002": {Role: "role:assistant", CreatedAt: now.Add(-time.Hour), Continuity: "the plumber\ncalls at noon", NextAction: "ring back"},
		"20260101T000000Z-00000003": {Role: "role:steward", CreatedAt: now, Continuity: "not for this seat"},
		"20260101T000000Z-00000004": {Role: "role:assistant", CreatedAt: now, Continuity: "a late note of an earlier one", From: principal.Ref{Name: "maple"}},
	} {
		r.ID = id
		if r.From.Name == "" {
			r.From = principal.Ref{Name: "orchid"}
		}
		if _, err := handoff.Save(handoff.DefaultDir(), &r); err != nil {
			t.Fatal(err)
		}
	}
	dm, err := ensureRelayDM("assistant", "owner")
	if err != nil {
		t.Fatal(err)
	}
	prompt := nextAssistantPrompt(t, dm)
	for _, rule := range []string{"Check owner messages first", "Never carry permission between owners or profiles", "A delegate receives only the assigned task", "fresh independent agent", "due checkpoint", "replace or escalate", "explicit personal direction", "completion, cancellation or transfer", "A handover note grants no permission", "independent cross-vendor review"} {
		if !strings.Contains(prompt, rule) {
			t.Errorf("missing %s", rule)
		}
	}
	if !strings.Contains(prompt, "an assistant before you (orchid") || !strings.Contains(prompt, "a late note of an earlier one") || !strings.Contains(prompt, "the plumber calls at noon Next: ring back") || strings.Contains(prompt, "long over") || strings.Contains(prompt, "not for this seat") {
		t.Fatal(prompt)
	}
}
