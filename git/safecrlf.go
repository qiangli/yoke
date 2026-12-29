package git

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
)

// A conversion belongs to one command. Status probes can clean a file several
// times, but only the conversion that supplies the staged bytes diagnoses it.
type stageConversion struct {
	*eolFilter
	mode     string
	warnings strings.Builder
}

func newStageConversion(ctx context.Context, repo *gogit.Repository, root, repoRoot string) *stageConversion {
	mode, ok, _ := ConfigGetWithContext(ctx, repoRoot, "core.safecrlf")
	if !ok {
		mode = "warn"
	}
	return &stageConversion{
		eolFilter: buildEOLFilter(repo, root, repoRoot, nil, ConfigOverridesFromContext(ctx)),
		mode:      strings.ToLower(mode),
	}
}

func (c *stageConversion) report(out **ExecResult) {
	if *out != nil {
		(*out).Stderr = c.warnings.String() + (*out).Stderr
	}
}

type conversionError string

func (e conversionError) Error() string { return string(e) }

func (c *stageConversion) convert(name string, data []byte, prior plumbing.Hash) ([]byte, error) {
	clean := c.toGit(name, data, prior)
	if disabledStatusBool(c.mode) || c.mode == "" || !c.action(name).clean {
		return clean, nil
	}
	if c.mode != "warn" && !enabledStatusBool(c.mode) {
		return nil, conversionError(fmt.Sprintf("bad boolean config value '%s' for 'core.safecrlf'", c.mode))
	}
	if bytes.Equal(data, c.toWorktree(name, clean)) {
		return clean, nil
	}
	from, to := "CRLF", "LF"
	if c.action(name).crlf {
		from, to = to, from
	}
	if c.mode != "warn" {
		return nil, conversionError(fmt.Sprintf("%s would be replaced by %s in %s", from, to, name))
	}
	fmt.Fprintf(&c.warnings, "warning: in the working copy of '%s', %s will be replaced by %s the next time Git touches it\n", name, from, to)
	return clean, nil
}
