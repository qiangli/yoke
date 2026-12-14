package fleet

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/qiangli/yoke/pkg/binmgr"
)

type upgradeResolver func(context.Context, Tool, string) (binmgr.Tool, error)
type upgradeEnsurer func(context.Context, binmgr.Tool) (string, error)
type upgradeApprover func(context.Context, string, string, string, string, string) error
type upgradeFeedback func(string, []string, int, string, string)

func withUpgradeResolver(f upgradeResolver) Option { return func(c *Config) { c.upgradeResolve = f } }
func withUpgradeEnsure(f upgradeEnsurer) Option    { return func(c *Config) { c.upgradeEnsure = f } }

// WithUpgradeApproval wires the chain-of-command decision API at the binary
// boundary. Fleet cannot import ask because ask's launcher path imports fleet.
func WithUpgradeApproval(f func(context.Context, string, string, string, string, string) error) Option {
	return func(c *Config) { c.upgradeApproval = f }
}

// WithUpgradeFeedback wires the local feedback outbox at the binary boundary.
func WithUpgradeFeedback(f func(string, []string, int, string, string)) Option {
	return func(c *Config) { c.upgradeFeedback = f }
}

// UpgradeResult is the stable data result of tool upgrade and --check.
type UpgradeResult struct {
	Tool           string `json:"tool"`
	Current        string `json:"current"`
	Newest         string `json:"newest"`
	Digest         string `json:"digest,omitempty"`
	CurrentVersion bool   `json:"current_version"`
	Upgraded       bool   `json:"upgraded"`
}

func upgradeDependencies(c *Catalog) (upgradeResolver, upgradeEnsurer, upgradeApprover, upgradeFeedback) {
	resolve := c.cfg.upgradeResolve
	if resolve == nil {
		resolve = resolveManagedUpgrade
	}
	ensure := c.cfg.upgradeEnsure
	if ensure == nil {
		ensure = binmgr.InstallUpgrade
	}
	approve := c.cfg.upgradeApproval
	if approve == nil {
		approve = func(context.Context, string, string, string, string, string) error {
			return fmt.Errorf("fleet: tool upgrade needs the approval chain; run this command through bashy")
		}
	}
	record := c.cfg.upgradeFeedback
	if record == nil {
		record = func(string, []string, int, string, string) {}
	}
	return resolve, ensure, approve, record
}

