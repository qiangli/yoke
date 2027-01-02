package feed

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/qiangli/yoke/pkg/feed/gitstore"
)

// The git sink shells out to the real git binary (resolved via
// exec.LookPath) instead of a pure-Go git implementation because
// publishing needs a full git: ref negotiation plus authenticated push
// over https/ssh with the user's credential helpers. Our own clone under
// $BASHY_HOME/feed/sinks/<name> is kept (fetch + reset to the remote
// branch), so this stays independent of sdlc.PublishGitHubPages, which is
// tied to SDLC runs.

type gitSink struct {
	name   string
	remote string
	branch string
	dir    string
	public string
	store  bool // a shared store has immutable files and uses the remote's default branch

	asked, answered bool // a store request was made; the last one succeeded
}

func openGitSink(cfg SinkConfig) (Sink, error) {
	if cfg.Name == "" {
		return nil, fmt.Errorf("feed: github sink name is required")
	}
	if strings.ContainsAny(cfg.Name, `/\`) || cfg.Name == "." || cfg.Name == ".." {
		return nil, fmt.Errorf("feed: github sink: invalid name %q", cfg.Name)
	}
	if cfg.Target == "" {
		return nil, fmt.Errorf("feed: github sink %q: target (git remote URL) is required", cfg.Name)
	}
	branch := cfg.Branch
	if branch == "" {
		branch = "main"
	}
	public, err := normalizePublicURL(cfg.PublicURL)
	if err != nil {
		return nil, fmt.Errorf("feed: github sink %q: %w", cfg.Name, err)
	}
	base, err := sinkBaseDir()
	if err != nil {
		return nil, err
	}
	return &gitSink{
		public: public,
		name:   cfg.Name,
		remote: cfg.Target,
		branch: branch,
		dir:    filepath.Join(base, cfg.Name),
	}, nil
}

func (s *gitSink) Name() string { return s.name }
func (s *gitSink) Kind() string { return "github" }

func runGit(ctx context.Context, dir string, args ...string) ([]byte, error) {
	return gitstore.Run(ctx, dir, args...)
}

func (s *gitSink) runRemote(ctx context.Context, dir string, args ...string) ([]byte, error) {
	if s.store {
		out, err := gitstore.RunRemote(ctx, s.remote, dir, args...)
		s.asked, s.answered = true, err == nil
		return out, err
	}
	return runGit(ctx, dir, args...)
}

func gitRemoteRefExists(ctx context.Context, dir, ref string) bool {
	_, err := runGit(ctx, dir, "rev-parse", "--verify", "--quiet", ref)
	return err == nil
}

// fetch ensures the clone exists and refreshes its remote refs. An inbox
// only reads Git objects and does not need a checkout of the store.
func (s *gitSink) fetch(ctx context.Context, checkout bool) error {
	if _, err := os.Stat(filepath.Join(s.dir, ".git")); err != nil {
		if err := os.MkdirAll(filepath.Dir(s.dir), 0o755); err != nil {
			return fmt.Errorf("feed: github sink %q: %w", s.name, err)
		}
		args := []string{"clone"}
		if !checkout {
			args = append(args, "--no-checkout")
		}
		// A cache that does not exist yet is cloned beside its place and
		// renamed: a reader never sees a partial clone, and an interrupted
		// one is cloned again. A send clones into the directory it made.
		next := s.dir
		if _, err := os.Stat(s.dir); os.IsNotExist(err) {
			next += ".new"
			if err := os.RemoveAll(next); err != nil {
				return fmt.Errorf("feed: github sink %q: %w", s.name, err)
			}
		}
		if _, err := s.runRemote(ctx, "", append(args, "--", s.remote, next)...); err != nil {
			return err
		}
		if next != s.dir {
			if err := os.Rename(next, s.dir); err != nil {
				return fmt.Errorf("feed: github sink %q: %w", s.name, err)
			}
		}
	}
	if s.store {
		branch, err := runGit(ctx, s.dir, "symbolic-ref", "--short", "HEAD")
		if err != nil {
			return err
		}
		s.branch = strings.TrimSpace(string(branch))
	}
	args := []string{"fetch"}
	if s.store {
		args = append(args, "--prune")
	}
	_, err := s.runRemote(ctx, s.dir, append(args, "origin")...)
	return err
}

// useLocalClone prepares a store read from the existing clone without
// touching the network. It reports false when there is no usable clone, and
// the caller fetches instead.
func (s *gitSink) useLocalClone(ctx context.Context) bool {
	if _, err := os.Stat(filepath.Join(s.dir, ".git")); err != nil {
		return false
	}
	branch, err := runGit(ctx, s.dir, "symbolic-ref", "--short", "HEAD")
	if err != nil {
		return false
	}
	s.branch = strings.TrimSpace(string(branch))
	return true
}

// sync ensures the checkout matches the remote branch.
func (s *gitSink) sync(ctx context.Context) error {
	if err := s.fetch(ctx, true); err != nil {
		return err
	}
	if gitRemoteRefExists(ctx, s.dir, "origin/"+s.branch) {
		if _, err := runGit(ctx, s.dir, "checkout", "-B", s.branch, "origin/"+s.branch); err != nil {
			return err
		}
	} else if _, err := runGit(ctx, s.dir, "checkout", "-B", s.branch); err != nil {
		return err
	}
	return nil
}

// Put writes data to relPath in the cache clone, commits
// "feed: post <relPath>" (skipped when already up to date), pushes the
// branch, and returns the public URL. A failed push is retried once: it
// fetches, rebases onto the remote branch, then pushes again with the SAME
// post id instead of failing the post.
func (s *gitSink) Put(ctx context.Context, relPath string, data []byte) (string, error) {
	rp, err := validateRelPath(relPath)
	if err != nil {
		return "", err
	}
	if err := s.sync(ctx); err != nil {
		return "", err
	}
	full := filepath.Join(s.dir, filepath.FromSlash(rp))
	if s.store {
		if err := s.checkStorePath(rp, data); err != nil {
			return "", err
		}
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return "", fmt.Errorf("feed: github sink %q: %w", s.name, err)
	}
	if err := os.WriteFile(full, data, 0o644); err != nil {
		return "", fmt.Errorf("feed: github sink %q: %w", s.name, err)
	}
	if _, err := runGit(ctx, s.dir, "add", "--", rp); err != nil {
		return "", err
	}
	st, err := runGit(ctx, s.dir, "status", "--porcelain", "--", rp)
	if err != nil {
		return "", err
	}
	if len(bytes.TrimSpace(st)) > 0 {
		if _, err := runGit(ctx, s.dir, s.commitArgs("commit", "-m", "feed: post "+rp)...); err != nil {
			return "", err
		}
	}
	_, pushErr := s.runRemote(ctx, s.dir, "push", "origin", s.branch)
	if pushErr != nil {
		if err := s.retryPush(ctx); err != nil {
			if s.store {
				return "", fmt.Errorf("%w; retry: %w", pushErr, err)
			}
			return "", pushErr
		}
		if _, err := s.runRemote(ctx, s.dir, "push", "origin", s.branch); err != nil {
			return "", err
		}
	}
	if s.public != "" {
		return s.public + "/" + rp, nil
	}
	return buildGitURL(s.remote, s.branch, rp), nil
}

func (s *gitSink) commitArgs(args ...string) []string {
	if !s.store {
		return args
	}
	return append([]string{"-c", "user.name=Bashy Storage", "-c", "user.email=storage@example.invalid", "-c", "commit.gpgsign=false"}, args...)
}

func (s *gitSink) retryPush(ctx context.Context) error {
	if _, err := s.runRemote(ctx, s.dir, "fetch", "origin"); err != nil {
		return err
	}
	if gitRemoteRefExists(ctx, s.dir, "origin/"+s.branch) {
		if _, err := runGit(ctx, s.dir, s.commitArgs("rebase", "origin/"+s.branch)...); err != nil {
			_, _ = runGit(ctx, s.dir, "rebase", "--abort")
			return err
		}
	}
	return nil
}

// Get reads ref (a relPath or a URL Put returned) from the cache clone
// after fetching the remote branch.
func (s *gitSink) Get(ctx context.Context, ref string) ([]byte, error) {
	if err := s.sync(ctx); err != nil {
		return nil, err
	}
	rp, err := validateRelPath(s.relFromRef(ref))
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(s.dir, filepath.FromSlash(rp)))
	if err != nil {
		return nil, fmt.Errorf("feed: github sink %q: read %q: %w", s.name, rp, err)
	}
	return data, nil
}

// relFromRef maps a Put URL back to its relPath; anything else is treated
// as a relPath directly.
func (s *gitSink) relFromRef(ref string) string {
	if rel, ok := relUnderPublicURL(s.public, ref); ok {
		return rel
	}
	if owner, repo, ok := parseGitHubRemote(s.remote); ok {
		prefix := "https://raw.githubusercontent.com/" + owner + "/" + repo + "/" + s.branch + "/"
		if strings.HasPrefix(ref, prefix) {
			return strings.TrimPrefix(ref, prefix)
		}
	}
	if prefix := s.remote + "#" + s.branch + ":"; strings.HasPrefix(ref, prefix) {
		return strings.TrimPrefix(ref, prefix)
	}
	return ref
}

// buildGitURL returns the public URL for a pushed file: for github.com
// remotes the raw file URL, otherwise "<remote>#<branch>:<relPath>".
func buildGitURL(remote, branch, relPath string) string {
	if owner, repo, ok := parseGitHubRemote(remote); ok {
		return "https://raw.githubusercontent.com/" + owner + "/" + repo + "/" + branch + "/" + relPath
	}
	return remote + "#" + branch + ":" + relPath
}

// parseGitHubRemote extracts owner/repo from https, ssh, or git@ style
// github.com remote URLs (a trailing .git is stripped).
func parseGitHubRemote(remote string) (owner, repo string, ok bool) {
	i := strings.Index(remote, "github.com")
	if i < 0 {
		return "", "", false
	}
	rest := remote[i+len("github.com"):]
	rest = strings.TrimPrefix(rest, ":")
	rest = strings.TrimPrefix(rest, "/")
	rest = strings.Trim(rest, "/")
	rest = strings.TrimSuffix(rest, ".git")
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	return parts[0], parts[1], true
}
