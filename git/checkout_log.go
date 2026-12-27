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

func checkoutLog(repo *gogit.Repository, root string, oldHead *plumbing.Reference, target plumbing.Hash, name string) (func() error, error) {
	gitDir, err := resolveGitDir(root)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(gitDir, "logs", "HEAD")
	if cfg, err := repo.Config(); err != nil {
		return nil, err
	} else if strings.EqualFold(cfg.Raw.Section("core").Option("logallrefupdates"), "false") {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			return func() error { return nil }, nil
		}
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
	_, who, err := commitIdentities(context.Background(), repo)
	if err != nil {
		return nil, err
	}
	var line strings.Builder
	fmt.Fprintf(&line, "%s %s ", prior, target)
	if err := who.Encode(&line); err != nil {
		return nil, err
	}
	fmt.Fprintf(&line, "\tcheckout: moving from %s to %s\n", from, name)
	return func() error {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		_, err = f.WriteString(line.String())
		return errors.Join(err, f.Close())
	}, nil
}
