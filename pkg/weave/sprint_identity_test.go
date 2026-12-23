package weave

import (
	"os/user"
	"strings"
	"testing"
)

// A-45: a sprint comment carries the same shared identity form as a
// board post, stamped from the calling session, and the sprint card
// renders it next to the author. Author remains the speaker.
func TestSprintCommentStampsIdentity(t *testing.T) {
	newAuthorshipSprint(t, "agent-a")
	t.Setenv("BASHY_PRINCIPAL", "agent-b")
	if out, code := runSprint(t, "comment", "1", "-m", "identity stamp probe"); code != 0 {
		t.Fatal(out)
	}
	c := lastThreadEntry(t, 1)
	if c.Author != "agent-b" {
		t.Fatalf("comment author = %q, want the caller agent-b", c.Author)
	}
	if c.Identity == nil || c.Identity.String() == "" {
		t.Fatalf("comment carries no identity: %+v", c)
	}
	owner, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	// No launch record exists in this fixture, so the session identity
	// is the person at the keyboard and no agent — the shell case of the
	// one form.
	if want := "owner:" + owner.Username; c.Identity.String() != want {
		t.Fatalf("comment identity = %q, want %q", c.Identity.String(), want)
	}
	out, code := runSprint(t, "show", "1")
	if code != 0 {
		t.Fatal(out)
	}
	if !strings.Contains(out, "agent-b (note) [owner:"+owner.Username+"]:") {
		t.Fatalf("sprint show does not render the identity form:\n%s", out)
	}
}
