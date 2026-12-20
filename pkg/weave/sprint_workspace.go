package weave

// A MANAGER THAT DOES STORY WORK GETS ITS OWN CLONES (S936.1).
//
// A worker dispatched with `sprint assign` or `weave start` works in a full
// local clone. A manager handed a sprint starts wherever its seat starts —
// often a shared checkout other sprints build and test in — and half-done
// edits there are seen by everyone. `sprint workspace` gives the sprint one
// full clone per repository on demand, at the ORIGIN tip (not the shared
// checkout's possibly stale or dirty state), and prints the paths. Nothing is
// created at launch or dispatch; a manager that only dispatches needs none.
//
// Clones, not worktrees, for the reason given at the worker clone in
// weave_impl.go: a worktree shares objects and refs with the checkout.
//
// `sprint end` removes a clone only when it is provably redundant: clean, no
// stash, and every local commit on origin after a fresh fetch. Anything else —
// dirty, untracked, unpushed, or origin unreachable — is kept and named, never
// deleted, and never blocks the end.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/qiangli/coreutils/pkg/weavecli"
)

func sprintWorkspaceRootDir() (string, error) {
	home, err := sprintGradeHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "sprint", "workspace"), nil
}

func sprintWorkspaceSprintDir(id int64) (string, error) {
	root, err := sprintWorkspaceRootDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, strconv.FormatInt(id, 10)), nil
}

type sprintWorkspaceClone struct {
	Repo   string `json:"repo"`
	Source string `json:"source"`
	Path   string `json:"path"`
	Branch string `json:"branch"`
	Head   string `json:"head"`
	Reused bool   `json:"reused,omitempty"`
}

