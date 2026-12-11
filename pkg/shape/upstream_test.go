package shape

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/shape/state"
)

func TestPullUpstream(t *testing.T) {
	for _, tc := range []struct {
		name, status              string
		edit, conflict, failCheck bool
	}{
		{name: "current", status: "current"},
		{name: "move", status: "moved"},
		{name: "reapply", status: "reapplied", edit: true},
		{name: "patch conflict", status: "refused", edit: true, conflict: true},
		{name: "failed check", status: "refused", edit: true, failCheck: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s, caller, _, _, activator := testStaleRedoService(t)
			t.Setenv("BASHY_HOME", s.Options.Home)
			config := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", config)
			if err := os.Mkdir(filepath.Join(config, "outpost"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(config, "outpost", "agent.json"), []byte(`{"oauth2_email":"member@example.test"}`), 0600); err != nil {
				t.Fatal(err)
			}
			caller.Email = "member@example.test"
			base := upstreamTestSnapshot("1", "owner base\n", "owner news 1\n")
			update := upstreamTestSnapshot("2", "owner base\n", "owner news 2\n")
			wantDataModeChange := ""
			if tc.name == "move" {
				update.Files = append(update.Files, SourceFile{
					Path: "shaped.json", Mode: "0100644", Content: []byte(`{"copy":{"data":"upstream"}}`),
				})
				wantDataModeChange = "own -> upstream"
			}
			if tc.conflict {
				update.Files[0].Content = []byte("owner conflict\n")
			}
			var published atomic.Pointer[SourceSnapshot]
			published.Store(&base)
			var pulls atomic.Int32
			server := mcp.NewServer(&mcp.Implementation{Name: "owner", Version: "1"}, nil)
			mcp.AddTool(server, &mcp.Tool{Name: "shape_pull"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, upstreamSiteOutput, error) {
				pulls.Add(1)
				return nil, upstreamSiteOutput{Result: *published.Load()}, nil
			})
			handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
				&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.URL.Path != "/app/owner-app/mcp" || req.Header.Get("X-Periscope-User") != caller.Email {
					t.Errorf("unexpected MCP request %s or member identity", req.URL.Path)
					http.Error(w, "member required", http.StatusForbidden)
					return
				}
				handler.ServeHTTP(w, req)
			}))
			defer upstream.Close()

			catalog := fleet.New(fleet.WithRoot(t.TempDir()))
			route := upstream.URL + "/app/owner-app"
			if err := catalog.SaveApp(fleet.App{Name: "copy", Type: fleet.AppTypeShaped, Source: route}); err != nil {
				t.Fatal(err)
			}
			app, ok := catalog.App("copy")
			if !ok {
				t.Fatal("copy registration missing")
			}
			s.App.Name, s.App.SourceDir, s.App.Upstream = app.Name, app.Source, app.Upstream
			repo, err := gogit.PlainOpen(app.Source)
			if err != nil {
				t.Fatal(err)
			}
			first := readVendorTip(t, repo)
			if tc.edit {
				work := t.TempDir()
				for name, content := range map[string]string{"member.txt": "member edit\n", "news.txt": "owner news 1\n"} {
					if err := os.WriteFile(filepath.Join(work, name), []byte(content), 0600); err != nil {
						t.Fatal(err)
					}
				}
				candidate, err := s.Import(ctx, caller, Wish{Request: "keep member edit"}, work)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.Approve(ctx, caller, candidate.ID); err != nil {
					t.Fatal(err)
				}
			}
			previous, err := s.active(caller.Principal)
			if err != nil {
				t.Fatal(err)
			}
			activations := activator.calls
			verified := 0
			fail := tc.failCheck
			s.Options.Verifier = upstreamTestVerifier(func(context.Context, VerifyRequest) (Verdict, error) {
				verified++
				if fail {
					return Verdict{Detail: "check storefront-smoke failed"}, nil
				}
				return Verdict{Pass: true}, nil
			})
			wantUpstream := base.Revision
			if tc.status != "current" {
				published.Store(&update)
				wantUpstream = update.Revision
			}

			got, err := s.PullUpstream(ctx, caller)
			if got.Status != tc.status || (err != nil) != (tc.status == "refused") ||
				got.PreviousRevision != previous || got.PreviousUpstream != base.Revision ||
				got.UpstreamRevision != wantUpstream || pulls.Load() != 2 {
				t.Fatalf("pull = %+v, %v (calls = %d)", got, err, pulls.Load())
			}
			if got.DataModeChange != wantDataModeChange {
				t.Fatalf("mode change = %q, want %q", got.DataModeChange, wantDataModeChange)
			}
			if wantDataModeChange != "" {
				log, err := state.ReadAutoLog(s.Options.Home)
				if err != nil {
					t.Fatal(err)
				}
				found := false
				for _, decision := range log {
					if decision.Event == "upstream" && decision.Result == "data_mode_change" && decision.Detail == wantDataModeChange {
						found = true
					}
				}
				if !found {
					t.Fatalf("decision log missing data mode change %q", wantDataModeChange)
				}
			}
			tip := readVendorTip(t, repo)
			if fleet.SnapshotRevision(tip) != wantUpstream {
				t.Fatalf("upstream commit = %v", tip)
			}
			active, err := s.active(caller.Principal)
			if err != nil || active != got.Revision {
				t.Fatalf("active = %q, %v, result = %+v", active, err, got)
			}
			if tc.status == "current" {
				if tip.Hash != first.Hash || active != previous || verified != 0 || activator.calls != activations {
					t.Fatal("current copy was modified or verified")
				}
				return
			}
			if len(tip.ParentHashes) != 1 || tip.ParentHashes[0] != first.Hash {
				t.Fatalf("upstream parents = %v, want %s", tip.ParentHashes, first.Hash)
			}
			if tc.status == "refused" {
				cause := "member.txt"
				wantChecks := 0
				if tc.failCheck {
					cause = "storefront-smoke"
					wantChecks = 1
				}
				if active != previous || verified != wantChecks || activator.calls != activations ||
					!strings.Contains(got.Cause, cause) || !strings.Contains(got.Fix, "bashy shape ") {
					t.Fatalf("refusal changed the copy or omitted recovery details: %+v", got)
				}
				again, againErr := s.PullUpstream(ctx, caller)
				if againErr == nil || again != got || verified != wantChecks || activator.calls != activations {
					t.Fatalf("same refused snapshot retried or lost its cause: %+v, %v", again, againErr)
				}
				// A later compatible owner update must apply against the last
				// integrated snapshot, even though the failed fetch is on upstream.
				repaired := upstreamTestSnapshot("3", "owner base\n", "owner news 3\n")
				published.Store(&repaired)
				fail = false
				got, err = s.PullUpstream(ctx, caller)
				if err != nil || got.Status != "reapplied" || got.PreviousUpstream != base.Revision {
					t.Fatalf("recovery pull = %+v, %v", got, err)
				}
				assertUpstreamFile(t, repo, got.Revision, "member.txt", "member edit\n")
				assertUpstreamFile(t, repo, got.Revision, "news.txt", "owner news 3\n")
				return
			}
			if active == previous || verified != 1 || activator.calls != activations+1 {
				t.Fatalf("activation did not pass exactly one verify: active = %s, verifications = %d, activations = %d", active, verified, activator.calls)
			}
			memberText := "owner base\n"
			if tc.edit {
				memberText = "member edit\n"
			}
			assertUpstreamFile(t, repo, got.Revision, "member.txt", memberText)
			assertUpstreamFile(t, repo, got.Revision, "news.txt", "owner news 2\n")
			assertUpstreamFile(t, repo, tip.Hash.String(), "member.txt", "owner base\n")
			if again, err := s.PullUpstream(ctx, caller); err != nil || again.Status != "current" || again.Revision != active || again.DataModeChange != "" || verified != 1 {
				t.Fatalf("repeat pull = %+v, %v", again, err)
			}
		})
	}
}

