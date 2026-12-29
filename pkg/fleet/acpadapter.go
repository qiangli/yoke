package fleet

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	corefleet "github.com/qiangli/yoke/pkg/core/fleet"
)

// ACP ADAPTERS — how a tool that does not speak ACP itself gets onto the ACP
// rung anyway, without bashy pretending otherwise.
//
// claude and codex speak their own protocols; the ACP bridges for them are
// separate npm packages (`@agentclientprotocol/claude-agent-acp`,
// `@agentclientprotocol/codex-acp`) that the Zed/JetBrains ACP registry
// distributes. gemini speaks ACP itself behind `--acp`. Either way the process
// launched on the ACP rung is named here, pinned to one release and one
// tarball digest, so the operator can see exactly what runs and where it came
// from. Nothing is vendored: an adapter with a `managed:` block is downloaded and
// checked by bashy on first use; without one the operator installs it, and
// bashy checks that what it finds is the pinned release before driving it.
//
// The same declaration is the tool's ACP-registry entry: ACPRegistryManifest
// renders the registry's own agent.schema.json shape from it, so the manifest
// bashy publishes can never disagree with what bashy launches.

var (
	acpRegistryID = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	semverPin     = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
)

// Validate checks an adapter block is a pin: a registry id, a known source, an
// exact release, a licence, the executable, and a tarball with a well-formed
// sha256 (plus a well-formed sha512 SRI when given). A nil adapter is valid.
func ValidateAdapter(a *ToolACPAdapter, tool string) error {
	if a == nil {
		return nil
	}
	var errs []error
	bad := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf("fleet: tool %q acp_adapter: "+format, append([]any{tool}, args...)...))
	}
	if !acpRegistryID.MatchString(a.ID) {
		bad("id %q is not an ACP-registry id (lowercase, hyphens)", a.ID)
	}
	if a.Source != "npm" {
		bad("source %q is not supported (npm)", a.Source)
	}
	if strings.TrimSpace(a.Package) == "" || strings.Contains(strings.TrimPrefix(a.Package, "@"), "@") {
		bad("package %q must be an unversioned npm package name", a.Package)
	}
	if !semverPin.MatchString(a.Version) {
		bad("version %q is not an X.Y.Z pin", a.Version)
	}
	if strings.TrimSpace(a.License) == "" || strings.TrimSpace(a.LicenseURL) == "" {
		bad("license and license_url are required")
	}
	if strings.TrimSpace(a.Bin) == "" || strings.ContainsAny(a.Bin, " \t") {
		bad("bin %q must be one executable name", a.Bin)
	}
	if strings.TrimSpace(a.Tarball.URL) == "" {
		bad("tarball url is required")
	} else if !strings.Contains(a.Tarball.URL, a.Version) {
		bad("tarball url %q does not name version %s", a.Tarball.URL, a.Version)
	}
	if !hexSHA256.MatchString(a.Tarball.SHA256) {
		bad("tarball sha256 %q is not 64 lowercase hex", a.Tarball.SHA256)
	}
	if sri := a.Tarball.Integrity; sri != "" {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(sri, "sha512-"))
		if !strings.HasPrefix(sri, "sha512-") || err != nil || len(raw) != 64 {
			bad("tarball integrity %q is not a sha512 SRI digest", sri)
		}
	}
	if m := a.Managed; m != nil {
		if err := ValidateManaged(m, tool+" acp_adapter"); err != nil {
			errs = append(errs, err)
		}
		if m.Version != a.Version {
			bad("managed version %q differs from version %q", m.Version, a.Version)
		}
	}
	for _, kv := range a.Env {
		if k, _, ok := strings.Cut(kv, "="); !ok || k == "" {
			bad("env %q is not KEY=VALUE", kv)
		}
	}
	return errors.Join(errs...)
}

// ACPAdapterTool is the adapter as a tool of its own, for the installer.
func ACPAdapterTool(a *ToolACPAdapter) Tool {
	t := Tool{Name: a.ID}
	t.CLI.Binary, t.CLI.Managed = a.Bin, a.Managed
	return t
}

