package shape

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
	"github.com/qiangli/yoke/pkg/social"
	"github.com/qiangli/yoke/pkg/social/profilepage"
	"github.com/qiangli/yoke/pkg/src"
)

type profileDelegate func(context.Context, DelegateRequest) (DelegateResult, error)

func (f profileDelegate) Delegate(ctx context.Context, r DelegateRequest) (DelegateResult, error) {
	return f(ctx, r)
}

type gatedProfileDoor struct {
	*social.Client
	refuse error
}

func (d *gatedProfileDoor) PublishVariant(ctx context.Context, t social.VariantTransition) error {
	if d.refuse != nil {
		return d.refuse
	}
	return d.Client.PublishVariant(ctx, t)
}

func profilePageFixture(t *testing.T, home, circle string, door *gatedProfileDoor) Service {
	t.Helper()
	app := "profile-" + circle
	dir := filepath.Join(home, "src", "local", app)
	r, err := gogit.PlainInitWithOptions(dir, &gogit.PlainInitOptions{InitOptions: gogit.InitOptions{
		DefaultBranch: plumbing.NewBranchReferenceName("pristine"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, profilepage.LayoutFile), []byte("spacing: comfortable\n"), 0600); err != nil {
		t.Fatal(err)
	}
	w, err := r.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Add(profilepage.LayoutFile); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Commit("profile page template", &gogit.CommitOptions{Author: &object.Signature{
		Name: "Fixture", Email: "fixture@example.invalid", When: time.Now(),
	}}); err != nil {
		t.Fatal(err)
	}
	return Service{
		App: App{Name: app, SourceDir: dir, Shaping: &fleet.AppShaping{
			ProfilePage: &fleet.ProfilePageBinding{ProfileID: "business", Circle: circle, Owner: "owner"},
		}},
		Options: Options{Home: home, ProfileDoor: func() (ProfileDoor, string, error) { return door, "paired-host", nil }},
	}
}

func TestProfilePageWishApproveUndo(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	fake := cloudboxfake.New(t)
	ownerToken := fake.AddOwner("owner@example.invalid")
	cards := map[string]social.Card{
		"repair-retail": {DisplayName: "Retail sentinel", Emails: []string{"retail@example.invalid"}},
		"nordic-region": {DisplayName: "Nordic sentinel", Phones: []string{"+1-555-0101"}},
		"home-repair":   {DisplayName: "Home sentinel", Links: []string{"https://example.invalid/help"}},
	}
	fake.SeedProfile("owner@example.invalid", social.Profile{ID: "business", Visibility: "members", Cards: cards})
	door := &gatedProfileDoor{Client: &social.Client{BaseURL: fake.URL(), Token: ownerToken}}
	const refusedToken = "synthetic-write-grant-reflected-by-door"
	caller := Caller{Principal: "owner", Actor: "owner"}
	fixtures := []struct{ circle, section, wish string }{
		{"repair-retail", "contact", "Retail inquiries"},
		{"nordic-region", "contact", "Regional contacts"},
		{"home-repair", "links", "Get repair help"},
	}
	for _, f := range fixtures {
		s := profilePageFixture(t, home, f.circle, door)
		layout := "headings:\n  " + f.section + ": " + f.wish + "\n"
		s.Options.Delegate = profileDelegate(func(_ context.Context, r DelegateRequest) (DelegateResult, error) {
			for key, selected := range cards {
				if strings.Contains(r.Task, selected.DisplayName) != (key == f.circle) ||
					strings.Contains(r.Task, ownerToken) || strings.Contains(r.Task, refusedToken) {
					t.Fatal("delegate received data outside the bound card")
				}
			}
			return DelegateResult{}, os.WriteFile(filepath.Join(r.Dir, profilepage.LayoutFile), []byte(layout), 0600)
		})
		wish := Wish{Request: f.wish}
		c, err := s.Wish(ctx, caller, wish)
		if err != nil || c.Status != Ready {
			t.Fatalf("wish %s: %s %v", f.circle, c.Status, err)
		}
		if _, err := s.ProfilePreview(ctx, Caller{Principal: "member"}, c.ID); !errors.Is(err, ErrUnauthorized) {
			t.Fatal("member accessed the owner-only candidate")
		}
		c, err = s.Verify(ctx, caller, c.ID)
		if err != nil || c.Verdict == nil || !c.Verdict.Pass {
			t.Fatalf("verify %s: %+v %v", f.circle, c.Verdict, err)
		}
		preview, err := s.ProfilePreview(ctx, caller, c.ID)
		if err != nil || !bytes.Contains(preview, []byte(f.wish)) || c.Verdict.Artifact != profilepage.Digest(preview) {
			t.Fatalf("preview %s: %v", f.circle, err)
		}
		door.refuse = errors.New(refusedToken)
		c, err = s.Approve(ctx, caller, c.ID)
		if err != nil || c.Status != Approved || c.Publication == nil || c.Publication.Status != "pending" {
			t.Fatalf("pending %s: %+v %v", f.circle, c.Publication, err)
		}
		output, _ := json.Marshal(c)
		if bytes.Contains(output, []byte(refusedToken)) || bytes.Contains(output, []byte(ownerToken)) {
			t.Fatal("approval output exposed a credential")
		}
		owner, err := door.GetSelf(ctx)
		if err != nil || owner.Variants[f.circle].Current.Revision != "" {
			t.Fatal("pending publication moved the live reference")
		}
		door.refuse = nil
		c, err = s.Approve(ctx, caller, c.ID)
		if err != nil || c.Publication == nil || c.Publication.Reference == nil {
			t.Fatalf("publication %s: %+v %v", f.circle, c.Publication, err)
		}
		ref := *c.Publication.Reference
		live, err := s.ProfileObject(ref)
		if err != nil || !bytes.Equal(live, preview) {
			t.Fatalf("live bytes differ from preview for %s: %v", f.circle, err)
		}
		if f.circle == fixtures[0].circle {
			layout = "headings:\n  contact: Send a retail inquiry\n"
			next, err := s.Wish(ctx, caller, Wish{Request: "Use a direct heading"})
			if err != nil {
				t.Fatal(err)
			}
			next, err = s.Approve(ctx, caller, next.ID)
			if err != nil || next.Publication == nil || next.Publication.Reference == nil || *next.Publication.Reference == ref {
				t.Fatalf("second approval: %+v %v", next.Publication, err)
			}
			undo, err := s.UndoProfilePage(ctx, caller)
			if err != nil || undo.Reference == nil || *undo.Reference != ref {
				t.Fatalf("undo predecessor: %+v %v", undo, err)
			}
			// After the first undo the template is no longer last known good.
			if _, err := s.UndoProfilePage(ctx, caller); err == nil || !strings.Contains(err.Error(), "checkpoint") {
				t.Fatalf("undo to unreleased template: %v", err)
			}
			if _, err := src.Release(home, s.App.Name, "pristine", s.Owner(), src.ReleaseOptions{}); err != nil {
				t.Fatal(err)
			}
			undo, err = s.UndoProfilePage(ctx, caller)
			if err != nil || undo.Status != "published" || undo.Reference != nil {
				t.Fatalf("undo first publication: %+v %v", undo, err)
			}
		}
	}
	if err := filepath.WalkDir(home, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || (!strings.HasSuffix(path, ".json") && !strings.HasSuffix(path, ".jsonl")) {
			return err
		}
		data, err := os.ReadFile(path)
		if bytes.Contains(data, []byte(ownerToken)) || bytes.Contains(data, []byte(refusedToken)) {
			t.Fatalf("credential reached a local record")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestProfilePageVerifyRefusesCandidateFixtures(t *testing.T) {
	ctx := context.Background()
	fake := cloudboxfake.New(t)
	ownerToken := fake.AddOwner("owner@example.invalid")
	door := &gatedProfileDoor{Client: &social.Client{BaseURL: fake.URL(), Token: ownerToken}}
	s := profilePageFixture(t, t.TempDir(), "retail", door)
	caller := Caller{Principal: "owner"}
	for _, c := range []struct{ name, edit, path, link string }{
		{"over-cap", strings.Repeat("x", profilepage.MaxMarkup+1), profilepage.LayoutFile, ""},
		{"invalid utf-8", "spacing: \xff", profilepage.LayoutFile, ""},
		{"script", "<script></script>", "index.html", ""},
		{"event", "<p onmouseover='alert(1)'>Hi</p>", "index.html", ""},
		{"javascript URL", "<a href='javascript:alert(1)'>Hi</a>", "index.html", ""},
		{"external load", "<img src='https://example.invalid'>", "index.html", ""},
		{"changed identity", "<header>other identity</header>", "index.html", ""},
		{"invalid card", "spacing: compact", profilepage.LayoutFile, "javascript:alert(1)"},
		{"invalid heading", "headings: {contact: ''}", profilepage.LayoutFile, ""},
		{"low contrast", "css: 'color: white; background: white'", profilepage.LayoutFile, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake.SeedProfile("owner@example.invalid", social.Profile{ID: "business", Visibility: "members",
				Cards: map[string]social.Card{"retail": {DisplayName: "Retail", Links: []string{c.link}}},
			})
			s.Options.Delegate = profileDelegate(func(_ context.Context, r DelegateRequest) (DelegateResult, error) {
				return DelegateResult{}, os.WriteFile(filepath.Join(r.Dir, c.path), []byte(c.edit), 0600)
			})
			cand, err := s.Wish(ctx, caller, Wish{Request: c.name})
			if err != nil {
				t.Fatal(err)
			}
			cand, err = s.Verify(ctx, caller, cand.ID)
			if !errors.Is(err, ErrVerification) || cand.Verdict == nil || cand.Verdict.Pass {
				t.Fatalf("verify accepted: %+v %v", cand.Verdict, err)
			}
			if _, err := s.Approve(ctx, caller, cand.ID); !errors.Is(err, ErrVerification) {
				t.Fatalf("approve accepted: %v", err)
			}
		})
	}
}