type upstreamTestVerifier func(context.Context, VerifyRequest) (Verdict, error)

func (v upstreamTestVerifier) Verify(ctx context.Context, req VerifyRequest) (Verdict, error) {
	return v(ctx, req)
}

func upstreamTestSnapshot(rev, member, news string) SourceSnapshot {
	return SourceSnapshot{Revision: strings.Repeat(rev, 40), Files: []SourceFile{
		{Path: "member.txt", Mode: "0100644", Content: []byte(member)},
		{Path: "news.txt", Mode: "0100644", Content: []byte(news)},
	}}
}

func readVendorTip(t *testing.T, repo *gogit.Repository) *object.Commit {
	t.Helper()
	ref, err := repo.Reference(fleet.ShapedUpstreamBranch, true)
	if err != nil {
		t.Fatal(err)
	}
	commit, err := repo.CommitObject(ref.Hash())
	if err != nil {
		t.Fatal(err)
	}
	return commit
}

func assertUpstreamFile(t *testing.T, repo *gogit.Repository, rev, name, want string) {
	t.Helper()
	commit, err := repo.CommitObject(plumbing.NewHash(rev))
	if err != nil {
		t.Fatal(err)
	}
	file, err := commit.File(name)
	if err != nil {
		t.Fatal(err)
	}
	got, err := file.Contents()
	if err != nil || got != want {
		t.Fatalf("%s at %s = %q, %v, want %q", name, rev, got, err, want)
	}
}

// upstreamSiteOutput mirrors the site adapter's shape output (bashy
// internal/agentos siteShapeOutput): an untyped result, so the declared
// output schema does not type the base64 file content as an array.
type upstreamSiteOutput struct {
	Result any `json:"result"`
}
