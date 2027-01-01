package src

import (
	"errors"
	"fmt"

	"github.com/qiangli/yoke/pkg/prune"
	"github.com/spf13/cobra"
)

// NewSrcCmd returns the `src` cobra command tree — the host-agnostic entry
// point the embedding shell mounts (e.g. `bashy src`; M1b owns the wiring).
func NewSrcCmd() *cobra.Command { return newSrcCmd() }

func newSrcCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "src",
		Short: "Source provenance: show a command's source, fetch pinned OSS checkouts, check tree integrity",
		Long: `src maps every command to its source and guards the trees it fetches.

  src show <cmd>   print repo, Go package path, class, and release commit
  src fetch [repo] pin $BASHY_HOME/src/<host>/<owner>/<repo> at the release commit (default yoke)
  src fetch NAME --from URL|CHECKOUT [--upstream URL]
                   bring in a repository of your own as a private real clone
  src check        flag working-tree edits under core or protected paths
  src branch <repo> <name>
                   create a topic branch off local (seeded from pristine)
  src status [repo]
                   show branch pins and the pristine|modified|modified-protected state
  src diff <repo> [--base pristine|local]
                   diff the base tip to HEAD
  src diff <app> <a> <b> [--user P]
                   diff one version to another (commits, labels, or base)
  src history <app> [--user P] [--json]
                   list the principal's versions, labels, and review copies
  src preview <app> <rev>
                   check a version out in an isolated workspace
  src name <app> <rev> <label> [--user P]
                   pin a label to a version
  src restore <app> <rev> [--user P]
                   return to a version through a new gated commit
  src undo <app> [--user P]
                   return to the previous active revision, gated
  src offer <app> <rev> [--to P,...|--all]
                   publish a revision as a host offering
  src offers <app> [--user P] [--json]
                   list offerings visible to the principal
  src adopt <app> <offer> [--preview] [--user P]
                   preview or merge and activate an offering
  src decline <app> <offer> [--user P]
                   decline an offering and clear its notice
  src log [repo]   show recent commits
  src pr open <repo> <branch> --title T [--test CMD]
  src pr show <id> | src pr list [--repo R] | src pr merge <id> | src pr close <id>
  src patch export <id>              print the PR's patch to stdout
  src patch apply <repo> <file> [--title T]
                   apply a patch file on a fresh branch and open a PR
  src upgrade <repo> <commit> [--adopt <starter-path>]
				   move pristine to the release commit and rebase local onto it
  src activate <app> <rev> [--principal P]
				   gate, record, and switch P's active revision to <rev>
  src revert <repo> [--apply]
                   reset the local src checkout to pristine (base tip)
  src prune        list stale derived builds; --apply removes them`,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	cmd.CompletionOptions.DisableDefaultCmd = true
	cmd.AddCommand(newShowCmd())
	cmd.AddCommand(newFetchCmd())
	cmd.AddCommand(newCheckCmd())
	cmd.AddCommand(newBranchCmd())
	cmd.AddCommand(newStatusCmd())
	cmd.AddCommand(newDiffCmd())
	cmd.AddCommand(newLogCmd())
	cmd.AddCommand(newPrCmd())
	cmd.AddCommand(newUpstreamCmd())
	cmd.AddCommand(newReleaseCoreCmd())
	cmd.AddCommand(newRepairCmd())
	cmd.AddCommand(newPatchCmd())
	cmd.AddCommand(newUpgradeCmd())
	cmd.AddCommand(newActivateCmd())
	cmd.AddCommand(newHistoryCmd())
	cmd.AddCommand(newPreviewCmd())
	cmd.AddCommand(newNameCmd())
	cmd.AddCommand(newRestoreCmd())
	cmd.AddCommand(newUndoCmd())
	cmd.AddCommand(newReleaseCmd())
	cmd.AddCommand(newReleasesCmd())
	cmd.AddCommand(newVersionCmd())
	cmd.AddCommand(newOfferCmd())
	cmd.AddCommand(newOffersCmd())
	cmd.AddCommand(newAdoptCmd())
	cmd.AddCommand(newDeclineCmd())
	cmd.AddCommand(newRevertCmd())
	cmd.AddCommand(prune.NewNounCommand(Pruner{}))
	return cmd
}

func newShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <cmd>",
		Short: "Show a command's source repo, Go package, class, release commit, and protected parts",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			info, err := Show(args[0])
			if err != nil {
				return err
			}
			var dir string
			if _, ok := allowedRepos[info.Repo]; ok {
				dir, err = ResolveCheckout("", info.Repo)
				if err != nil && !errors.Is(err, errCheckoutMissing) {
					return err
				}
			}
			pkg := info.Package
			if pkg == "" {
				pkg = "(mounted by the embedding shell)"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "command: %s\nrepo: %s\npackage: %s\nclass: %s\ncommit: %s\n",
				info.Command, info.Repo, pkg, info.Class, info.Commit)
			if dir != "" {
				fmt.Fprintf(cmd.OutOrStdout(), "checkout: %s\n", dir)
			}
			if len(info.ProtectedParts) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "protected_parts: (none)")
			} else {
				for _, p := range info.ProtectedParts {
					fmt.Fprintf(cmd.OutOrStdout(), "protected_part: %s:%s\n", p.Repo, p.Path)
				}
			}
			return nil
		},
	}
}

func newFetchCmd() *cobra.Command {
	var from, upstream string
	c := &cobra.Command{
		Use:   "fetch [repo]",
		Short: "Fetch an OSS repo at the release commit, or bring in a repo of your own with --from",
		Long: `fetch pins an OSS sibling at the running binary's release commit:

  src fetch [repo]                 one of the OSS siblings (default yoke)

With --from it brings a repository of your own into the managed src layout as
a real clone that bashy owns, recorded as private:

  src fetch NAME --from URL        clone the remote with your own git credentials
  src fetch NAME --from CHECKOUT   seed the clone from a local checkout (no
                                   network); the upstream is that checkout's
                                   own remote, or --upstream URL

The clone carries the branches pristine (the upstream default-branch tip)
and local. Its remote is named upstream when available. The seed checkout is only read.
Move pristine later with: src upgrade NAME <commit>`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			repo := "yoke"
			if len(args) == 1 {
				repo = args[0]
			}
			var msg string
			var err error
			from = hostPath(from)
			switch {
			case from != "" && len(args) == 0:
				err = fmt.Errorf("src: fetch --from needs the name the tree gets under $BASHY_HOME/src. Fix: bashy src fetch NAME --from %s", from)
			case from != "":
				msg, err = FetchFrom("", repo, from, upstream)
			case upstream != "":
				err = fmt.Errorf("src: --upstream only applies with --from. Fix: bashy src fetch %s --from <url-or-checkout> --upstream %s", repo, upstream)
			default:
				msg, err = fetch("", repo, cmd.ErrOrStderr())
			}
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), msg)
			return nil
		},
	}
	c.Flags().StringVar(&from, "from", "", "URL or local checkout of your own repository to bring in as NAME (recorded as private)")
	c.Flags().StringVar(&upstream, "upstream", "", "with --from CHECKOUT: the real remote URL, when it is not the checkout's own upstream")
	return c
}

func newCheckCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "check",
		Short: "Flag working-tree edits under core or protected paths",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			violations, err := Check("")
			if err != nil {
				return err
			}
			for _, v := range violations {
				fmt.Fprintf(cmd.OutOrStdout(), "VIOLATION %s %s:%s\n", v.Kind, v.Repo, v.Path)
			}
			if len(violations) > 0 {
				return fmt.Errorf("src check: %d violation(s)", len(violations))
			}
			fmt.Fprintln(cmd.OutOrStdout(), "clean")
			return nil
		},
	}
}
