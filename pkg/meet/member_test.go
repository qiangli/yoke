package meet

import (
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
	"testing"
)

func TestMemberKeepsMailAndSeat(t *testing.T) {
	st := newRoom(t)
	cat := fleet.New()
	for _, name := range []string{"first-member", "second-member"} {
		if err := cat.SaveAgent(fleet.Agent{Name: name, Tool: "codex", Model: "small"}); err != nil {
			t.Fatal(err)
		}
	}
	st.Participants = []string{"first-member", "second-member"}
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	if _, err := PostAs(st.ID, st.Human, "first-member", "earlier"); err != nil {
		t.Fatal(err)
	}
	if err := MarkSeen(st.ID, "first-member"); err != nil {
		t.Fatal(err)
	}
	if _, err := PostAs(st.ID, st.Human, "first-member", "pending"); err != nil {
		t.Fatal(err)
	}
	if err := cat.RenameAgent(t.Context(), "first-member", "renamed-member"); err != nil {
		t.Fatal(err)
	}
	directed, _, _, err := Unread(st.ID, "renamed-member", 0)
	if err != nil || len(directed) != 1 || directed[0].Text != "pending" {
		t.Fatalf("%+v %v", directed, err)
	}
	if _, err := PostAs(st.ID, st.Human, "renamed-member", "later"); err != nil {
		t.Fatal(err)
	}
	mail := bus.Post{To: "first-member"}
	if !mail.Directed("renamed-member") || mail.Directed("second-member") || !bus.ClaimMatchesReader("first-member", "renamed-member") {
		t.Fatal("mail or claim did not follow member")
	}
}
