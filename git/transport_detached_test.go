package git

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/storer"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/plumbing/transport/client"
)

// git-clone(1) checks out the source's active HEAD. A detached HEAD is
// advertised as an object ID, not a symref (pack-protocol / protocol-capabilities).
// Compare with host Git as well as asserting the commit and HEAD type explicitly.
func TestCloneLocalDetachedHEAD(t *testing.T) {
	needHostGit(t)
	for _, state := range []string{"ancestor", "unreferenced", "no-branches", "branch"} {
		t.Run(state, func(t *testing.T) {
			src := t.TempDir()
			hostGit(t, src, "init", "-b", "main")
			write(t, src, "file", "first\n")
			hostGit(t, src, "add", ".")
			hostGit(t, src, "commit", "-m", "first")
			write(t, src, "file", "second\n")
			hostGit(t, src, "commit", "-am", "second")
			if state != "branch" {
				hostGit(t, src, "checkout", "--detach", "HEAD~1")
			}
			if state == "unreferenced" || state == "no-branches" {
				write(t, src, "file", "detached\n")
				hostGit(t, src, "commit", "-am", "detached-only")
			}
			if state == "no-branches" {
				hostGit(t, src, "branch", "-D", "main")
			}
			want := strings.TrimSpace(hostGit(t, src, "rev-parse", "HEAD"))
			oracle := filepath.Join(t.TempDir(), "oracle")
			hostGit(t, src, "clone", "--quiet", src, oracle)
			wantHEAD := readFile(t, oracle, ".git/HEAD")

			ep, err := transport.NewEndpoint(src)
			if err != nil {
				t.Fatal(err)
			}
			session, err := client.Protocols["file"].NewUploadPackSession(ep, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			for _, withContext := range []bool{false, true} {
				adv, err := session.AdvertisedReferences()
				if withContext {
					adv, err = session.AdvertisedReferencesContext(context.Background())
				}
				if err != nil {
					t.Fatal(err)
				}
				refs, err := adv.AllReferences()
				if err != nil {
					t.Fatal(err)
				}
				head, err := storer.ResolveReference(refs, plumbing.HEAD)
				if err != nil {
					t.Fatalf("advertised HEAD: %v", err)
				}
				if head.Hash().String() != want {
					t.Fatalf("advertised HEAD = %s, want %s", head.Hash(), want)
				}
			}
			for _, api := range []string{"typed", "exec"} {
				t.Run(api, func(t *testing.T) {
					dst := filepath.Join(t.TempDir(), "clone")
					if api == "typed" {
						if _, err := Clone(CloneOptions{URL: src, Path: dst}); err != nil {
							t.Fatal(err)
						}
					} else {
						result, err := Exec(context.Background(), src, []string{"clone", src, dst})
						if err != nil {
							t.Fatal(err)
						}
						if result.ExitCode != 0 {
							t.Fatalf("clone: %+v", result)
						}
					}
					repo, err := gogit.PlainOpen(dst)
					if err != nil {
						t.Fatal(err)
					}
					head, err := repo.Head()
					if err != nil {
						t.Fatal(err)
					}
					if head.Hash().String() != want {
						t.Errorf("HEAD = %s, want %s", head.Hash(), want)
					}
					if got := readFile(t, dst, ".git/HEAD"); got != wantHEAD {
						t.Errorf("HEAD = %q, host Git = %q", got, wantHEAD)
					}
					if got := readFile(t, dst, "file"); got != readFile(t, oracle, "file") {
						t.Errorf("checkout = %q, differs from host Git", got)
					}
					if got := hostGit(t, dst, "config", "--get-all", "remote.origin.fetch"); got != "+refs/heads/*:refs/remotes/origin/*\n" {
						t.Errorf("saved fetch refspec = %q", got)
					}
					hostGit(t, dst, "diff", "--exit-code", "HEAD", "--")
				})
			}
		})
	}
}
