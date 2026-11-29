// Package atlas defines the vocabulary used by registered command records.
package atlas

// Tiers (locked vocabulary — dhnt docs/execution-tiers.md). A tier names a
// command's PRIMARY PURPOSE, never where it may run: `weave` is workplace
// (agent work and collaboration) and `ls` is userland, and both run in a
// container, on a peer or in a pod. Package ownership does not decide the
// tier either — a verb implemented in yoke is classified by what it is for.
// Tier 2 was `workspace` until Sprint 449 (2026-10-17); the word `workspace`
// keeps its filesystem meaning (a weave clone, its paths and persisted fields)
// and is deliberately NOT a tier alias. "account" is the Tessaro front door
// beside the six-tier stack, not a seventh tier (see Tiers).
const (
	TierUserland  = "userland"
	TierWorkplace = "workplace"
	TierSandbox   = "sandbox"
	TierSphere    = "sphere"
	TierCluster   = "cluster"
	TierCloud     = "cloud"
	TierAccount   = "account"
)

// Functional groups (closed vocabulary). "shell" is reserved for the
// builtins, which the embedding shell contributes.
const (
	GroupShell        = "shell"
	GroupFileutils    = "fileutils"
	GroupTextutils    = "textutils"
	GroupShellutils   = "shellutils"
	GroupCodeIntel    = "code-intel"
	GroupNet          = "net"
	GroupOrch         = "orchestration"
	GroupKnowledge    = "knowledge"
	GroupEngines      = "engines"
	GroupForge        = "forge"
	GroupToolchains   = "toolchains"
	GroupStorage      = "storage"
	GroupClusterCloud = "cluster-cloud"
	GroupPlatform     = "platform"
	GroupDiagnostics  = "diagnostics"
	GroupAccount      = "account"
)

// SDLC stages (closed vocabulary). The spine every front-door verb must place
// itself on: plan → code → test → deploy, plus "cross" for the verbs that serve
// every stage (knowledge, identity, diagnostics, the userland itself).
//
// This axis exists to answer ONE question, asked of every new verb before it
// ships: *which stage do you serve that nothing else already does?* bashy's
// agentic surface grew piecemeal until the Code stage had six overlapping verbs
// and the Test stage had none — a hole nobody could see because there was no
// axis on which to see it. A stage is therefore MANDATORY for a verb: addVerb
// panics without one, so a verb that cannot answer the question cannot start the
// binary. That is deliberately harsher than a test: a test can be defaulted
// around (this one was — see the git history of bashy's verbAtlasRecord, which
// invented a valid-looking group/tier for unclassified verbs and so silently
// defeated the very coverage test that was meant to catch them).
const (
	StagePlan   = "plan"   // decide what to build: sprint, meet, kb
	StageCode   = "code"   // build it: weave, chat
	StageTest   = "test"   // decide pass/fail: dag, check, verify
	StageDeploy = "deploy" // ship it: sdlc, cluster/cloud CLIs
	StageCross  = "cross"  // serves every stage: skills, secrets, doctor, the userland
)

// Output shapes describe what a successful command invocation means to an
// output reducer. A verdict reports a decision (and may be silent on success);
// a result reports the answer in its output, so its bytes must be retained.
type OutputShape string

const (
	ShapeVerdict = "verdict"
	ShapeResult  = "result"
)

// Agentic capability flags (closed vocabulary; curated, never inferred —
// absence means unknown, not no).
const (
	CapJSON             = "json"              // structured-output mode (--json or native)
	CapDryRun           = "dry-run"           // participates in the dry-run manifest
	CapDestructive      = "destructive"       // can irreversibly delete/overwrite data
	CapReadOnly         = "read-only"         // never mutates the filesystem
	CapCached           = "cached"            // keeps a persistent on-disk cache
	CapBudget           = "budget"            // token-budget-aware output
	CapNeedsNetwork     = "needs-network"     // requires network beyond first provision
	CapNeedsPairing     = "needs-pairing"     // requires a Tessaro-paired machine/token
	CapSelfProvisioning = "self-provisioning" // download → verify → cache → exec
	CapSpawnsProcesses  = "spawns-processes"  // executes external processes
	CapDaemon           = "daemon"            // starts/manages a long-running service
)

