package meet

import (
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/social"
)

func TestMeetContactRecipientRefusals(t *testing.T) {
	meetInstances(t)
	st := boardWith(t, "codex")
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_CLOUDBOX_URL", "https://contacts.example.invalid")
	t.Setenv("BASHY_FLEET_TOKEN", "fixture")
	cache, _, _, err := book.Connection("", "")
	if err != nil {
		t.Fatal(err)
	}
	const email = "recipient@example.invalid"
	if _, err := cache.Update(func(b *book.Book) error {
		b.Cards["public-profile"] = social.View{
			ID: "public-profile", Card: social.Card{DisplayName: "Public Recipient", Emails: []string{email}},
		}
		b.FormerMembers = map[string]book.FormerMember{"past-profile": {Email: email}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	before := transcriptLen(t, st)
	for _, tc := range []struct{ target, reason, next string }{
		{"missing-profile", bus.ReasonUnresolved, "bashy contacts add -- missing-profile"},
		{"public-profile", bus.ReasonNotInCircle, "bashy member invite -- " + email},
		{"past-profile", bus.ReasonMembershipEnded, "bashy member invite -- " + email},
	} {
		t.Run(tc.target, func(t *testing.T) {
			cmd := newTellCmd()
			cmd.SetArgs([]string{"--as", "codex", "--to", "@" + tc.target, st.ID, "do not send"})
			if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "["+tc.reason+"]") ||
				!strings.Contains(err.Error(), tc.next) {
				t.Fatalf("got %v, want reason %q and action %q", err, tc.reason, tc.next)
			}
			if transcriptLen(t, st) != before {
				t.Fatal("invalid recipient wrote to the transcript")
			}
		})
	}
}
