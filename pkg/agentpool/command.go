package agentpool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"time"

	"github.com/qiangli/yoke/pkg/dispatch"
	"github.com/spf13/cobra"
)

type yoloKey struct{}

// WithYoloFlag preserves the distinction between an omitted flag and --yolo=false.
func WithYoloFlag(cmd *cobra.Command) context.Context {
	ctx := cmd.Context()
	if cmd.Flags().Changed("yolo") {
		enabled, _ := cmd.Flags().GetBool("yolo")
		return context.WithValue(ctx, yoloKey{}, enabled)
	}
	return ctx
}

// Yolo reports the launch policy for this dispatcher pass.
func Yolo(ctx context.Context) bool {
	enabled, _ := ctx.Value(yoloKey{}).(bool)
	return enabled
}

// NewCommand opens a fresh host and quota snapshot on each dispatcher tick.
func NewCommand(open func(context.Context) (*Pool, error)) *cobra.Command {
	pool := &cobra.Command{Use: "pool", Short: "Inspect and maintain the local outpost's warm agent sessions", Long: `Configure $BASHY_HOME/fleet/pool/settings.json. Only named bindings
are enabled. Vendors are keyed by tool. CPU is measured in free cores.

By default no instance is kept warm (min 0, max 1 per vendor): a lease
starts one on demand and release stops it. An outpost that runs the pool
as a service sets min and max per vendor to keep instances warm.

Example service settings; total and the sizes below are the defaults
{"bindings":["worker"],"vendors":{"tool":{"min":1,"max":3}},"total":8,
 "memory_bytes":536870912,"disk_bytes":268435456,"cpu":0.25}

Folder trust and unattended approvals are off by default. Set "yolo": true
in settings.json or use bashy fleet pool reconcile --yolo or bashy sprint
handoff --to band:L4 --yolo. Each tool uses its own catalog flags and trust
settings. Unattended callers are refused a lease without --yolo unless the
pool setting enables it. An explicit --yolo=false overrides the setting.

Lease a live session with lease, by member or by band, and end it with
release. A member holds one lease by name; its session is fresh each time.

Use reconcile --watch for periodic idle probes and replenishment.
Status reads the inventory without launching or probing agents.`}
	var asJSON, watch bool
	var interval time.Duration
	pool.PersistentFlags().BoolVar(&asJSON, "json", false, "emit the inventory as JSON")
	status := &cobra.Command{Use: "status", Short: "Read the last inventory and current caps", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		p, err := open(cmd.Context())
		if err != nil {
			return err
		}
		s, err := p.load()
		if err != nil {
			return err
		}
		return render(cmd.OutOrStdout(), s, asJSON)
	}}
	reconcile := &cobra.Command{Use: "reconcile", Short: "Run the dispatcher to probe, resize and replenish the pool", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if interval <= 0 {
			return errors.New("pool interval must be positive")
		}
		ctx := WithYoloFlag(cmd)
		for {
			p, err := open(ctx)
			if err != nil {
				return err
			}
			s, err := p.Reconcile(ctx)
			if printErr := render(cmd.OutOrStdout(), s, asJSON); printErr != nil {
				return printErr
			}
			if !watch {
				return err
			}
			if err != nil {
				fmt.Fprintln(cmd.ErrOrStderr(), err)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(interval):
			}
		}
	}}
	reconcile.Flags().Bool("yolo", false, "trust the launch folder and allow unattended tool approvals for this call")
	reconcile.Flags().BoolVar(&watch, "watch", false, "repeat while the dispatcher is running")
	reconcile.Flags().DurationVar(&interval, "interval", time.Minute, "delay between dispatcher passes")
	bind := &cobra.Command{Use: "bind AGENT", Short: "Enable an existing agent binding in the local pool", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		p, err := open(cmd.Context())
		if err != nil {
			return err
		}
		name := args[0]
		if !slices.ContainsFunc(p.Agents, func(a dispatch.Agent) bool { return a.Name == name }) {
			return fmt.Errorf("no active steerable binding %q; choose one with bashy agent list", name)
		}
		_, err = p.update(cmd.Context(), func(s *Status) error {
			cfg := s.settings
			if slices.Contains(cfg.Bindings, name) {
				return nil
			}
			cfg.Bindings = append(cfg.Bindings, name)
			return p.writeJSON("settings.json", cfg)
		})
		return err
	}}
	pool.AddCommand(bind, status, reconcile, newLeaseCommand(open), newReleaseCommand(open))
	return pool
}

func render(out io.Writer, s Status, asJSON bool) error {
	// A lease token releases a session. Only the caller that leased it, and
	// the private inventory file, hold it.
	s.Sessions = slices.Clone(s.Sessions)
	for i := range s.Sessions {
		s.Sessions[i].Lease = ""
	}
	if asJSON {
		return json.NewEncoder(out).Encode(s)
	}
	fmt.Fprintf(out, "pool %d/%d %s\n", len(s.Sessions), s.Total, s.Pressure)
	for _, v := range slices.Sorted(maps.Keys(s.Vendors)) {
		b := s.Vendors[v]
		fmt.Fprintf(out, "%s %d instances min=%d max=%d\n", v, s.count(v), b.Min, b.Max)
	}
	for _, x := range s.Sessions {
		role := ""
		if x.State == "leased" && x.Request != nil {
			role = " " + x.Request.Role
		}
		fmt.Fprintf(out, "%s %s %s:%s L%d %s%s\n", x.ID, x.Agent.Name, x.Agent.Tool, x.Agent.Model, x.Agent.Band, x.State, role)
	}
	for _, id := range slices.Sorted(maps.Keys(s.Venue)) {
		fmt.Fprintf(out, "%s venue %s\n", id, s.Venue[id])
	}
	return nil
}
