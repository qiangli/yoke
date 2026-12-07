// Package resourcescmd implements `resources`: report fleet utilization across
// providers (Anthropic, OpenAI, Google, Zhipu, Moonshot, DeepSeek) and bands (L1-L4).
package resourcescmd

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/weavecli"
	"github.com/qiangli/coreutils/tool"
	"github.com/qiangli/yoke/pkg/flagwish"
	"github.com/qiangli/yoke/pkg/resources"
)

var cmd = &tool.Tool{
	Name:     "resources",
	Synopsis: "Report fleet utilization across providers, bands (L1-L4), and the host watcher.",
	Usage:    "resources fleet [--json] | resources budget [MODEL...] [--json] | resources system [--min-free FLOOR] [--json] | resources watch [--once] [--json]",
}

const usageText = "Usage: resources fleet [--json]\n" +
	"       resources budget [MODEL...] [--json]\n" +
	"       resources system [--min-free FLOOR] [--interval DURATION] [--json]\n" +
	"       resources watch [--once] [--interval DURATION] [--json] [--notify]\n"

func init() {
	cmd.Run = run
	tool.Register(cmd)
}

func run(rc *tool.RunContext, args []string) int {
	subargs := args
	switch {
	case len(args) > 0 && args[0] == "fleet":
		subargs = args[1:]
	case len(args) > 0 && args[0] == "budget":
		return runBudget(rc, args[1:])
	case len(args) > 0 && args[0] == "system":
		return runSystem(rc, args[1:])
	case len(args) > 0 && args[0] == "watch":
		return runWatch(rc, args[1:])
	case len(args) > 0 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help"):
		fmt.Fprint(rc.Out, usageText)
		return 0
	}

	fs := tool.NewFlags(cmd.Name)
	asJSON := fs.Bool("json", weavecli.IsAgent(), "emit a bashy-resources-v1 envelope")
	operands, code := flagwish.ParseSub(rc, cmd, args[:len(args)-len(subargs)], fs, subargs)
	if code >= 0 {
		return code
	}
	_ = operands

	fr, err := resources.CollectFleetResources(rc.Ctx)
	if err != nil {
		fmt.Fprintf(rc.Err, "resources fleet: %v\n", err)
		return 1
	}

	if *asJSON {
		b, err := json.MarshalIndent(fr, "", "  ")
		if err != nil {
			fmt.Fprintf(rc.Err, "resources fleet: %v\n", err)
			return 1
		}
		fmt.Fprintln(rc.Out, string(b))
		return 0
	}

	fmt.Fprint(rc.Out, resources.FormatTable(fr))
	return 0
}

// runBudget implements `resources budget`: the READ side of the local LLM
// meter. Budget is enforced on an agent and, until now, invisible to it — an
// agent that cannot see its remaining budget can only be cut off mid-thought,
// never choose to summarise early or hand off. It lands here rather than on a
// new top-level verb because `resources` is already the "what is left on this
// host" noun (see docs/orchestration-verb-consolidation-audit.md: 28
// orchestration verbs, 17 unjustified — bashy stays lean).
func runBudget(rc *tool.RunContext, args []string) int {
	fs := tool.NewFlags(cmd.Name)
	asJSON := fs.Bool("json", weavecli.IsAgent(), "emit a bashy-resources-v1 envelope")
	operands, code := flagwish.ParseSub(rc, cmd, []string{"budget"}, fs, args)
	if code >= 0 {
		return code
	}

	br := resources.CollectBudget(time.Time{}, operands)

	if *asJSON {
		b, err := json.MarshalIndent(br, "", "  ")
		if err != nil {
			fmt.Fprintf(rc.Err, "resources budget: %v\n", err)
			return 1
		}
		fmt.Fprintln(rc.Out, string(b))
		return 0
	}

	fmt.Fprint(rc.Out, resources.FormatBudgetTable(br))
	return 0
}

