package weave

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

// clearCallerIdentity removes every environment name weaveConductorIdentity
// and sprintLeaseIdentity read, so a subtest speaks with no identity at all
// and cannot match the lease's recorded instance.
func clearCallerIdentity(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"BASHY_PRINCIPAL", "WEAVE_CONDUCTOR", "BASHY_AGENT_ID", "BASHY_AGENT", "WEAVE_AGENT",
		"BASHY_INSTANCE_UUID", "BASHY_INSTANCE", "BASHY_SESSION_CLAIM",
	} {
		t.Setenv(name, "")
	}
}

// newAuthorshipSprint creates one sprint seated to agent-a, returning the
// saved lease token's raw value so a subtest can act as the managed session.
func newAuthorshipSprint(t *testing.T, owner string) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_SPRINT_DIR", "")
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	t.Setenv("BASHY_SPRINT_LEASE_TOKEN", "")
	t.Setenv("BASHY_SPRINT_ENFORCE", "")
	seedAgent(t, owner)
	t.Setenv("BASHY_PRINCIPAL", owner)
	if out, code := runSprint(t, "add", "thread authorship fixture"); code != 0 {
		t.Fatal(out)
	}
	out, code := runSprint(t, "take", "1", "--owner", owner)
	if code != 0 {
		t.Fatal(out)
	}
	s, err := sprintOwnerSnapshot(1)
	if err != nil {
		t.Fatal(err)
	}
	path, err := sprintLeaseTokenPath(s.ID, s.Lease.Holder)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(raw))
}

// lastThreadEntry returns the newest entry on the sprint's thread.
func lastThreadEntry(t *testing.T, id int64) weaveComment {
	t.Helper()
	s, err := sprintOwnerSnapshot(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Thread) == 0 {
		t.Fatal("no thread entries")
	}
	return s.Thread[len(s.Thread)-1]
}

// TestSprintCommentIsAuthoredByItsCaller covers A-59: a comment or review
// note written by a verb a caller runs is authored by the caller's identity,
// by the explicit --author when given, and by a name no seat holds when the
// caller has none — never by the sprint's owner or lease holder, whose
// mouth any session could otherwise put words in.
func TestSprintCommentIsAuthoredByItsCaller(t *testing.T) {
	t.Run("caller identity wins over owner and holder", func(t *testing.T) {
		newAuthorshipSprint(t, "agent-a")
		t.Setenv("BASHY_PRINCIPAL", "agent-b")
		if out, code := runSprint(t, "comment", "1", "-m", "spoken by the caller"); code != 0 {
			t.Fatal(out)
		}
		c := lastThreadEntry(t, 1)
		if c.Author != "agent-b" || c.Kind != "note" || c.Body != "spoken by the caller" {
			t.Fatalf("comment entry=%+v", c)
		}
	})
	t.Run("review note carries the same caller", func(t *testing.T) {
		newAuthorshipSprint(t, "agent-a")
		t.Setenv("BASHY_PRINCIPAL", "agent-b")
		if out, code := runSprint(t, "comment", "1", "--kind", "review", "-m", "review note"); code != 0 {
			t.Fatal(out)
		}
		c := lastThreadEntry(t, 1)
		if c.Author != "agent-b" || c.Kind != "review" {
			t.Fatalf("review entry=%+v", c)
		}
	})
	t.Run("no identity is never the owner or holder", func(t *testing.T) {
		newAuthorshipSprint(t, "agent-a")
		clearCallerIdentity(t)
		if out, code := runSprint(t, "comment", "1", "-m", "identity-less session"); code != 0 {
			t.Fatal(out)
		}
		c := lastThreadEntry(t, 1)
		if c.Author == "agent-a" || c.Author == "conductor" {
			t.Fatalf("identity-less caller recorded as a seat: %+v", c)
		}
		if c.Author != weaveStoryUnattributedSpeaker {
			t.Fatalf("identity-less caller recorded as %q, want %q", c.Author, weaveStoryUnattributedSpeaker)
		}
	})
	t.Run("explicit author flag still wins", func(t *testing.T) {
		newAuthorshipSprint(t, "agent-a")
		clearCallerIdentity(t)
		if out, code := runSprint(t, "comment", "1", "--author", "carol", "-m", "signed"); code != 0 {
			t.Fatal(out)
		}
		c := lastThreadEntry(t, 1)
		if c.Author != "carol" {
			t.Fatalf("author entry=%+v", c)
		}
	})
}

