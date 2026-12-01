package fleet

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/spf13/cobra"
)

// releaseTag is the shape the master accepts for an upgrade target.
var releaseTag = regexp.MustCompile(`^v\d+\.\d+\.\d+([-.][0-9A-Za-z.-]+)?$`)

// SetUpgradeTarget sets a satellite's upgrade target on the master. An empty
// target clears the pin: the satellite then follows the master's release on
// its own (auto updates).
func (c OwnerClient) SetUpgradeTarget(ctx context.Context, id, target string) error {
	return c.request(ctx, "PUT", "/api/v1/satellites/"+url.PathEscape(id)+"/upgrade-target", map[string]string{"target": target}, nil)
}

// NewSatelliteUpgradeCmd builds `satellite upgrade <name|id> --auto|--to TAG`,
// the satellite twin of outpost's update_mode: --auto follows every master
// release with no per-release step; --to pins one release (manual) until the
// owner moves it again.
func NewSatelliteUpgradeCmd() *cobra.Command {
	var master, token, to string
	var auto, dryRun, asJSON bool
	var acct accountFlag
	cmd := &cobra.Command{
		Use:   "upgrade <name|id> (--auto | --to vX.Y.Z)",
		Short: "Auto-update a satellite with the master, or pin it to one release",
		Long: "--auto clears any pin: the satellite follows the master's release on its own (like outpost update_mode auto).\n" +
			"--to vX.Y.Z pins that release (manual); the satellite stays on it until the owner runs upgrade again.",
		Args:          cobra.ExactArgs(1),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if auto == (to != "") {
				return fmt.Errorf("satellite upgrade needs exactly one of --auto or --to vX.Y.Z")
			}
			if to != "" && !releaseTag.MatchString(to) {
				return fmt.Errorf("satellite upgrade: %q is not a release tag (vX.Y.Z)", to)
			}
			key := strings.TrimSpace(args[0])
			client, err := newOwnerClientFor(cmd.Context(), &acct, master, token)
			if err != nil {
				return err
			}
			rows, err := client.Satellites(cmd.Context())
			if err != nil {
				return err
			}
			sat, err := selectSatellite(rows, key)
			if err != nil {
				return err
			}
			mode, shown := "auto", "follows the master release"
			if to != "" {
				mode, shown = "manual", "pinned to "+to
			}
			if !dryRun {
				if err := client.SetUpgradeTarget(cmd.Context(), sat.ID, to); err != nil {
					return err
				}
			}
			if asJSON {
				return writeJSON(cmd.OutOrStdout(), map[string]any{"satellite_id": sat.ID, "name": sat.Name, "update_mode": mode, "target": to, "dry_run": dryRun})
			}
			prefix := ""
			if dryRun {
				prefix = "dry-run: would set "
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s%s: update_mode %s (%s)\n", prefix, orDash(sat.Name), mode, shown)
			return nil
		},
	}
	cmd.Flags().BoolVar(&auto, "auto", false, "follow the master's release automatically (clears any pin)")
	cmd.Flags().StringVar(&to, "to", "", "pin this release tag (manual updates)")
	cmd.Flags().StringVar(&master, "master", "", "master Cloudbox URL")
	cmd.Flags().StringVar(&token, "token", "", "owner Bearer token")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "resolve and print; call nothing")
	cmd.Flags().BoolVar(&asJSON, "json", false, "machine-readable output")
	acct.bind(cmd)
	return cmd
}
