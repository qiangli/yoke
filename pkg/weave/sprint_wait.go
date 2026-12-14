package weave

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/internal/boardwait"
	"github.com/spf13/cobra"
)

// Match the lifecycle writers, never a quoted message or a free-form brief.
func sprintWaitEvent(c weaveComment) string {
	if c.Kind == kindSubmit {
		return "submitted"
	}
	if c.Kind != kindStage {
		return ""
	}
	switch {
	case strings.HasPrefix(c.Body, "took conductor lease "), strings.HasPrefix(c.Body, "took STALE conductor lease from "), strings.HasPrefix(c.Body, "force-took conductor lease from "):
		return "taken"
	case strings.HasPrefix(c.Body, "handoff to "), strings.HasPrefix(c.Body, "handed off — released conductor lease"):
		return "handback"
	case strings.HasSuffix(c.Body, " → done), conductor lease released"), strings.HasPrefix(c.Body, "moved ") && strings.HasSuffix(c.Body, " → done"):
		return "done"
	}
	return ""
}

func newSprintWaitCmd() *cobra.Command {
	var opt boardwait.Options
	var from, to string
	const events = "taken|handback|submitted|done"
	cmd := &cobra.Command{Use: "wait N --for " + events, Short: "Wait for a new sprint thread event", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		id, err := strconv.ParseInt(args[0], 10, 64)
		if err != nil || id <= 0 {
			return fmt.Errorf("sprint wait needs a positive sprint number")
		}
		switch opt.Event {
		case "taken", "handback", "submitted", "done":
		default:
			return fmt.Errorf("sprint wait requires --for %s", events)
		}
		dir, err := sprintStoreDir()
		if err != nil {
			return err
		}
		var previous os.FileInfo
		var state string
		err = opt.Run(cmd, func(since time.Time) (any, string, string, error) {
			// The queue contains every sprint. Avoid decoding it on idle polls.
			info, err := os.Stat(filepath.Join(dir, "queue.json"))
			if err != nil {
				return nil, "", "", err
			}
			if previous != nil && os.SameFile(previous, info) && previous.ModTime() == info.ModTime() && previous.Size() == info.Size() {
				return nil, "", state, nil
			}
			previous = info
			q, err := loadWeaveQueue(dir)
			if err != nil {
				return nil, "", "", err
			}
			s := findWeaveStory(q, id)
			if s == nil {
				return nil, "", "", fmt.Errorf("sprint #%d not found", id)
			}
			state = fmt.Sprintf("sprint #%d %s", id, s.Column)
			for _, c := range s.Thread {
				event := sprintWaitEvent(c)
				if event == "" {
					continue
				}
				state = fmt.Sprintf("sprint #%d %s, last %s by %s at %s", id, s.Column, event, c.Author, c.At.Format(time.RFC3339))
				if from != "" && c.Author != from || to != "" && (event != "handback" || !strings.HasPrefix(c.Body, "handoff to "+to+": ")) {
					continue
				}
				if event == opt.Event && c.At.After(since) {
					return c, fmt.Sprintf("%s %s %s: %s", c.At.Format(time.RFC3339), c.Author, c.Kind, c.Body), "", nil
				}
			}
			return nil, "", state, nil
		})
		if opt.JSON() && errors.Is(err, boardwait.ErrTimeout) {
			return ec(1)
		}
		return err
	}}
	opt.Flags(cmd, events)
	cmd.Flags().StringVar(&from, "from", "", "require this event author")
	cmd.Flags().StringVar(&to, "to", "", "require handback addressed to this seat")
	return cmd
}
