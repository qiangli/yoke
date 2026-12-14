package weave

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	todopkg "github.com/qiangli/yoke/pkg/todo"
	"github.com/spf13/cobra"
)

// Use the card as the cursor. A retry after a timeout must join the same
// wait, even if the manager has already handed back and been recycled.
func supervisorDispatch(s *weaveStory, actor string) (string, time.Time) {
	for i := len(s.Thread) - 1; i >= 0; i-- {
		c := s.Thread[i]
		if c.Kind == kindStage && c.Author == actor && strings.HasPrefix(c.Body, "handoff to ") {
			to, _, ok := strings.Cut(strings.TrimPrefix(c.Body, "handoff to "), ": ")
			if ok {
				return to, c.At
			}
		}
	}
	return "", time.Time{}
}

func newSprintSuperviseCmd() *cobra.Command {
	var trims, estimate, brief, band, cleanup, follow string
	var resume bool
	var timeout time.Duration
	cmd := &cobra.Command{Use: "supervise N", Short: "Record the reviewed plan, lease a manager and wait for its return", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		n := args[0]
		id, err := strconv.ParseInt(n, 10, 64)
		if err != nil || id <= 0 || timeout <= 0 {
			return fmt.Errorf("positive sprint number and timeout required")
		}
		dir, err := sprintStoreDir()
		if err != nil {
			return err
		}
		q, err := loadWeaveQueue(dir)
		if err != nil {
			return err
		}
		s := findWeaveStory(q, id)
		if s == nil || s.UUID == "" {
			return fmt.Errorf("no open sprint %d", id)
		}
		actor, ok := weaveConductorIdentity("")
		if !ok {
			return fmt.Errorf("supervisor seat identity required")
		}
		p, err := openSprintPool(cmd)
		if err != nil {
			return err
		}
		sessions, err := p.Sessions()
		if err != nil {
			return err
		}
		bound := false
		for _, x := range sessions {
			if x.ID == actor && x.Lease != "" && x.Request != nil && x.Request.Role == "supervisor" && (x.Request.Item == "sprint:"+s.UUID || strings.HasPrefix(x.Request.Item, "todo:") && s.SpecRef == x.Request.Item) {
				bound = true
				break
			}
		}
		if !bound {
			return fmt.Errorf("no supervisor lease for %s on sprint %d", actor, id)
		}
		run := func(argv ...string) error {
			sub := NewSprintCmd(WithSprintPool(func(context.Context) (*agentpool.Pool, error) { return p, nil }))
			sub.SetArgs(argv)
			sub.SetOut(cmd.OutOrStdout())
			sub.SetErr(cmd.ErrOrStderr())
			sub.SilenceUsage = true
			return sub.ExecuteContext(cmd.Context())
		}
		if cleanup != "" || follow != "" || s.Column == "done" {
			if s.Column != "done" || s.Reviewer != actor || strings.TrimSpace(cleanup) == "" || strings.TrimSpace(follow) == "" {
				return fmt.Errorf("after sprint end the reviewer must record --cleanup and --follow-up")
			}
			for _, c := range s.Thread {
				if c.Author == actor && strings.HasPrefix(c.Body, "Supervisor cleanup: ") {
					return nil
				}
			}
			store, err := todopkg.UserStore(todopkg.DefaultOwner)
			if err != nil {
				return err
			}
			title := "Supervisor follow-up for sprint " + n + " (" + s.UUID + ")"
			rows, err := store.List()
			if err != nil {
				return err
			}
			var ref string
			for _, it := range rows {
				if it.Title == title {
					ref = it.ID
					break
				}
			}
			if ref == "" {
				it, err := todopkg.Add(store, title, follow, "p2", nil, "", "")
				if err != nil {
					return err
				}
				ref = it.ID
			}
			return run("comment", n, "--kind", "review", "-m", "Supervisor cleanup: "+cleanup+"\nFollow-up: todo:"+ref)
		}
		if !resume {
			if strings.TrimSpace(trims) == "" || strings.TrimSpace(estimate) == "" || strings.TrimSpace(brief) == "" {
				return fmt.Errorf("record --trims, --estimate with measured basis and --brief before dispatch")
			}
			if _, err := sprintPoolBand("band:" + band); err != nil {
				return err
			}
			if s.PoolLease != "" || s.Reviewer != "" && (s.Reviewer != actor || s.Lease == nil || s.Lease.Holder != actor) {
				return fmt.Errorf("already dispatched; use --resume")
			}
			if err := run("take", n, "--owner", actor); err != nil {
				return err
			}
			if s.Column == "backlog" {
				if err := run("move", n, "doing"); err != nil {
					return err
				}
			}
			if err := run("comment", n, "--kind", "decision", "-m", "Plan trims: "+trims+"\nEstimate: "+estimate); err != nil {
				return err
			}
			message := fmt.Sprintf("Take sprint %s. %s Submit with evidence, confirm cleanup and hand back with bashy sprint handoff %s --to %s -m 'delivery and gaps'. Reviewer retains acceptance and end.", n, brief, n, actor)
			if err := run("handoff", n, "--to", "band:"+band, "--reviewer", actor, "-m", message); err != nil {
				return err
			}
			q, err = loadWeaveQueue(dir)
			if err != nil {
				return err
			}
			s = findWeaveStory(q, id)
		}
		if s == nil || s.Reviewer != actor {
			return fmt.Errorf("no matching reviewer")
		}
		manager, start := supervisorDispatch(s, actor)
		if manager == "" || start.IsZero() {
			return fmt.Errorf("no manager handoff found")
		}
		if err := run("wait", n, "--for", "handback", "--from", manager, "--to", actor, "--since", start.Format(time.RFC3339Nano), "--timeout", timeout.String()); err != nil {
			return err
		}
		if err := run("take", n, "--owner", actor); err != nil {
			return err
		}
		fmt.Fprintln(cmd.OutOrStdout(), "Handback verified. Follow the supervisor skill for independent review, acceptance, end and cleanup.")
		return nil
	}}
	f := cmd.Flags()
	f.StringVar(&cleanup, "cleanup", "", "after end, record verified cleanup, delivery, gaps and pending decisions")
	f.StringVar(&follow, "follow-up", "", "grouped nonblocking findings for one follow-up todo")
	f.StringVar(&trims, "trims", "", "changes made at source")
	f.StringVar(&estimate, "estimate", "", "duration, measured basis and assumptions")
	f.StringVar(&brief, "brief", "", "reviewed manager brief")
	f.StringVar(&band, "band", "L4", "manager band")
	f.BoolVar(&resume, "resume", false, "resume waiting without dispatching again")
	f.DurationVar(&timeout, "timeout", 45*time.Minute, "maximum wait per invocation")
	return cmd
}