// Security effects (closed vocabulary; curated, never inferred). Unlike the
// capability flags — which describe what a command is FOR — effects describe
// what a command can DO to the machine, the data, or the outside world, from a
// security / privacy / governance lens. Every atlas entry declares at least one
// (EffPure is the explicit "no governed effect" declaration), so classification
// is mandatory: a command with no declared effect fails the coverage ratchet,
// it does not fail open.
//
// The first six mirror the dhnt skill-CNL effect lattice
// (coreutils/pkg/skills → github.com/dhnt/dhnt/skills); the last five are the
// finer distinctions a shell that an agent drives needs to reason about. A
// future policy engine projects this 11-atom set onto the dhnt 6 for skill-cap
// compatibility.
const (
	EffPure    = "pure"    // deterministic, no governed side effect (true, echo, seq)
	EffRead    = "read"    // reads filesystem / host state / input data (privacy surface)
	EffWrite   = "write"   // mutates the filesystem or host state
	EffDestroy = "destroy" // can IRREVERSIBLY lose data (rm, dd, shred)
	EffNet     = "net"     // opens a network connection (egress / exfiltration surface)
	EffExec    = "exec"    // spawns an external process that bashy no longer governs
	EffCred    = "cred"    // reads or writes credentials / secrets
	EffPriv    = "priv"    // changes privilege, ownership, or a security label
	EffRemote  = "remote"  // executes on ANOTHER host (crosses the machine boundary)
	EffPersist = "persist" // leaves something that OUTLIVES the session (cron, daemon, install)
	EffSend    = "send"    // sends a message or publishes content to another party
	EffSpend   = "spend"   // incurs metered cost (paid inference, cloud resources)
)

// Groups returns the closed group vocabulary, sorted.
func Groups() []string {
	return []string{
		GroupAccount, GroupClusterCloud, GroupCodeIntel, GroupDiagnostics,
		GroupEngines, GroupFileutils, GroupForge, GroupKnowledge, GroupNet,
		GroupOrch, GroupPlatform, GroupShell, GroupShellutils, GroupStorage,
		GroupTextutils, GroupToolchains,
	}
}

// Tiers returns the six canonical tiers in stack order (foundation → payoff).
// TierAccount is not among them: the front door is represented separately
// (an entry may carry it, but it is never a seventh tier).
func Tiers() []string {
	return []string{
		TierUserland, TierWorkplace, TierSandbox, TierSphere,
		TierCluster, TierCloud,
	}
}

// Capabilities returns the closed capability vocabulary, sorted.
func Capabilities() []string {
	return []string{
		CapBudget, CapCached, CapDaemon, CapDestructive, CapDryRun,
		CapJSON, CapNeedsNetwork, CapNeedsPairing, CapReadOnly,
		CapSelfProvisioning, CapSpawnsProcesses,
	}
}

// Stages returns the closed SDLC-stage vocabulary, in pipeline order (not
// sorted: the order IS the spine, and reading it out of order loses the point).
func Stages() []string {
	return []string{StagePlan, StageCode, StageTest, StageDeploy, StageCross}
}

// Effects returns the closed security-effect vocabulary, sorted.
func Effects() []string {
	return []string{
		EffCred, EffDestroy, EffExec, EffNet, EffPersist, EffPriv,
		EffPure, EffRead, EffRemote, EffSend, EffSpend, EffWrite,
	}
}

// Platform vocabulary: the three operating systems bashy ships for. A
// command's OS list says where it is SUPPORTED; its Partial list names the
// supported OSes where it runs with a documented gap (a flag or mode that
// errors "not supported on windows"). Portable = full support on all three.
//
// Curated, never inferred — every cmds/ package compiles on every GOOS, so
// build tags prove nothing; the truth is in the *_other.go / *_windows.go
// stubs, and each entry below cites the stub it was read from. Windows is
// the OS where the lists must be believed rather than checked from a mac
// (dhnt docs/windows-crossplatform-uniformity.md), so a change here wants a
// run on a real Windows host, not a green cross-compile.
const (
	OSWindows = "windows"
	OSDarwin  = "darwin"
	OSLinux   = "linux"
)

// OSes returns the platform vocabulary, sorted.
func OSes() []string { return []string{OSDarwin, OSLinux, OSWindows} }

// Registered command kinds — the one thing a registered record's author
// supplies: how the command is implemented.
const (
	RegisteredExec     = "exec"     // an argv template naming an executable the host already has
	RegisteredDownload = "download" // a pinned release binary bashy provisions (binmgr, sha256 in the record)
	RegisteredScript   = "script"   // an inline body run through bashy itself
)

// RegisteredSpec is the atlas-relevant projection of one registered
// command record (bashy's `commands add`). Empty fields take the
// defaults below; the closed vocabularies are the same as every table
// entry's, so a registered command sits in every view beside the shipped
// ones without a special case.
type RegisteredSpec struct {
	Kind    string // exec | download | script
	Group   string // default shellutils
	Tier    string // default userland
	Stage   string // default cross
	Shape   OutputShape
	Caps    []string
	Effects []string // the author's declaration; the mechanism adds nothing here
	OS      []string // default: every platform
	AliasOf string
}
