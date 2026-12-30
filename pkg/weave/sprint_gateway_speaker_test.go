package weave

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/qiangli/yoke/pkg/bus"
)

func asGatewayCommand(t *testing.T, account, assistant string) {
	clearCallerIdentity(t)
	bus.SetGatewayRecord(account, assistant)
	t.Cleanup(func() { bus.SetGatewayRecord("", "") })
}

// What the signed-in owner does through run_tool is written on the sprint
// thread as that owner, through the assistant — never as the computer's
// login or as "unattributed" (card 840f8f3eab1c). The lease rules decide
// exactly as before: a name in the record is no right.
func TestSprintThreadNamesTheGatewaySpeaker(t *testing.T) {
	newAuthorshipSprint(t, "agent-a")
	asGatewayCommand(t, "owner@example.test", "Duet")

	if out, code := runSprint(t, "comment", "1", "--author", "someone-else", "-m", "spoken through the assistant"); code != 0 {
		t.Fatal(out)
	}
	c := lastThreadEntry(t, 1)
	if c.Author != "owner@example.test" || c.Identity == nil || c.Identity.String() != "gateway:Duet, started by person:owner@example.test" {
		t.Fatalf("comment entry=%+v identity=%v", c, c.Identity)
	}

	if by, err := resolveSprintDirectiveActor(nil, "other"); err != nil || by != "owner@example.test via Duet" {
		t.Fatal(by, err)
	}
	// A missing token still gets a diagnostic and a durable audit entry.
	for _, mode := range []string{"", "should", "must"} {
		t.Run("lease "+map[string]string{"": "default", "should": "should", "must": "must"}[mode], func(t *testing.T) {
			t.Setenv("BASHY_SPRINT_ENFORCE", mode)
			s := &weaveStory{ID: 9, Lease: &weaveStoryLease{Holder: "agent-a", At: time.Now(), TokenHash: sprintLeaseTokenHash("secret")}}
			cmd := &cobra.Command{}
			var stderr bytes.Buffer
			cmd.SetErr(&stderr)
			err := authorizeSprintLeaseToken(cmd, s, "move")
			if mode == "must" {
				if err == nil {
					t.Fatal("must mode did not refuse")
				}
				return
			}
			if err != nil || len(s.Thread) != 1 || s.Thread[0].Kind != "gateway" || !strings.Contains(s.Thread[0].Body, "without the lease token") || s.Thread[0].Author != "owner@example.test" {
				t.Fatalf("bypass audit=%+v err=%v", s.Thread, err)
			}
			if strings.Contains(stderr.String(), "bypass") || !strings.Contains(stderr.String(), "move without the lease token") {
				t.Fatalf("notice: %q", stderr.String())
			}
		})
	}

	// Even an exact match must not retrieve a saved token.
	t.Setenv("BASHY_SPRINT_ENFORCE", "must")
	raw, hash, err := mintSprintLeaseToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := saveSprintLeaseToken(10, "owner@example.test", raw); err != nil {
		t.Fatal(err)
	}
	held := &weaveStory{ID: 10, Lease: &weaveStoryLease{Holder: "owner@example.test", At: time.Now(), TokenHash: hash}}
	if requireSprintManager(held) == nil || sprintGradeManager(held) == nil {
		t.Fatal("record granted manager rights")
	}
	for _, verb := range []string{"move", "merge", "accept"} {
		if err := authorizeSprintLeaseToken(&cobra.Command{}, held, verb); err == nil {
			t.Fatal(verb)
		}
	}
	if len(held.Thread) != 0 {
		t.Fatal(held.Thread)
	}
}

// The lease and manager rules of take are untouched by the gateway name: a
// take through the gateway still needs --owner, --owner names the manager's
// seat (and the holder's lifecycle entries keep the holder's name, A-60),
// and the argument changes nothing about who is speaking.
func TestSprintTakeThroughGatewayKeepsManagerRules(t *testing.T) {
	newAuthorshipSprint(t, "agent-a")
	seedAgent(t, "agent-b")
	asGatewayCommand(t, "owner@example.test", "Duet")
	if who, ok := weaveConductorIdentity(""); ok || who != "" {
		t.Fatalf("identity=%q ok=%v", who, ok)
	}
	out, code := runSprint(t, "take", "1", "--force")
	if code == 0 || !strings.Contains(out, "--owner is required") {
		t.Fatalf("a take with no manager: %s", out)
	}
	if out, code := runSprint(t, "take", "1", "--owner", "agent-b", "--force"); code != 0 {
		t.Fatalf("take for agent-b: %s", out)
	}
	s := sprintOwnerSnapshotT(t, 1)
	if s.Lease == nil || s.Lease.Holder != "agent-b" {
		t.Fatalf("--owner did not seat its manager: %+v", s.Lease)
	}
	c := lastThreadEntry(t, 1)
	if c.Kind != "stage" || c.Identity == nil || c.Identity.String() != "gateway:Duet, started by person:owner@example.test" || c.Author != "agent-b" || !strings.Contains(c.Body, "renamed own conductor lease") {
		t.Fatalf("holder's lifecycle entry: %+v", c)
	}
	if who, ok := weaveConductorIdentity(""); ok || who != "" {
		t.Fatalf("--owner changed the speaker: %q", who)
	}
	if out, code := runSprint(t, "comment", "1", "-m", "still the owner"); code != 0 {
		t.Fatal(out)
	} else if c := lastThreadEntry(t, 1); c.Author != "owner@example.test" {
		t.Fatalf("comment after take: %+v", c)
	}
}

func sprintOwnerSnapshotT(t *testing.T, id int64) *weaveStory {
	t.Helper()
	s, err := sprintOwnerSnapshot(id)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSprintThreadNamesGatewayAssistantWithoutOwner(t *testing.T) {
	newAuthorshipSprint(t, "agent-a")
	clearCallerIdentity(t)
	bus.SetGatewayAssistant()
	t.Cleanup(func() { bus.SetGatewayRecord("", "") })

	if out, code := runSprint(t, "comment", "1", "--author", "owner@example.test", "-m", "spoken from windows assistant"); code != 0 {
		t.Fatal(out)
	}
	c := lastThreadEntry(t, 1)
	if c.Author != "assistant via gateway" || c.Identity == nil || c.Identity.String() != "gateway:unknown" {
		t.Fatalf("comment entry=%+v identity=%v", c, c.Identity)
	}
	if by, err := resolveSprintDirectiveActor(nil, "owner@example.test"); err != nil || by != "assistant via gateway" {
		t.Fatalf("directive actor=%q err=%v", by, err)
	}
	t.Setenv("BASHY_SPRINT_ENFORCE", "")
	s := &weaveStory{ID: 9, Lease: &weaveStoryLease{Holder: "agent-a", At: time.Now(), TokenHash: sprintLeaseTokenHash("secret")}}
	cmd := &cobra.Command{}
	cmd.SetErr(&bytes.Buffer{})
	if err := authorizeSprintLeaseToken(cmd, s, "move"); err != nil || len(s.Thread) != 1 || s.Thread[0].Author != "assistant via gateway" || s.Thread[0].Kind != "gateway" {
		t.Fatalf("lease audit=%+v err=%v", s.Thread, err)
	}
}
