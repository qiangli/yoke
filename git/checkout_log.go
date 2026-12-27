package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
)

func previousCheckout(root string) (string, error) {
	gitDir, err := resolveGitDir(root)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(filepath.Join(gitDir, "logs", "HEAD"))
	if err != nil {
		return "", err
	}
	lines := strings.Split(string(data), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		_, message, _ := strings.Cut(lines[i], "\t")
		move, ok := strings.CutPrefix(message, "checkout: moving from ")
		if !ok {
			continue
		}
		from, _, ok := strings.Cut(move, " to ")
		if ok && from != "" {
			return from, nil
		}
	}
	return "", errors.New("no previous checkout")
}

func checkoutLog(repo *gogit.Repository, root string, oldHead *plumbing.Reference, target plumbing.Hash, name string) (func() error, func() error, error) {
	gitDir, err := resolveGitDir(root)
	if err != nil {
		return nil, nil, err
	}
	var prior plumbing.Hash
	from := oldHead.Hash().String()
	if oldHead.Type() == plumbing.SymbolicReference {
		from = oldHead.Target().Short()
		if ref, err := repo.Head(); err == nil {
			prior = ref.Hash()
		}
	} else {
		prior = oldHead.Hash()
	}
	return lockRefLog(context.Background(), repo, gitDir, plumbing.HEAD, prior, target, fmt.Sprintf("checkout: moving from %s to %s", from, name))
}