// resolveManagedUpgrade resolves exactly the platform artifact named by the
// recipe and accepts its digest only from the recipe's checksum-list template.
func resolveManagedUpgrade(ctx context.Context, tool Tool, requested string) (binmgr.Tool, error) {
	m := tool.CLI.Managed
	if m == nil {
		return binmgr.Tool{}, fmt.Errorf("fleet: tool %q has no managed install", tool.Name)
	}
	if strings.TrimSpace(m.Checksums) == "" {
		return binmgr.Tool{}, fmt.Errorf("fleet: tool %q has no checksum template; add checksums: URL_WITH_{version} to its managed recipe", tool.Name)
	}
	if m.Source != "github-release" {
		return binmgr.Tool{}, fmt.Errorf("fleet: tool %q managed source %q cannot resolve releases; add a github-release recipe with checksums:", tool.Name, m.Source)
	}
	platform := binmgr.Platform()
	a, ok := m.Assets[platform]
	if !ok {
		return binmgr.Tool{}, fmt.Errorf("fleet: tool %q has no managed asset for %s", tool.Name, platform)
	}
	u, err := url.Parse(a.URL)
	if err != nil || !strings.EqualFold(u.Host, "github.com") {
		return binmgr.Tool{}, fmt.Errorf("fleet: tool %q asset URL does not name a GitHub release", tool.Name)
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 6 || parts[2] != "releases" || parts[3] != "download" {
		return binmgr.Tool{}, fmt.Errorf("fleet: tool %q asset URL does not name a GitHub release download", tool.Name)
	}
	tagTemplate := parts[4]
	before, after, found := strings.Cut(tagTemplate, "{version}")
	if !found || after != "" {
		return binmgr.Tool{}, fmt.Errorf("fleet: tool %q release tag must end in {version}", tool.Name)
	}
	spec := binmgr.GitHubSpec{
		Name: managedBinaryName(tool), Repo: parts[0] + "/" + parts[1], Version: requested,
		VersionPrefix: before, AssetName: path.Base(u.Path), ChecksumsURL: m.Checksums,
		Member: a.Member, Tree: a.Tree, Entrypoint: a.Entrypoint,
	}
	return binmgr.ResolveGitHub(ctx, spec)
}

func overlayPath(c *Catalog, name string) (string, error) {
	fileName, _, ok := c.LowerEntry(dirTools, name)
	if !ok {
		fileName = name
	}
	return entryPath(c.NounDir(dirTools), fileName)
}

func restoreOverlay(file string, old []byte, existed bool) error {
	if existed {
		return writeEntry(filepath.Dir(file), strings.TrimSuffix(filepath.Base(file), ".yaml"), old)
	} else {
		return os.Remove(file)
	}
}

func liveUpgradeBinding(ctx context.Context, c *Catalog, tool string) error {
	agents, errs := c.Agents()
	if len(errs) != 0 {
		return fmt.Errorf("fleet: resolve live binding for %s: %w", tool, errs[0])
	}
	for _, a := range agents {
		if a.Tool != tool || a.Unavailable != "" || a.CheckRetired(KindAgent, a.Name) != nil {
			continue
		}
		check, wired := c.LiveProbeAgent(ctx, a.Name, 2*time.Minute)
		if !wired {
			return fmt.Errorf("fleet: tool upgrade live verify needs a launcher; run `bashy agent verify --live %s`", a.Name)
		}
		if !check.OK {
			return fmt.Errorf("fleet: upgraded tool %q failed live verify through %s: %s %s", tool, a.Name, check.Reason, check.Detail)
		}
		return nil
	}
	return fmt.Errorf("fleet: tool %q has no live binding; add an agent binding before upgrading it", tool)
}

// UpgradeManagedTool checks or applies one vendor-verified managed-tool release.
func UpgradeManagedTool(ctx context.Context, name, requested string, check bool, opts ...Option) (UpgradeResult, error) {
	c := New(opts...)
	t, ok := c.Tool(name)
	if !ok {
		return UpgradeResult{}, fmt.Errorf("fleet: no tool %q", name)
	}
	if t.CLI.Managed == nil {
		return UpgradeResult{}, fmt.Errorf("fleet: tool %q is not managed", t.Name)
	}
	resolve, ensure, approve, record := upgradeDependencies(c)
	candidate, err := resolve(ctx, t, requested)
	if err != nil {
		return UpgradeResult{}, err
	}
	a, ok := candidate.Assets[binmgr.Platform()]
	if !ok || a.SHA256 == "" {
		return UpgradeResult{}, fmt.Errorf("fleet: tool %q release %s has no verified sha256 for %s", t.Name, candidate.Version, binmgr.Platform())
	}
	result := UpgradeResult{Tool: t.Name, Current: t.CLI.Managed.Version, Newest: candidate.Version, Digest: a.SHA256}
	result.CurrentVersion = result.Current == result.Newest
	if check || result.CurrentVersion {
		return result, nil
	}
	if _, override := ManagedOverride(t, os.Getenv); override {
		return result, fmt.Errorf("fleet: remove the binary override for %s before upgrading the managed pin", t.Name)
	}
	if t.CLI.Managed.Sigstore != nil {
		return result, fmt.Errorf("fleet: %s requires a signed release, cannot upgrade with checksums alone", t.Name)
	}
	undo := "bashy tool rm " + t.Name
	if err := approve(ctx, t.Name, result.Current, result.Newest, result.Digest, undo); err != nil {
		return result, err
	}

	file, err := overlayPath(c, t.Name)
	if err != nil {
		return result, err
	}
	old, readErr := os.ReadFile(file)
	existed := readErr == nil
	if readErr != nil && !os.IsNotExist(readErr) {
		return result, readErr
	}
	m := *t.CLI.Managed
	m.Version = candidate.Version
	m.Assets = make(map[string]ToolManagedAsset, len(t.CLI.Managed.Assets))
	for k, asset := range t.CLI.Managed.Assets {
		m.Assets[k] = asset
	}
	platformAsset := m.Assets[binmgr.Platform()]
	platformAsset.SHA256, platformAsset.SHA512 = a.SHA256, ""
	m.Assets[binmgr.Platform()] = platformAsset
	after := t
	after.CLI.Managed = &m
	if _, err := ensure(ctx, candidate); err != nil {
		return result, fmt.Errorf("fleet: tool %q release %s failed digest-verified fetch: %w", t.Name, candidate.Version, err)
	}
	if err := c.SaveChanged(dirTools, t.Name, t, after, nil); err != nil {
		return result, err
	}
	rollback := func(cause error) (UpgradeResult, error) {
		if err := restoreOverlay(file, old, existed); err != nil {
			return result, fmt.Errorf("%w; restoring %s failed: %v", cause, file, err)
		}
		return result, cause
	}
	verified := New(opts...)
	if err := liveUpgradeBinding(ctx, verified, t.Name); err != nil {
		return rollback(err)
	}
	result.Upgraded = true
	record("tool upgrade", []string{t.Name, "--version", candidate.Version}, 0, "self-heal", fmt.Sprintf("managed tool upgraded from %s to %s with vendor sha256 %s", result.Current, result.Newest, result.Digest))
	return result, nil
}

// UpgradeManagedToolsInUse is the steward's daily pass. A managed tool is in
// use only when its current pin is in bashy's cache; PATH is never consulted.
func UpgradeManagedToolsInUse(ctx context.Context, opts ...Option) []error {
	c := New(opts...)
	tools, parseErrs := c.Tools(true)
	errs := append([]error(nil), parseErrs...)
	for _, t := range tools {
		if t.CLI.Managed == nil {
			continue
		}
		if _, cached := ManagedCached(t); !cached {
			continue
		}
		if _, err := UpgradeManagedTool(ctx, t.Name, "", false, opts...); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

func newToolUpgrade(opts []Option) *cobra.Command {
	var version string
	var check, asJSON bool
	c := &cobra.Command{Use: "upgrade NAME", Short: "Upgrade a managed tool to a vendor-checksummed release", Args: cobra.ExactArgs(1), SilenceUsage: true, SilenceErrors: true}
	c.RunE = func(cmd *cobra.Command, args []string) error {
		result, err := UpgradeManagedTool(cmd.Context(), args[0], version, check, opts...)
		if err != nil {
			return err
		}
		if asJSON {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(result)
		}
		if result.CurrentVersion {
			fmt.Fprintf(cmd.OutOrStdout(), "%s is current at %s\n", result.Tool, result.Current)
			return nil
		}
		if check {
			fmt.Fprintf(cmd.OutOrStdout(), "%s %s -> %s\n", result.Tool, result.Current, result.Newest)
			return nil
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%s upgraded %s -> %s\n", result.Tool, result.Current, result.Newest)
		return nil
	}
	c.Flags().StringVar(&version, "version", "", "upgrade to V instead of the newest release")
	c.Flags().BoolVar(&check, "check", false, "report current and newest without changing anything")
	c.Flags().BoolVar(&asJSON, "json", false, "emit JSON")
	return c
}
