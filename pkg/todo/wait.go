package todo

import (
	"fmt"
	"time"

	"github.com/qiangli/yoke/pkg/internal/boardwait"
	"github.com/spf13/cobra"
)

func newWaitCmd(sf storeFunc) *cobra.Command {
	var opt boardwait.Options
	cmd := &cobra.Command{Use: "wait ID --for done", Short: "Wait for a new todo completion", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if opt.Event != StatusDone {
			return fmt.Errorf("todo wait requires --for done")
		}
		st, _, err := sf()
		if err != nil {
			return err
		}
		ref := args[0]
		return opt.Run(cmd, func(since time.Time) (any, string, string, error) {
			it, err := ResolveRef(st, ref)
			if err != nil {
				return nil, "", "", err
			}
			ref = it.ID
			if it.Status == StatusDone && it.Closed != nil && it.Closed.After(since) {
				return it, fmt.Sprintf("%s done %s — %s", it.Closed.Format(time.RFC3339), it.ID, it.Title), "", nil
			}
			return nil, "", it.ID + " " + it.Status, nil
		})
	}}
	opt.Flags(cmd, "done")
	return cmd
}
