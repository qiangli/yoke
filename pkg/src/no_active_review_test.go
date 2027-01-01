package src_test
import("errors";"testing";gogit "github.com/go-git/go-git/v5";"github.com/go-git/go-git/v5/plumbing";"github.com/qiangli/yoke/pkg/src";"github.com/qiangli/yoke/pkg/shape/state")
func TestReviewRestoreAbsentActiveStillRequiresAcceptance(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	dir, _ := setupOfferingFixture(t, home)
	s525a8WriteFile(t, dir, "public/index.html", "<h1>Plants</h1>")
	base := s525a8Commit(t, dir, "baseline")
	r, err := gogit.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Storer.SetReference(plumbing.NewHashReference("refs/heads/pristine", plumbing.NewHash(base))); err != nil {
		t.Fatal(err)
	}
	s525a8WriteFile(t, dir, "schema.prisma", "model Plant { id Int @id }")
	rev := s525a8Commit(t, dir, "schema")
	if _, err := src.Release(home, s525a8App, rev, s525a8Bob, src.ReleaseOptions{}); err != nil {
		t.Fatal(err)
	}
	broken := errors.New("switch failed")
	_, err = src.Activate(home, s525a8App, rev, s525a8Bob, src.ActivateOptions{
		Gate:          s525a8Gate(),
		Accepted:      &state.DatabaseAcceptance{Rev: rev, Files: []string{"schema.prisma"}},
		PreSwitchHook: func() error { return broken },
	})
	if !errors.Is(err, broken) {
		t.Fatalf("expected the interrupted activation, got %v", err)
	}
	line := plumbing.ReferenceName(src.VersionLineRef(s525a8Bob))
	before, err := r.Reference(line, true)
	if err != nil {
		t.Fatal(err)
	}
	store, err := state.OpenAt(home, s525a8App, s525a8Bob)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Read()
	if err != nil || st.ActiveRevision != "" { t.Fatalf("expected absent active: %+v %v",st,err) }
	_, err = src.Restore(home, s525a8App, rev, s525a8Bob, src.RestoreOptions{Gate: s525a8Gate()})
	afterState, readErr := store.Read()
	t.Logf("restore error=%v active_is_target=%v state_read_error=%v",err,afterState.ActiveRevision==rev,readErr)
	if !errors.Is(err, state.ErrDatabaseAcceptanceRequired) {
		t.Fatalf("expected database refusal, got %v", err)
	}
	after, err := r.Reference(line, true)
	if err != nil {
		t.Fatal(err)
	}
	if after.Hash() != before.Hash() {
		t.Fatalf("refused restore moved the version line from %s to %s", before.Hash(), after.Hash())
	}
	if st, _ = store.Read(); st.ActiveRevision != "" {
		t.Fatalf("active version changed to %s", st.ActiveRevision)
	}
}

