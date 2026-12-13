package src

import (
	"fmt"
	"strings"

	"github.com/qiangli/yoke/pkg/src/starter"
)

// ForkSource identifies the public owner of a src checkout's source.
type ForkSource struct {
	Dir, TargetURL, TierKey, Path string
}

func ResolveForkSource(home, name string) (ForkSource, error) {
	if IsPrivate(home, name) {
		return ForkSource{}, fmt.Errorf("src: %q is a private tree; choose a public src tree", name)
	}
	dir, err := repoDir(home, name)
	if err != nil {
		return ForkSource{}, fmt.Errorf("src: %w; fetch or install the source tree first", err)
	}
	out := ForkSource{Dir: dir, TierKey: name}
	if base, err := readPristine(dir); err == nil {
		if lineage := starter.ReadLineage(base); lineage.Path != "" {
			out.Path = lineage.Path
			out.TierKey = "bashy"
			out.TargetURL = "https://github.com/" + starter.Repo
			return out, nil
		}
	}
	if remote, err := remoteFor(name); err == nil {
		out.TargetURL = remote
		return out, nil
	}
	return ForkSource{}, fmt.Errorf("src: %q has no starter lineage; run %s", name, adoptStarterCommand(name))
}

// ReviewedPatch pins the exact base and head used to export a merged local PR.
func ReviewedPatch(home string, pr PR) (string, error) {
	fix := "review and merge the change with bashy src pr open and bashy src pr merge"
	if pr.State != PRStateMerged {
		return "", fmt.Errorf("src: PR %s has not been merged locally; %s", pr.ID, fix)
	}
	dir, err := ResolveCheckout(home, pr.Repo)
	if err != nil {
		return "", err
	}
	base, err := patchBase(dir, pr)
	if err != nil || base == pr.HeadSHA || strings.TrimSpace(base) == "" {
		return "", fmt.Errorf("src: PR %s has no recoverable reviewed patch base; %s in a new local PR", pr.ID, fix)
	}
	return base, nil
}