// runWatch implements `resources watch`: the same engine as the cobra
// `resource watch` front door (pkg/resources.RunWatch) — sample this host's
// resources, alarm on threshold transitions — reached through the tool
// surface so shell users get one spelling either way.
func runWatch(rc *tool.RunContext, args []string) int {
	fs := tool.NewFlags(cmd.Name)
	once := fs.Bool("once", false, "take one sample, emit transitions, save state and exit")
	interval := fs.Duration("interval", time.Minute, "loop interval in continuous mode")
	asJSON := fs.Bool("json", false, "emit events as NDJSON on stdout")
	notify := fs.Bool("notify", false, "also deliver alarms to the bashy inbox")
	recipient := fs.String("recipient", "", "inbox recipient for --notify")
	stateDir := fs.String("state-dir", "", "directory for the watcher state file")
	noRegister := fs.Bool("no-register", false, "skip auto-registering host resources")
	operands, code := flagwish.ParseSub(rc, cmd, []string{"watch"}, fs, args)
	if code >= 0 {
		return code
	}
	_ = operands

	if *interval <= 0 && !*once {
		fmt.Fprintf(rc.Err, "resources watch: --interval must be positive (or pass --once)\n")
		return 2
	}
	rcpt := *recipient
	if rcpt == "" {
		if v := os.Getenv("BASHY_RESOURCE_WATCH_TO"); strings.TrimSpace(v) != "" {
			rcpt = v
		} else {
			rcpt = "operator"
		}
	}
	err := resources.RunWatch(rc.Ctx, resources.WatchOptions{
		Once: *once, Interval: *interval, JSON: *asJSON, Register: !*noRegister,
		NotifyTo: rcpt, NotifyRequested: *notify, StateDir: *stateDir,
	}, rc.Err, rc.Out)
	if err != nil {
		fmt.Fprintf(rc.Err, "resources watch: %v\n", err)
		return 1
	}
	return 0
}

func runSystem(rc *tool.RunContext, args []string) int {
	fs := tool.NewFlags(cmd.Name)
	asJSON := fs.Bool("json", weavecli.IsAgent(), "emit a bashy-resources-v1 envelope")
	interval := fs.Duration("interval", resources.DefaultInterval, "gap between counter samples")
	minFree := fs.String("min-free", "", "fail if free disk space is below floor (e.g. 100G, 10%, 100G,10%)")
	mountFilter := fs.String("mount", "", "mount point to check")
	quiet := fs.BoolP("quiet", "q", false, "suppress output on success")
	operands, code := flagwish.ParseSub(rc, cmd, []string{"system"}, fs, args)
	if code >= 0 {
		return code
	}
	_ = operands

	if *interval < 0 {
		fmt.Fprintf(rc.Err, "resources system: --interval must not be negative\n")
		return 1
	}

	sys, err := resources.Collect(rc.Ctx, resources.Options{Interval: *interval})
	if err != nil {
		fmt.Fprintf(rc.Err, "resources system: %v\n", err)
		return 1
	}

	if *minFree != "" {
		cfg, err := resources.ParseDiskFloor(*minFree)
		if err != nil {
			fmt.Fprintf(rc.Err, "resources system: %v\n", err)
			return 1
		}
		cfg.Mount = *mountFilter
		if err := resources.CheckDiskFloor(sys.Disks, cfg); err != nil {
			fmt.Fprintln(rc.Err, err.Error())
			return 1
		}
		if *quiet {
			return 0
		}
	}

	if *asJSON {
		b, err := json.MarshalIndent(sys, "", "  ")
		if err != nil {
			fmt.Fprintf(rc.Err, "resources system: %v\n", err)
			return 1
		}
		fmt.Fprintln(rc.Out, string(b))
		return 0
	}

	if err := resources.Render(rc.Out, sys); err != nil {
		fmt.Fprintf(rc.Err, "resources system: %v\n", err)
		return 1
	}
	return 0
}
