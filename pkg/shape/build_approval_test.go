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
