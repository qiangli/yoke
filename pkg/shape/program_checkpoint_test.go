package shape

import (
	"context"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/src"
)

func TestHostRestoreCheckpoint(t *testing.T) {
	s, c, input := programFixture(t)
	ctx := context.Background()
	candidate, err := s.Import(ctx, c, Wish{Request: "native greeting"}, input)
	if err != nil {
		t.Fatal(err)
	}
	approved, err := s.Approve(ctx, c, candidate.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.HostRestore(ctx, c, approved.Rev); err == nil || !strings.Contains(err.Error(), "checkpoint") {
		t.Fatalf("unreleased host target: %v", err)
	}
	rel, err := src.Release(s.Options.Home, s.App.Name, s.App.ReleaseRevision, HostPrincipal, src.ReleaseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.HostRestore(ctx, c, rel.Version)
	if err != nil || got.SourceRevision != s.App.ReleaseRevision || got.Slot.Active.Digest != got.Slot.Release.Digest {
		t.Fatalf("host checkpoint: %+v %v", got, err)
	}
}