// ValidateACPAdapter checks the tool's adapter pin and that acp_exec runs
// exactly what the pin names: `bin args...`. An acp_exec that drifted from its
// pin would launch one process while the registry manifest advertised another.
func ValidateACPAdapter(t Tool) error {
	a := t.CLI.Launch.ACPAdapter
	if a == nil {
		return nil
	}
	if err := a.Validate(t.Name); err != nil {
		return err
	}
	want := strings.Join(append([]string{a.Bin}, a.Args...), " ")
	if got := strings.Join(strings.Fields(t.CLI.Launch.ACPExec), " "); got != want {
		return fmt.Errorf("fleet: tool %q acp_adapter: acp_exec %q does not run the pinned adapter %q", t.Name, got, want)
	}
	return nil
}

// PackageSpec is the versioned npm spec an installer or npx runs.
func AdapterPackageSpec(a ToolACPAdapter) string { return a.Package + "@" + a.Version }

// ACPRegistryAgent is one agent entry in the ACP registry's agent.schema.json
// shape (agentclientprotocol/registry, registry v1). Field order and names
// follow the schema so the rendered JSON drops straight into the registry.
type ACPRegistryAgent struct {
	ID           string                  `json:"id"`
	Name         string                  `json:"name"`
	Version      string                  `json:"version"`
	Description  string                  `json:"description"`
	Repository   string                  `json:"repository,omitempty"`
	Authors      []string                `json:"authors,omitempty"`
	License      string                  `json:"license,omitempty"`
	LicenseURL   string                  `json:"license_url"`
	Distribution ACPRegistryDistribution `json:"distribution"`
}

// ACPRegistryDistribution carries the launch recipes; bashy pins npm only.
type ACPRegistryDistribution struct {
	NPX *ACPRegistryPackage `json:"npx,omitempty"`
}

// ACPRegistryPackage is the registry's packageDistribution.
type ACPRegistryPackage struct {
	Package string   `json:"package"`
	Args    []string `json:"args,omitempty"`
}

// ACPRegistryIndex is the aggregated registry.schema.json document.
type ACPRegistryIndex struct {
	Version string             `json:"version"`
	Agents  []ACPRegistryAgent `json:"agents"`
}

// ACPRegistryVersion is the registry schema version the manifest targets.
const ACPRegistryVersion = "1.0.0"

// ACPRegistryEntry renders the tool's adapter pin as a registry entry. It
// reports false for a tool with no ACP launch or no adapter pin.
func ACPRegistryEntry(t Tool) (ACPRegistryAgent, bool) {
	a := t.CLI.Launch.ACPAdapter
	if a == nil || strings.TrimSpace(t.CLI.Launch.ACPExec) == "" {
		return ACPRegistryAgent{}, false
	}
	name := a.Name
	if name == "" {
		name = t.Display
	}
	return ACPRegistryAgent{
		ID:          a.ID,
		Name:        name,
		Version:     a.Version,
		Description: a.Description,
		Repository:  a.Repository,
		Authors:     append([]string(nil), a.Authors...),
		License:     a.License,
		LicenseURL:  a.LicenseURL,
		Distribution: ACPRegistryDistribution{NPX: &ACPRegistryPackage{
			Package: a.PackageSpec(),
			Args:    append([]string(nil), a.Args...),
		}},
	}, true
}

// ACPRegistryManifest renders every pinned, valid adapter among tools as one
// registry index, id-sorted, indented, with a trailing newline — the exact
// bytes bashy publishes. Retired tools are included: the adapter pin is a
// fact about the vendor, not about the roster.
func ACPRegistryManifest(tools []Tool) ([]byte, error) {
	idx := ACPRegistryIndex{Version: ACPRegistryVersion, Agents: []ACPRegistryAgent{}}
	for _, t := range tools {
		if err := t.ValidateACPAdapter(); err != nil {
			return nil, err
		}
		if e, ok := ACPRegistryEntry(t); ok {
			idx.Agents = append(idx.Agents, e)
		}
	}
	sort.Slice(idx.Agents, func(i, j int) bool { return idx.Agents[i].ID < idx.Agents[j].ID })
	b, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

type ToolACPAdapter = corefleet.ToolACPAdapter

type ToolACPAdapterTarball = corefleet.ToolACPAdapterTarball

type ToolACPTurns = corefleet.ToolACPTurns
