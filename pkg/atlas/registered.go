// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

package atlas

import (
	"slices"
	"sort"

	coreatlas "github.com/qiangli/yoke/pkg/core/atlas"
)

const (
	RegisteredExec     = coreatlas.RegisteredExec
	RegisteredDownload = coreatlas.RegisteredDownload
	RegisteredScript   = coreatlas.RegisteredScript
)

type RegisteredSpec = coreatlas.RegisteredSpec

// RegisteredEntry derives the atlas entry for a registered command, the
// way RegistryEntry derives one for a declarative-registry CLI: from data,
// never from a hand-listed table row. The mechanism contributes what it
// knows for certain — an exec'd program spawns a process, a download is
// cached, network-provisioned and self-provisioning — and leaves the
// security effects exactly as the author declared them, because "curated,
// never inferred" holds for a record the operator wrote as much as for one
// bashy shipped. Origin is the exclusive OriginRegistered so every render
// site can tell a registered name from a shipped one.
func RegisteredEntry(s RegisteredSpec) Entry {
	e := Entry{
		Group:    s.Group,
		Tier:     s.Tier,
		Stage:    s.Stage,
		Shape:    NormalizeShape(s.Shape),
		Subclass: SubclassRegistered,
		Origin:   OriginRegistered,
		Posix:    false,
		AliasOf:  s.AliasOf,
		Caps:     append([]string(nil), s.Caps...),
		Effects:  append([]string(nil), s.Effects...),
		OS:       append([]string(nil), s.OS...),
	}
	if e.Group == "" {
		e.Group = GroupShellutils
	}
	if e.Tier == "" {
		e.Tier = TierUserland
	}
	if e.Stage == "" {
		e.Stage = StageCross
	}
	if len(e.OS) == 0 {
		e.OS = OSes()
	}
	switch s.Kind {
	case RegisteredExec:
		e.Caps = append(e.Caps, CapSpawnsProcesses)
	case RegisteredDownload:
		e.Caps = append(e.Caps, CapCached, CapNeedsNetwork, CapSelfProvisioning, CapSpawnsProcesses)
	}
	e.Caps = dedupSorted(e.Caps)
	e.Effects = dedupSorted(e.Effects)
	sort.Strings(e.OS)
	// Reversibility is NEVER inferred from the author's declared effects: a
	// registered record is not a curated atlas row and carries no validated
	// class, so it defaults to the fail-closed worst case. Inferring a weaker
	// class (compensable from a write, readonly from an empty declaration) would
	// let an under-declared or unknown registered command read as safe. A
	// specific invocation's reversibility is established in the D1 action record.
	e.Reversibility = RevIrreversible
	// Likewise the stability tier: a registered record is declared by nobody
	// on the release ladder, so it reports the entry tier, never a promise.
	e.Stability = StabilityExperimental
	return e
}

// RegisteredKinds returns the closed registered-command kind vocabulary.
func RegisteredKinds() []string {
	return []string{RegisteredDownload, RegisteredExec, RegisteredScript}
}

func dedupSorted(in []string) []string {
	out := make([]string, 0, len(in))
	for _, v := range in {
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}