// TestSprintHolderAndSeatWriteAsThemselves covers A-60: a managed manager
// session (lease token in its environment) and a pool seat write as
// themselves, and lifecycle entries the holder itself makes keep the
// holder's name.
func TestSprintHolderAndSeatWriteAsThemselves(t *testing.T) {
	t.Run("managed manager session writes as itself", func(t *testing.T) {
		raw := newAuthorshipSprint(t, "agent-a")
		t.Setenv("BASHY_PRINCIPAL", "agent-a")
		t.Setenv("BASHY_SPRINT_LEASE_TOKEN", raw)
		if out, code := runSprint(t, "comment", "1", "-m", "the manager speaks"); code != 0 {
			t.Fatal(out)
		}
		if c := lastThreadEntry(t, 1); c.Author != "agent-a" {
			t.Fatalf("managed session entry=%+v", c)
		}
	})
	t.Run("token only, no identity, writes as the holder", func(t *testing.T) {
		raw := newAuthorshipSprint(t, "agent-a")
		clearCallerIdentity(t)
		t.Setenv("BASHY_SPRINT_LEASE_TOKEN", raw)
		if out, code := runSprint(t, "comment", "1", "-m", "token-only manager"); code != 0 {
			t.Fatal(out)
		}
		if c := lastThreadEntry(t, 1); c.Author != "agent-a" {
			t.Fatalf("token-only managed session entry=%+v", c)
		}
	})
	t.Run("pool seat writes as its seat", func(t *testing.T) {
		newAuthorshipSprint(t, "pool-abc123")
		t.Setenv("BASHY_PRINCIPAL", "pool-abc123")
		if out, code := runSprint(t, "comment", "1", "-m", "pool seat note"); code != 0 {
			t.Fatal(out)
		}
		if c := lastThreadEntry(t, 1); c.Author != "pool-abc123" {
			t.Fatalf("pool seat entry=%+v", c)
		}
	})
	t.Run("lifecycle entry keeps the holder's name", func(t *testing.T) {
		newAuthorshipSprint(t, "agent-a")
		t.Setenv("BASHY_PRINCIPAL", "agent-a")
		if out, code := runSprint(t, "move", "1", "backlog"); code != 0 {
			t.Fatal(out)
		}
		var found bool
		s, err := sprintOwnerSnapshot(1)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range s.Thread {
			if strings.HasPrefix(c.Body, "moved ") {
				found = true
				if c.Author != "agent-a" {
					t.Fatalf("lifecycle entry=%+v", c)
				}
			}
		}
		if !found {
			t.Fatalf("no moved entry: %+v", s.Thread)
		}
	})
}

// TestSprintHolderIdentityStillAuthorizesAcceptAndEnd covers A-61: with the
// holder's agent identity in the environment the saved lease token is read
// and accept and end are authorized, and a different identity still records
// the bypass instead.
func TestSprintHolderIdentityStillAuthorizesAcceptAndEnd(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_SPRINT_DIR", "")
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	t.Setenv("BASHY_SPRINT_LEASE_TOKEN", "")
	t.Setenv("BASHY_SPRINT_ENFORCE", "")
	raw, hash, err := mintSprintLeaseToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := saveSprintLeaseToken(7, "agent-a", raw); err != nil {
		t.Fatal(err)
	}
	s := &weaveStory{ID: 7, Lease: &weaveStoryLease{Holder: "agent-a", At: time.Now(), TokenHash: hash}}
	t.Setenv("BASHY_PRINCIPAL", "agent-a")
	for _, verb := range []string{"accept", "end"} {
		cmd := &cobra.Command{}
		if err := authorizeSprintLeaseToken(cmd, s, verb); err != nil {
			t.Fatalf("%s: %v", verb, err)
		}
		if len(s.Thread) != 0 {
			t.Fatalf("%s recorded an audit of its own holder: %+v", verb, s.Thread)
		}
	}
	t.Setenv("BASHY_PRINCIPAL", "agent-b")
	cmd := &cobra.Command{}
	var stderr bytes.Buffer
	cmd.SetErr(&stderr)
	if err := authorizeSprintLeaseToken(cmd, s, "end"); err != nil {
		t.Fatal(err)
	}
	if len(s.Thread) != 1 || s.Thread[0].Kind != "bypass" {
		t.Fatalf("bypass audit=%+v", s.Thread)
	}
}

// TestSprintBypassNoticeNamesCauseAndFix covers A-62: the bypass notice
// names the cause and the command that fixes it, in every enforcement mode.
func TestSprintBypassNoticeNamesCauseAndFix(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_SPRINT_DIR", "")
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	t.Setenv("BASHY_PRINCIPAL", "agent-b")
	for _, mode := range []string{"", "should", "must"} {
		label := "default"
		if mode != "" {
			label = mode
		}
		t.Run("mode "+label, func(t *testing.T) {
			t.Setenv("BASHY_SPRINT_ENFORCE", mode)
			t.Setenv("BASHY_SPRINT_LEASE_TOKEN", "")
			s := &weaveStory{ID: 9, Lease: &weaveStoryLease{Holder: "agent-a", At: time.Now(), TokenHash: sprintLeaseTokenHash("secret")}}
			cmd := &cobra.Command{}
			var stderr bytes.Buffer
			cmd.SetErr(&stderr)
			err := authorizeSprintLeaseToken(cmd, s, "handoff")
			notice := stderr.String()
			if err != nil {
				notice += err.Error()
			}
			if strings.EqualFold(strings.TrimSpace(mode), "must") {
				if err == nil {
					t.Fatal("must mode did not refuse")
				}
			} else {
				if err != nil {
					t.Fatalf("soft mode refused: %v", err)
				}
				if len(s.Thread) != 1 || s.Thread[0].Kind != "bypass" {
					t.Fatalf("bypass audit=%+v", s.Thread)
				}
			}
			for _, want := range []string{
				"detected bypass: handoff without the lease token for sprint 9",
				"cause:",
				"agent-a",
				"fix:",
				sprintLeaseTokenEnv,
				"--override --reason",
			} {
				if !strings.Contains(notice, want) {
					t.Fatalf("notice misses %q: %s", want, notice)
				}
			}
		})
	}
}
