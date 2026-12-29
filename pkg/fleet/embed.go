package fleet

import (
	"embed"
	"io/fs"
	"strings"

	fleetdata "github.com/dhnt/fleet"
)

// baselineRoot is the prefix every embedded noun directory sits under.
const baselineRoot = "baseline"

// baselineFS is the compiled-in ring-0 fleet: the SEEDS bashy knows about
// with no configuration, no shared catalog, and no cloudbox — a launch
// contract per harness (every one, including the declared-but-not-measured
// ones) plus a default model and agent roster carrying its band pegs and
// reliability ledger. Higher rings may replace it; a marked local overlay
// merges field by field with the next lower entry. Nothing writes to it.
//
// The seeds are DATA, not the mechanism: rod-not-fish binds the Go (no
// vendor knowledge in code, no model name the runtime special-cases), while
// the roster is an initial default an operator overwrites — a same-named
// file in a shared dir on $BASHY_MODELS_PATH / $BASHY_AGENTS_PATH, an org
// overlay pulled by `sync`, or a sparse `bashy model|agent set` overlay in
// the local store all take precedence. Without seeds a process that does not
// inherit the operator's shell exports (a headless worker, a daemon, an ssh
// session, a fresh host) saw an empty fleet, and every band-routed picker —
// `chat --band`, `steward start`, `meet --min-band`, the weave judge floor —
// failed closed. A seed that goes stale is re-pegged by data; an empty ring
// cannot route at all. (Sprint 161 D5 shipped tools only; revised 2026-09-13.)
//
// plans/ of dhnt/fleet holds the subscription seats models bill through (plan.go):
// the operator's seats as of each record's as_of date, with vendor source
// URLs and only known limits. Like the roster they are data a same-named
// local or shared file replaces, and BASHY_FLEET_SEEDS=off drops them.
//
// baseline/services holds the built-in service units (service.go). They are
// launch contracts, not roster data, so BASHY_FLEET_SEEDS=off keeps them.
//
// pkg/fleet/testdata/ring holds the roster the tests resolve against (see
// fleettest.Ring); it is deliberately separate from the shipped seeds so a
// roster edit never rewrites a test expectation.
//
// The tools are the single source of truth for the launch contracts,
// capability priors, and env markers that used to be duplicated across
// pkg/chat, pkg/weave, pkg/capability, and pkg/skills. Third-party tool
// contracts are droppable seeds (BASHY_FLEET_SEEDS=off drops them); only
// first-party builtin tools (ycode/genie) stay mechanism.
//
// The tools, models, agents and plans come from the module github.com/dhnt/fleet;
// the other nouns are in this package. Both appear under baseline/.
var baselineFS = shippedFS{}

//go:embed baseline/services/*.yaml baseline/adapters/*.yaml baseline/infra/*.yaml baseline/rosters/*.yaml
var ownBaselineFS embed.FS

// shippedFS joins the two embedded sources under one baseline/ tree.
type shippedFS struct{}

func (shippedFS) source(name string) (embed.FS, string) {
	if rest, ok := strings.CutPrefix(name, baselineRoot+"/"); ok {
		noun, _, _ := strings.Cut(rest, "/")
		switch noun {
		case dirTools, dirModels, dirAgents, dirPlans:
			return fleetdata.FS, rest
		}
	}
	return ownBaselineFS, name
}

func (s shippedFS) Open(name string) (fs.File, error) {
	src, p := s.source(name)
	return src.Open(p)
}

func (s shippedFS) ReadFile(name string) ([]byte, error) {
	src, p := s.source(name)
	return src.ReadFile(p)
}

func (s shippedFS) ReadDir(name string) ([]fs.DirEntry, error) {
	src, p := s.source(name)
	return src.ReadDir(p)
}
