package shape

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	shapeverify "github.com/qiangli/yoke/pkg/shape/verify"
)

// recordingVerifier answers as ProductionVerifier does about an added build.
type recordingVerifier struct{ calls int }

func (v *recordingVerifier) Verify(_ context.Context, req VerifyRequest) (Verdict, error) {
	v.calls++
	added, err := shapeverify.AddedBuild(req.CandidateDir, req.BaseRev, req.CandidateRev)
	return Verdict{Pass: true, Evidence: "test-evidence", BuildAdded: added}, err
}

// Approve is not offered for a first build script until a record names the
// command, and then the command stands beside it.
func TestApproveShowsAddedBuildCommand(t *testing.T) {
	s, c, from, _, a := testService(t)
	v := &recordingVerifier{}
	s.Options.Verifier = v
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(from, "package.json"), []byte(`{"scripts":{"build":"make site"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	candidate, err := s.Import(ctx, c, Wish{Request: "add a build"}, from)
	if err != nil {
		t.Fatal(err)
	}
	const line = "This change adds a build command: make site"

	got, err := s.Show(ctx, c, candidate.ID)
	if err != nil || got.BuildLine != "" || !strings.Contains(got.ApproveBlocked, "no verification record") {
		t.Fatalf("unverified: %+v %v", got, err)
	}
	if note := s.buildNote(got); !strings.Contains(note, "no verification record") {
		t.Fatalf("notice: %q", note)
	}
	got, err = s.Approve(ctx, c, candidate.ID)
	if err == nil || !strings.Contains(err.Error(), "bashy shape verify hello "+candidate.ID) || v.calls != 0 || a.calls != 0 || got.Status != Ready {
		t.Fatalf("approved unseen: %+v %v verify=%d activate=%d", got, err, v.calls, a.calls)
	}

	got, err = s.Verify(ctx, c, candidate.ID)
	if err != nil || got.BuildLine != line || got.ApproveBlocked != "" {
		t.Fatalf("verified: %+v %v", got, err)
	}
	if note := s.buildNote(got); note != " "+line {
		t.Fatalf("notice: %q", note)
	}
	status, err := s.Status(ctx, c)
	if err != nil || len(status.Candidates) != 1 || status.Candidates[0].BuildLine != line {
		t.Fatalf("status: %+v %v", status, err)
	}
	got, err = s.Approve(ctx, c, candidate.ID)
	if err != nil || got.Status != Approved || got.BuildLine != line || a.calls != 1 {
		t.Fatalf("approve: %+v %v", got, err)
	}
}

// At auto a first build script waits for a person, whether autonomy verifies
// the candidate or it was verified before; other changes still go through.
func TestAutoFirstBuildCommandWaitsForPerson(t *testing.T) {
	const line = "This change adds a build command: make site"
	ctx := context.Background()
	owner := Caller{Principal: "alice", Tier: "owner"}
	for name, earlier := range map[string]bool{"fresh": false, "verified earlier": true} {
		t.Run(name, func(t *testing.T) {
			f := newAutoFixture(t, "", "read")
			v := &recordingVerifier{}
			f.s.Options.Verifier = v
			if err := os.WriteFile(filepath.Join(f.from, "package.json"), []byte(`{"scripts":{"build":"make site"}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			c, err := f.s.Import(ctx, f.caller, Wish{Request: "add a build"}, f.from)
			if err != nil {
				t.Fatal(err)
			}
			if earlier {
				if c, err = f.s.Verify(ctx, f.caller, c.ID); err != nil || c.Status != Verified {
					t.Fatalf("verify: %+v %v", c, err)
				}
			}
			if err = f.s.SetLevel(owner, "", LevelAuto); err != nil {
				t.Fatal(err)
			}
			out, err := f.s.AutoDecide(ctx, c)
			if err != nil || out.Action != "waiting" || out.Candidate.Status != Verified || f.a.calls != 0 {
				t.Fatalf("%+v %v activate=%d", out, err, f.a.calls)
			}
			if !strings.Contains(out.Text, line) || len(f.notices) != 1 || f.notices[0].Kind != "approval" || !strings.Contains(f.notices[0].Text, line) {
				t.Fatalf("text %q notices %+v", out.Text, f.notices)
			}
			// Verifying again goes through the policy again and still waits.
			got, err := f.s.Verify(ctx, f.caller, c.ID)
			if err != nil || got.Status != Verified || got.BuildLine != line || f.a.calls != 0 || len(f.notices) != 1 {
				t.Fatalf("verify: %+v %v activate=%d", got, err, f.a.calls)
			}
			got, err = f.s.Approve(ctx, f.caller, c.ID)
			if err != nil || got.Status != Approved || f.a.calls != 1 {
				t.Fatalf("approve: %+v %v activate=%d", got, err, f.a.calls)
			}
		})
	}
	t.Run("no build script", func(t *testing.T) {
		f := newAutoFixture(t, LevelAuto, "read")
		f.s.Options.Verifier = &recordingVerifier{}
		c, err := f.s.Import(ctx, f.caller, Wish{Request: "fix greeting"}, f.from)
		if err != nil || c.Status != Approved || f.a.calls != 1 {
			t.Fatalf("%+v %v activate=%d", c, err, f.a.calls)
		}
	})
}
