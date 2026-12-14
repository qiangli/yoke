package weave

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/qiangli/yoke/pkg/room"
	"github.com/spf13/cobra"
)

// ControlSession applies one existing weave verb to an exact room card.
// The web host checks owner access and supplies the native process reader.
func ControlSession(ctx context.Context, id, action string, lookup func(context.Context, int) (string, error)) error {
	var run int64
	var pid int
	if _, err := fmt.Sscanf(id, "weave-%d-%d", &run, &pid); err != nil || run <= 0 || pid <= 0 || fmt.Sprintf("weave-%d-%d", run, pid) != id {
		return errors.New("expected a weave session ID from bashy chat sessions")
	}
	if action != "pause" && action != "resume" && action != "kill" {
		return errors.New("choose bashy weave pause, resume or kill")
	}
	card, live, err := room.Find(id)
	if err != nil {
		return err
	}
	if action != "resume" && (!live || card.ID != id || card.Mode != "weave" || card.PID != pid || card.Cwd == "") {
		return errors.New("weave session no longer live. Refresh bashy chat sessions")
	}
	// Run numbers are local to a queue. After pause the wrapper leaves
	// the room, so use the old ID persisted with the pause request.
	var dir, root string
	var target *weaveItem
	for _, d := range weaveAllQueueDirs() {
		q, err := loadWeaveQueue(d)
		if err != nil {
			continue
		}
		it := findWeaveItem(q, run)
		if it == nil {
			continue
		}
		if action == "resume" {
			if it.State != "paused" || it.PausedSession != id {
				continue
			}
		} else if it.State != "working" || it.WrapperPid != pid || it.Workspace != card.Cwd {
			continue
		}
		if target != nil {
			return errors.New("ambiguous weave session. Check bashy weave list --all")
		}
		dir, root, target = d, q.Root, it
		if !weaveControlOwned(d, q, it) {
			return fmt.Errorf("session %s requires its conductor. Check bashy weave list --all", id)
		}
	}
	if target == nil || root == "" {
		return errors.New("weave run not found. Refresh bashy weave list --all")
	}
	if expected, err := weaveQueueDir(root); err != nil || expected != dir {
		return errors.New("weave queue changed. Refresh bashy weave list --all")
	}
	cmd := &cobra.Command{}
	cmd.SetContext(ctx)
	WithWeaveResources(cmd, WeaveResourceHooks{LookupIdentity: lookup})
	var stderr bytes.Buffer
	cmd.SetOut(io.Discard)
	cmd.SetErr(&stderr)
	flags := &weaveOutputFlags{}
	switch action {
	case "pause":
		err = weavePauseIn(cmd, dir, run, target, "dashboard", flags)
	case "resume":
		err = weaveResumeIn(cmd, root, dir, run, id, flags)
	case "kill":
		if err = weaveVerifiedWrapper(cmd.Context(), target); err == nil {
			err = weaveKillIn(cmd, root, dir, run, target, "dashboard", true, flags)
		}
	}
	if err != nil && stderr.Len() > 0 {
		return fmt.Errorf("%s: %w", strings.TrimSpace(stderr.String()), err)
	}
	return err
}

// Recheck the wrapper generation at the point of control. A stale drawer
// must not operate on a replacement wrapper for the same queue-local run.
func sameSession(target, it *weaveItem) bool {
	return target == nil || it != nil && target.Created.Equal(it.Created) && target.Workspace == it.Workspace && target.WrapperPid == it.WrapperPid && target.WrapperStartID == it.WrapperStartID
}
