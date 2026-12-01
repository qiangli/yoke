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
// The preferred form is a Bash# skill-script: a NAME.bsh whose
// `~~~skill as guide` fence is its SKILL.md. It is pushed whole, and `skill
// sync` unpacks it into SKILL.md plus the runnable NAME.bsh. A plain
// SKILL.md folder is still accepted when it has no other files.
func newPushCmd() *cobra.Command {
	var cfg fleet.CloudConfig
	var public, dryRun, asJSON bool
	c := &cobra.Command{
		Use:   "push (DIR|NAME.bsh)...",
		Short: "Publish Bash# skill-scripts (or SKILL.md folders) as the token account's private skills",
		Long: "Publish each Bash# skill-script (NAME.bsh with a `~~~skill as guide` fence, or a folder holding one)\n" +
			"to the control plane as the token account's skill; `skill sync` unpacks it into SKILL.md + NAME.bsh.\n" +
			"A single-file SKILL.md folder is accepted too.\n\n" +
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
			for _, arg := range dirs {
				name, body, err := pushSource(arg)
				if err != nil {
					return err
				}
				items = append(items, item{Name: name, Dir: arg, Body: body})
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

// pushSource resolves one push argument to the skill name and the bytes to
// publish: a skill-script file, a folder holding one skill-script, or a
// single-file SKILL.md folder.
func pushSource(arg string) (string, []byte, error) {
	script := ""
	if st, err := os.Stat(arg); err != nil {
		return "", nil, err
	} else if !st.IsDir() {
		script = arg
	} else {
		entries, err := os.ReadDir(arg)
		if err != nil {
			return "", nil, err
		}
		var bsh, other []string
		for _, e := range entries {
			switch {
			case strings.HasSuffix(e.Name(), ".bsh"):
				bsh = append(bsh, e.Name())
			case e.Name() != "SKILL.md" && !strings.HasPrefix(e.Name(), "."):
				other = append(other, e.Name())
			}
		}
		switch {
		case len(bsh) == 1:
			script = filepath.Join(arg, bsh[0])
		case len(bsh) > 1:
			return "", nil, fmt.Errorf("skill push: %s holds %d .bsh files; name the skill-script to push", arg, len(bsh))
		case len(other) > 0:
			return "", nil, fmt.Errorf("skill push: %s has %s beside SKILL.md; only single-file skills or Bash# skill-scripts are pushed", arg, other[0])
		}
	}
	if script != "" {
		body, err := os.ReadFile(script)
		if err != nil {
			return "", nil, err
		}
		guide, ok := fleet.SkillScriptGuide(body)
		if !ok {
			return "", nil, fmt.Errorf("skill push: %s has no `~~~skill as guide` fence", script)
		}
		sk, err := ParseFrontmatter(guide)
		if err != nil {
			return "", nil, fmt.Errorf("skill push: %s: %w", script, err)
		}
		name := sk.Name
		if name == "" {
			name = strings.TrimSuffix(filepath.Base(script), ".bsh")
		}
		if !pushName.MatchString(name) {
			return "", nil, fmt.Errorf("skill push: %s: name %q must be 1-64 chars of [a-z0-9._-]", script, name)
		}
		return name, body, nil
	}
	sk, err := loadSkillDir(arg)
	if err != nil {
		return "", nil, err
	}
	if !pushName.MatchString(sk.Name) {
		return "", nil, fmt.Errorf("skill push: %s: name %q must be 1-64 chars of [a-z0-9._-]", arg, sk.Name)
	}
	body, err := os.ReadFile(filepath.Join(arg, "SKILL.md"))
	return sk.Name, body, err
}
