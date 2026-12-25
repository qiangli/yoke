package git

import (
	"context"
	"errors"
	"testing"
)

// `show :PATH` prints the staged bytes, not HEAD's and not the worktree's.
func TestShowStagedPathMatchesHostGit(t *testing.T) {
	top := submoduleRepo(t, true, true)
	write(t, top, "f", "staged\x00\xff\r\nno newline")
	write(t, top, "dir/caf\u00e9 x", "new\n")
	write(t, top, "empty", "")
	hostGit(t, top, "add", "f", "dir", "empty")
	write(t, top, "f", "worktree\n")
	for _, spec := range []string{":f", ":dir/caf\u00e9 x", ":empty", ":.gitmodules"} {
		want := hostGit(t, top, "show", spec)
		res, err := Exec(context.Background(), top, []string{"show", spec})
		if err != nil || res.ExitCode != 0 || res.Stdout != want {
			t.Errorf("%s: %+v, %v, want %q", spec, res, err, want)
		}
	}
	for _, spec := range []string{":nope", ":dir", ":libs/s", ":0:f", ":./f", ":/one"} {
		if res, err := Exec(context.Background(), top, []string{"show", spec}); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%s: %+v, %v, want ErrUnsupported", spec, res, err)
		}
	}
}
