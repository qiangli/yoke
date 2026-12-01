package skills

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/spf13/cobra"
)

var pushName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// newPushCmd builds `skill push DIR...`: the write half of `skill sync`. Each
// skill folder's SKILL.md becomes the token account's skill of that name on the
// control plane, PRIVATE unless --public, so only that account's tokens pull
// it. This is how an account's operational skills (for example a release
// runbook kept in a private repo's skills/ folder) reach any host signed in as
// that account: push once from the repo, `skill sync` everywhere.
//
// Only single-file skills are pushed: a folder with files beside SKILL.md is
// refused rather than published without them.
func newPushCmd() *cobra.Command {
	var cfg fleet.CloudConfig
	var public, dryRun, asJSON bool
	c := &cobra.Command{
		Use:   "push DIR...",
		Short: "Publish skill folders to the control plane as the token account's (private) skills",
		Long: "Publish each skill folder's SKILL.md to the control plane as the token account's skill.\n\n" +
			"Skills are private to that account unless --public; `bashy skill sync` with a token of the same\n" +
			"account pulls them on any host. The token needs skills:write.",
		Args:          cobra.MinimumNArgs(1),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, dirs []string) error {
			type item struct {
				Name, Dir string
				Body      []byte
			}
			var items []item
			for _, dir := range dirs {
				entries, err := os.ReadDir(dir)
				if err != nil {
					return err
				}
				for _, e := range entries {
					if e.Name() != "SKILL.md" && !strings.HasPrefix(e.Name(), ".") {
						return fmt.Errorf("skill push: %s has %s beside SKILL.md; only single-file skills are pushed", dir, e.Name())
					}
				}
				sk, err := loadSkillDir(dir)
				if err != nil {
					return err
				}
				if !pushName.MatchString(sk.Name) {
					return fmt.Errorf("skill push: %s: name %q must be 1-64 chars of [a-z0-9._-]", dir, sk.Name)
				}
				body, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
				if err != nil {
					return err
				}
				items = append(items, item{Name: sk.Name, Dir: dir, Body: body})
			}
			mode := "private"
			if public {
				mode = "public"
			}
			var client fleet.CloudClient
			if !dryRun {
				var err error
				if client, err = cfg.Resolve(); err != nil {
					return err
				}
			}
			var pushed []string
			for _, it := range items {
				if !dryRun {
					if err := client.PutSkill(it.Name, fleet.SkillPush{Content: string(it.Body), Status: "active", Mode: mode}); err != nil {
						return err
					}
				}
				pushed = append(pushed, it.Name)
			}
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"pushed": pushed, "mode": mode, "dry_run": dryRun})
			}
			verb := "pushed"
			if dryRun {
				verb = "dry-run: would push"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "skills: %s %d (%s): %s\n", verb, len(pushed), mode, strings.Join(pushed, ", "))
			return nil
		},
	}
	c.Flags().StringVar(&cfg.URL, "url", "", "control-plane base URL (default $BASHY_CLOUDBOX_URL)")
	c.Flags().StringVar(&cfg.Token, "token", "", "Bearer token with skills:write (default $BASHY_FLEET_TOKEN, else $BASHY_API_KEY)")
	c.Flags().BoolVar(&public, "public", false, "publish to every account (default: private to the token's account)")
	c.Flags().BoolVar(&dryRun, "dry-run", false, "validate and list; call nothing")
	c.Flags().BoolVar(&asJSON, "json", false, "emit JSON")
	return c
}
