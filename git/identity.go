package git

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// identities returns who writes and who commits, each found on its own as
// git-commit(1) describes: GIT_AUTHOR_* or GIT_COMMITTER_* first, then the
// author.* or committer.* configuration, then user.*. The dates come from
// GIT_AUTHOR_DATE and GIT_COMMITTER_DATE, else from the clock.
//
// A name or an email that is set nowhere is empty in the result.
func identities(ctx context.Context, repo *gogit.Repository) (author, committer object.Signature, err error) {
	overrides := ConfigOverridesFromContext(ctx)
	var sources []*config.Config
	if wt, e := repo.Worktree(); e == nil {
		sources, err = configSources(wt.Filesystem.Root(), "")
	} else {
		var cfg *config.Config
		cfg, err = repo.ConfigScoped(config.SystemScope)
		sources = []*config.Config{cfg}
	}
	if err != nil {
		return author, committer, err
	}
	lookup := func(section, key string) string {
		for i := len(sources) - 1; i >= 0; i-- {
			if v, ok := rawLookup(sources[i], section, "", key); ok {
				return v
			}
		}
		return ""
	}
	now := time.Now()
	find := func(role string) (object.Signature, error) {
		pick := func(field string) string {
			if v := os.Getenv("GIT_" + strings.ToUpper(role+"_"+field)); v != "" {
				return v
			}
			if v, ok := overrides[role+"."+field]; ok {
				return v
			}
			if value := lookup(role, field); value != "" {
				return value
			}
			if v, ok := overrides["user."+field]; ok {
				return v
			}
			return lookup("user", field)
		}
		sig := object.Signature{
			Name:  pick("name"),
			Email: pick("email"),
			When:  now,
		}
		key := "GIT_" + strings.ToUpper(role) + "_DATE"
		if v := os.Getenv(key); v != "" {
			when, err := parseIdentDate(v)
			if err != nil {
				return sig, fmt.Errorf("%s: %w", key, err)
			}
			sig.When = when
		}
		return sig, nil
	}
	if author, err = find("author"); err != nil {
		return
	}
	committer, err = find("committer")
	return
}

// orElse fills what s lacks from other.
func orElse(s, other object.Signature) object.Signature {
	if s.Name == "" {
		s.Name = other.Name
	}
	if s.Email == "" {
		s.Email = other.Email
	}
	return s
}

// commitIdentities is identities for the argv engine, where a commit does not
// fail for want of a configured identity.
func commitIdentities(ctx context.Context, repo *gogit.Repository) (author, committer *object.Signature, err error) {
	a, c, err := identities(ctx, repo)
	if err != nil {
		return nil, nil, err
	}
	// Reject an explicit empty setting only when it won precedence.
	overrides := ConfigOverridesFromContext(ctx)
	for _, role := range []struct {
		name string
		sig  object.Signature
	}{{"author", a}, {"committer", c}} {
		for _, field := range []string{"name", "email"} {
			if field == "name" && role.sig.Name != "" || field == "email" && role.sig.Email != "" {
				continue
			}
			for _, key := range []string{role.name + "." + field, "user." + field} {
				if value, set := overrides[key]; set && value == "" {
					return nil, nil, fmt.Errorf("empty %s identity", key)
				}
			}
		}
	}
	a = orElse(a, object.Signature{Name: "ycode", Email: "ycode@localhost"})
	c = orElse(c, a)
	return &a, &c, nil
}

// parseIdentDate reads the date formats of git-commit(1): git's own
// "SECONDS ZONE" (with or without "@"), RFC 2822 and ISO 8601. A date without
// a zone is in local time. Any other text is an error, never the current time.
func parseIdentDate(s string) (time.Time, error) {
	text := strings.Join(strings.Fields(s), " ")
	raw, at := strings.CutPrefix(text, "@")
	secs, zone, zoned := strings.Cut(raw, " ")
	if n, err := strconv.ParseInt(secs, 10, 64); err == nil && n >= 0 && (at || len(secs) >= 9) {
		if !zoned {
			if at {
				return time.Unix(n, 0).UTC(), nil
			}
			return time.Unix(n, 0), nil
		}
		if z, err := time.Parse("-0700", zone); err == nil {
			return time.Unix(n, 0).In(z.Location()), nil
		}
	}
	for _, day := range []string{"2006-01-02", "2006.01.02", "2006/01/02", "01/02/2006", "02.01.2006", "Mon, 2 Jan 2006", "2 Jan 2006", "Mon Jan 2 2006"} {
		for _, clock := range []string{"T15:04:05", " 15:04:05", "T15:04", " 15:04"} {
			for _, zone := range []string{"Z07:00", "-0700", " -0700", " -07:00", "-07", ""} {
				if t, err := time.ParseInLocation(day+clock+zone, text, time.Local); err == nil {
					return t, nil
				}
			}
		}
	}
	for _, zone := range []string{" -0700", ""} {
		if t, err := time.ParseInLocation("Mon Jan 2 15:04:05 2006"+zone, text, time.Local); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid date format: %s; write it as 2006-01-02T15:04:05+00:00 or as SECONDS +0000", s)
}

// prepareAmend sets what an amended commit keeps of the one it replaces: its
// author, with the author's date, and every parent. go-git's own Amend keeps
// the first parent only, so amending a merge dropped the merged history.
func prepareAmend(repo *gogit.Repository, opts *gogit.CommitOptions) error {
	ref, err := repo.Head()
	if err != nil {
		return fmt.Errorf("HEAD: %w", err)
	}
	old, err := repo.CommitObject(ref.Hash())
	if err != nil {
		return fmt.Errorf("HEAD commit: %w", err)
	}
	author := old.Author
	opts.Author = &author
	if len(old.ParentHashes) > 1 {
		// A merge may have the tree of its first parent.
		opts.Amend, opts.Parents, opts.AllowEmptyCommits = false, old.ParentHashes, true
	}
	return nil
}

type authorKey struct{}

// WithAuthor gives a commit an author of its own, as `git commit --author`
// does: it wins over the environment and the configuration. A part left empty
// is found as usual.
func WithAuthor(ctx context.Context, name, email string) context.Context {
	return context.WithValue(ctx, authorKey{}, [2]string{name, email})
}

func authorFromContext(ctx context.Context) (name, email string) {
	a, _ := ctx.Value(authorKey{}).([2]string)
	return a[0], a[1]
}

type strictCommitIdentityKey struct{}

// WithRequiredCommitIdentity makes argv commits require an author identity.
func WithRequiredCommitIdentity(ctx context.Context) context.Context {
	return context.WithValue(ctx, strictCommitIdentityKey{}, true)
}

func strictCommitIdentity(ctx context.Context) bool {
	required, _ := ctx.Value(strictCommitIdentityKey{}).(bool)
	return required
}