func sprintGit(dir string, args ...string) (string, error) {
	cmd := exec.Command(gitBin(), append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return strings.TrimSpace(string(out)), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

// sprintWorkspaceMake clones src's repository for sprint id at its origin's
// default-branch tip. An existing clone is reused as is: it may hold work.
func sprintWorkspaceMake(id int64, src string) (sprintWorkspaceClone, error) {
	var c sprintWorkspaceClone
	top, err := sprintGit(src, "rev-parse", "--show-toplevel")
	if err != nil {
		return c, fmt.Errorf("%s is not a git checkout — pass --repo with the path of a checkout of the repository: %w", src, err)
	}
	url, err := sprintGit(top, "remote", "get-url", "origin")
	if err != nil || url == "" {
		return c, fmt.Errorf("%s has no origin remote, so there is no tip to clone — fix: git -C %s remote add origin URL", top, top)
	}
	dir, err := sprintWorkspaceSprintDir(id)
	if err != nil {
		return c, err
	}
	c = sprintWorkspaceClone{Repo: filepath.Base(top), Source: top, Path: filepath.Join(dir, filepath.Base(top))}
	if st, err := os.Stat(filepath.Join(c.Path, ".git")); err == nil && st.IsDir() {
		c.Reused = true
		c.Branch, _ = sprintGit(c.Path, "rev-parse", "--abbrev-ref", "HEAD")
		c.Head, _ = sprintGit(c.Path, "rev-parse", "HEAD")
		return c, nil
	} else if _, err := os.Lstat(c.Path); err == nil {
		return c, fmt.Errorf("%s exists and is not a clone; move it aside, then rerun `bashy sprint workspace %d --repo %s`", c.Path, id, src)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return c, err
	}
	// Local clone for speed (no hardlinks: its objects are its own), then
	// point origin at the real origin and take its tip.
	if _, err := sprintGit(dir, "clone", "--quiet", "--local", "--no-hardlinks", top, c.Path); err != nil {
		return c, err
	}
	fail := func(err error) (sprintWorkspaceClone, error) {
		_ = os.RemoveAll(c.Path)
		return c, err
	}
	initial, _ := sprintGit(c.Path, "rev-parse", "--abbrev-ref", "HEAD")
	if _, err := sprintGit(c.Path, "remote", "set-url", "origin", url); err != nil {
		return fail(err)
	}
	if _, err := sprintGit(c.Path, "fetch", "--quiet", "--prune", "origin"); err != nil {
		return fail(fmt.Errorf("cannot reach origin %s, so the clone would not be at its tip; retry when it is reachable: %w", url, err))
	}
	if _, err := sprintGit(c.Path, "remote", "set-head", "origin", "--auto"); err != nil {
		return fail(err)
	}
	ref, err := sprintGit(c.Path, "symbolic-ref", "--short", "refs/remotes/origin/HEAD")
	if err != nil {
		return fail(err)
	}
	c.Branch = strings.TrimPrefix(ref, "origin/")
	if _, err := sprintGit(c.Path, "checkout", "--quiet", "-B", c.Branch, "--track", ref); err != nil {
		return fail(err)
	}
	if initial != "" && initial != "HEAD" && initial != c.Branch {
		_, _ = sprintGit(c.Path, "branch", "-D", initial)
	}
	c.Head, _ = sprintGit(c.Path, "rev-parse", "HEAD")
	return c, nil
}

// sprintWorkspaceKeepReason says why a clone must be kept, or "" when it is
// provably redundant. Any doubt keeps it.
func sprintWorkspaceKeepReason(path string) string {
	if info, err := os.Lstat(path); err != nil {
		return "cannot inspect: " + err.Error()
	} else if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "not a clone directory"
	}
	status, err := sprintGit(path, "status", "--porcelain")
	if err != nil {
		return "cannot inspect: " + err.Error()
	}
	if status != "" {
		return fmt.Sprintf("%d uncommitted or untracked path(s)", len(strings.Split(status, "\n")))
	}
	if stash, err := sprintGit(path, "stash", "list"); err != nil {
		return "cannot inspect: " + err.Error()
	} else if stash != "" {
		return "stash entries"
	}
	if _, err := sprintGit(path, "fetch", "--quiet", "origin"); err != nil {
		return "origin cannot be checked, so unpushed commits cannot be ruled out"
	}
	n, err := sprintGit(path, "rev-list", "--count", "HEAD", "--branches", "--not", "--remotes")
	if err != nil {
		return "cannot inspect: " + err.Error()
	}
	if n != "0" {
		return n + " commit(s) not on origin"
	}
	return ""
}

// reclaimSprintWorkspaces is the `sprint end` half: remove redundant clones,
// keep and name the rest. A kept clone is not a failure.
func reclaimSprintWorkspaces(id int64) []sprintPruneAction {
	dir, err := sprintWorkspaceSprintDir(id)
	if err != nil {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	root, _ := sprintWorkspaceRootDir()
	var acts []sprintPruneAction
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		if err := weaveContainedArtifact(root, path); err != nil {
			acts = append(acts, sprintPruneAction{Kind: "manager-workspace", Repo: e.Name(), Target: path, Kept: err.Error()})
			continue
		}
		if why := sprintWorkspaceKeepReason(path); why != "" {
			acts = append(acts, sprintPruneAction{Kind: "manager-workspace", Repo: e.Name(), Target: path, Kept: why})
			continue
		}
		a := sprintPruneAction{Kind: "manager-workspace", Repo: e.Name(), Target: path}
		if err := os.RemoveAll(path); err != nil {
			a.Err = err.Error()
		} else {
			a.Done = true
		}
		acts = append(acts, a)
	}
	_ = os.Remove(dir)
	return acts
}

// sprintWorkspaceHint is the line a handoff adds so the successor knows the
// verb exists. It creates nothing.
func sprintWorkspaceHint(id int64) string {
	return fmt.Sprintf("\n\nWORKSPACE: to do story work yourself, work in clones, not a shared checkout: "+
		"`bashy sprint workspace %d --repo PATH` (one --repo per repository; prints each clone path, at the origin tip). "+
		"`bashy sprint end %d` removes clean, pushed clones and keeps and names the rest. Dispatched workers get their own.", id, id)
}

func newSprintWorkspaceCmd() *cobra.Command {
	var flags weaveOutputFlags
	var repos []string
	cmd := &cobra.Command{
		Use:   "workspace <sprint> --repo PATH [--repo PATH]...",
		Short: "Give this sprint's manager its own full clone of each repository, at the origin tip",
		Long: `workspace gives a manager that does story work itself an isolated place to
work: one full clone per --repo, at the tip of that repository's origin default
branch, under the sprint's own directory. It prints each path. Work, commit and
push from there; the shared checkout stays untouched.

Nothing is created unless asked: a manager that only dispatches workers needs
no clone, and dispatched workers already get their own workspace. Rerunning
reuses an existing clone as is.

` + "`sprint end`" + ` removes a clone that is clean, has no stash and whose commits are
all on origin. A clone with uncommitted, untracked, stashed or unpushed work, or
whose origin cannot be checked, is kept and named.

Clones, not git worktrees: a worktree shares objects and refs with the checkout
it came from, so work in one can move the other's branches.`,
		Example: `  bashy sprint workspace 936 --repo ./yoke --repo ./bashy`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			mode := flags.mode()
			op := "sprint workspace"
			id, err := strconv.ParseInt(strings.TrimPrefix(args[0], "#"), 10, 64)
			if err != nil {
				return fmt.Errorf("sprint must be an integer: %q — e.g. bashy sprint workspace 936 --repo ./yoke", args[0])
			}
			if len(repos) == 0 {
				return fmt.Errorf("sprint workspace: name each repository to clone — bashy sprint workspace %d --repo PATH [--repo PATH]", id)
			}
			found := false
			if err := weaveStoryRead(cmd, &flags, op, id, func(s *weaveStory) { found = s != nil }); err != nil {
				return err
			}
			if !found {
				return fmt.Errorf("sprint #%d not found — list sprints with: bashy sprint list", id)
			}
			var made []sprintWorkspaceClone
			for _, r := range repos {
				c, err := sprintWorkspaceMake(id, r)
				if err != nil {
					return err
				}
				made = append(made, c)
			}
			out := cmd.OutOrStdout()
			if mode == weavecli.OutputJSON {
				b, _ := json.MarshalIndent(map[string]any{"sprint": id, "workspaces": made}, "", "  ")
				fmt.Fprintln(out, string(b))
				return nil
			}
			for _, c := range made {
				note := ""
				if c.Reused {
					note = " (existing clone, left as is)"
				}
				fmt.Fprintf(out, "%s: %s on %s at %.12s%s\n", c.Repo, c.Path, c.Branch, c.Head, note)
			}
			fmt.Fprintf(out, "work, commit and push there; `bashy sprint end %d` removes clean, pushed clones and keeps the rest\n", id)
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&repos, "repo", nil, "path of a checkout of a repository to clone (repeatable)")
	flags.attach(cmd)
	return cmd
}
