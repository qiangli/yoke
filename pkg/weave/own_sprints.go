package weave

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/qiangli/yoke/pkg/src/home"
	todopkg "github.com/qiangli/yoke/pkg/todo"
)

// Bashy's own sprints.
//
// An install keeps bashy's source under $BASHY_HOME/src, and that source
// carries bashy's sprint records and stories. They are not the work of a
// person who only uses bashy, so the pages and the lists for a person leave
// them out. The console setting "Bashy's own sprints" shows them. Commands run
// inside a checkout of that source are for its developers and hide nothing.

// BashySprintsShown reads the console setting: bashy_sprints in
// $BASHY_HOME/console/ui.json, written by the console's Settings dialog.
func BashySprintsShown() bool {
	raw, err := os.ReadFile(filepath.Join(home.Home(), "console", "ui.json"))
	if err != nil {
		return false
	}
	var look struct {
		BashySprints string `json:"bashy_sprints"`
	}
	return json.Unmarshal(raw, &look) == nil && look.BashySprints == "show"
}

// hideBashySprints is the rule for a command: hidden unless it runs in a
// checkout of bashy's source, wherever that checkout is.
func hideBashySprints() bool {
	if BashySprintsShown() {
		return false
	}
	root, ok := todopkg.FindGitRoot()
	if !ok {
		return true
	}
	if home.InBashySource(root) {
		return false
	}
	remote, _, _ := repoSessionRemote(root)
	key, err := NormalizeRepoKey(remote)
	return err != nil || !home.IsBashyRepo(key)
}

// OnlyBashySource reports a sprint whose stories all live in bashy's own
// source checkouts. A sprint with no story root is the person's.
func OnlyBashySource(roots []string) bool {
	for _, root := range roots {
		if !home.InBashySource(root) {
			return false
		}
	}
	return len(roots) > 0
}
