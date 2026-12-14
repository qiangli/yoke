package todo

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/qiangli/yoke/pkg/internal/boardwait"
	"github.com/qiangli/yoke/pkg/issue"
	"github.com/spf13/cobra"
)

func newWaitCmd(sf storeFunc) *cobra.Command {
	var opt boardwait.Options
	cmd := &cobra.Command{Use: "wait ID --for done", Short: "Wait for a new todo completion", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if opt.Event != StatusDone {
			return fmt.Errorf("todo wait requires --for done")
		}
		var st *issue.Store
		var it *issue.Issue
		return opt.Run(cmd, func(since time.Time) (any, string, string, error) {
			// Start the clock before store setup, which scans the whole
			// register. Once resolved, poll only this item unless it moves.
			var err error
			if st == nil {
				st, _, err = sf()
				if err != nil {
					return nil, "", "", err
				}
				it, err = ResolveRef(st, args[0])
			} else {
				name := it.ID + "-" + it.Slug() + ".md"
				if filepath.Base(name) != name {
					return nil, "", "", fmt.Errorf("invalid todo filename %q", name)
				}
				path := filepath.Join(st.Dir(), name)
				data, readErr := os.ReadFile(path)
				if os.IsNotExist(readErr) {
					it, err = st.Resolve(it.ID)
				} else if readErr != nil {
					return nil, "", "", readErr
				} else {
					next, parseErr := issue.Parse(data)
					if parseErr != nil {
						return nil, "", "", parseErr
					}
					if next.ID != it.ID {
						return nil, "", "", fmt.Errorf("todo %s changed identity", it.ID)
					}
					it = next
				}
			}
			if err != nil {
				return nil, "", "", err
			}
			if it.Status == StatusDone && it.Closed != nil && it.Closed.After(since) {
				return it, fmt.Sprintf("%s done %s — %s", it.Closed.Format(time.RFC3339), it.ID, it.Title), "", nil
			}
			return nil, "", it.ID + " " + it.Status, nil
		})
	}}
	opt.Flags(cmd, "done")
	return cmd
}
