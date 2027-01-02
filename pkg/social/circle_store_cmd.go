package social

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/qiangli/yoke/pkg/feed/rclonestore"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/feed/gitstore"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/spf13/cobra"
)

// CircleStore describes a circle's configured backing store.
type CircleStore struct {
	Circle    string `json:"circle"`
	Kind      string `json:"kind"`
	Address   string `json:"address"`
	HubLinked bool   `json:"hub_linked"`
	DeployKey bool   `json:"deploy_key"`
}

// NewCircleStoreCmd constructs the `store` subcommand tree for setting,
// showing, verifying and unlinking a circle's backing store. Bashy mounts it
// under the existing `member` command group (`bashy member store ...`).
func NewCircleStoreCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "store",
		Short:         "Set, show, verify or unlink a circle's backing store",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.CompletionOptions.DisableDefaultCmd = true
	root.PersistentFlags().String("master", "", "hub URL")
	root.PersistentFlags().String("token", "", "owner credential")
	root.PersistentFlags().Bool("json", false, "machine-readable output")
	root.PersistentFlags().Bool("dry-run", false, "print the action without applying it")

	readClient := func(cmd *cobra.Command, fix string) (*Client, error) {
		ctx := cmd.Context()
		if ctx == nil {
			ctx = context.Background()
		}
		master := storeFlagString(cmd, "master")
		token := storeFlagString(cmd, "token")
		if storeFlagChanged(cmd, "account") {
			acct := storeFlagString(cmd, "account")
			_, base, cred, err := fleet.ResolveAccountSelection(ctx, acct, master, token)
			if err != nil {
				return nil, storageCheckError("credential", fix, sanitizeStoreText(err.Error()))
			}
			return &Client{BaseURL: base, Token: cred}, nil
		}
		base, cred, paired := fleet.ResolveSocialAccount(master, token)
		if cred == "" {
			return nil, storageCheckError("credential", "bashy login, then "+fix, errors.New("no hub credential configured"))
		}
		return &Client{BaseURL: base, Token: cred, paired: paired}, nil
	}

	writeClient := func(cmd *cobra.Command, circle, setFix string) (*Client, error) {
		if storeFlagChanged(cmd, "owner-secret") && storeFlagChanged(cmd, "token") {
			return nil, storageCheckError("credential", setFix+" (pass --owner-secret NAME or --token, not both)",
				fmt.Errorf("--owner-secret and --token were both supplied for circle %q", circle))
		}
		if storeFlagChanged(cmd, "owner-secret") && storeFlagChanged(cmd, "account") {
			return nil, storageCheckError("credential", setFix+" (pass --owner-secret NAME or --account, not both)",
				fmt.Errorf("--owner-secret and --account were both supplied for circle %q", circle))
		}
		dryRun := storeFlagBool(cmd, "dry-run")
		if !storeFlagChanged(cmd, "owner-secret") {
			if dryRun {
				return nil, nil
			}
			return readClient(cmd, setFix)
		}
		name := storeFlagString(cmd, "owner-secret")
		if strings.TrimSpace(name) == "" {
			return nil, storageCheckError("credential", "bashy secret list, then "+setFix+" --owner-secret NAME",
				errors.New("--owner-secret requires a non-empty bashy secret name"))
		}
		if dryRun {
			return nil, nil
		}
		ctx := cmd.Context()
		if ctx == nil {
			ctx = context.Background()
		}
		c, err := ownerProfileClient(ctx, storeFlagString(cmd, "master"), name)
		if err != nil {
			return nil, ownerSecretClientError(setFix, err)
		}
		return c, nil
	}

	var setKind, setAddress string
	var create bool
	set := &cobra.Command{
		Use:   "set CIRCLE",
		Short: "Set a circle's backing store",
		Long: "Verify and set a circle's backing store (one repository or folder per circle).\n\n" +
			"Store kinds are git, drive and dhnt:\n" +
			"  git    credential-free HTTPS Git remote URL (GitHub, GitLab, self-hosted or outpost-hosted; 'github' is an alias; default for Git URLs)\n" +
			"  drive  rclone address rclone:<remote>:<path> (presets include gdrive, onedrive, dropbox, s3, webdav; story 9e31b467)\n" +
			"  dhnt   default dhnt store, no --address needed (story 6457c353)\n\n" +
			"Today only --kind git is available.",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				return nil
			}
			verb := circleStoreVerb(cmd)
			return fmt.Errorf("[%s] circle name is required (got %d arguments); use %s set CIRCLE --kind git --address HTTPS_URL",
				StorageMissing, len(args), verb)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			verb := circleStoreVerb(cmd)
			circle := args[0]
			if err := checkStoreCircle(circle); err != nil {
				return err
			}
			setFix := circleStoreSetFix(verb, circle)
			kind, err := resolveCircleStoreKind(circle, setKind, setAddress, setFix)
			if err != nil {
				return err
			}
			if !ValidCircleStorageAddress(setAddress) {
				return storageCheckError("address", setFix, fmt.Errorf("set --address to a credential-free HTTPS Git repository URL"))
			}
			if isGitHubHost(setAddress) && newGitHubStorage(setAddress) == nil {
				return storageCheckError("address", setFix, fmt.Errorf("set --address to a credential-free HTTPS GitHub repository URL (https://github.com/OWNER/REPO.git)"))
			}

			namedOwner := storeFlagChanged(cmd, "owner-secret")
			dryRun := storeFlagBool(cmd, "dry-run")
			asJSON := storeFlagBool(cmd, "json")

			c, err := writeClient(cmd, circle, setFix)
			if err != nil {
				return err
			}

			notice := circleStorageNotice
			if circle == OutpostStorageCircle {
				notice = "This outpost repository is reserved for the owner."
			}
			if dryRun {
				_, err := fmt.Fprintf(cmd.OutOrStdout(), "Would set %s store (%s) at %s\n%s\n", circle, kind, setAddress, notice)
				return err
			}

			baseCtx := cmd.Context()
			if baseCtx == nil {
				baseCtx = context.Background()
			}
			ctx, cancel := context.WithTimeout(baseCtx, 60*time.Second)
			defer cancel()

			retry := fmt.Sprintf("%s set %s --kind %s --address %s", verb, quoteStorageArg(circle), kind, quoteStorageArg(setAddress))
			if create {
				retry += " --create"
			}
			if namedOwner {
				retry += " --owner-secret " + quoteStorageArg(storeFlagString(cmd, "owner-secret"))
			}

			p, err := c.GetSelf(ctx)
			if err != nil {
				if namedOwner {
					err = ownerCircleStoreError("read circle store", err)
				} else {
					err = sanitizeStoreError(err)
				}
				return storageCheckError("credential", retry, err)
			}
			msgs := circleStoreMessages(verb, retry)
			if err := changeCircleStorageWith(&p, circle, setAddress, msgs); err != nil {
				return err
			}

			verifyFix := fmt.Sprintf("%s verify %s", verb, quoteStorageArg(circle))
			ownerShareFix := fmt.Sprintf("%s set %s --kind git --address HTTPS_URL", verb, quoteStorageArg(OutpostStorageCircle))
			// As for profile storage set: setup passes no delay.
			checkCtx, fetched, err := guardStoreCheck(ctx, setAddress, true)
			if err != nil {
				return storageCheckError("address", gitstore.VerifyCommand(setAddress), err)
			}
			report, repo, err := checkCircleStoreWith(checkCtx, setAddress, create, true, nil, "", circle == OutpostStorageCircle, storageProbeFixes{
				verify:        verifyFix,
				addressHelp:   setFix,
				credential:    retry,
				ownerShareFix: ownerShareFix,
				allowHostGH:   true,
			})
			fetched(report)
			logCircleStoreTestOverride(cmd.ErrOrStderr(), report)
			if err != nil {
				return err
			}
			// The owner circle holds the owner's own outposts, which reach the
			// repository directly with the owner's credential. The hub forwarder
			// serves members without a store account, and the hub reserves the
			// owner audience, so the owner store is never linked to the hub.
			if repo != nil && circle == OutpostStorageCircle {
				report.Protect = repo.protect(ctx, report.Branch)
			} else if repo != nil {
				report.Protect = repo.protect(ctx, report.Branch)
				repo.fix = retry
				linked, err := c.linkCircleStore(ctx, circle, kind, setAddress)
				if err != nil {
					if namedOwner {
						err = ownerCircleStoreError("link circle store", err)
					}
					return hubCircleStoreError("hub store link", retry, err, namedOwner)
				}
				if err := repo.installWriteDeployKey(ctx, linked.Title, linked.PublicKey); err != nil {
					return err
				}
				if err := c.verifyCircleStore(ctx, circle); err != nil {
					if namedOwner {
						err = ownerCircleStoreError("verify circle store", err)
					}
					return hubCircleStoreError("hub store probe", retry, err, namedOwner)
				}
				tr := true
				report.HubLinked = &tr
				report.DeployKey = &tr
				report.HubVerified = &tr
			} else {
				report.Protect = "unavailable from this provider"
			}
			_, err = c.updateSelf(ctx, func(p *Profile) error {
				return changeCircleStorageWith(p, circle, setAddress, msgs)
			})
			if err != nil {
				if namedOwner {
					err = ownerCircleStoreError("save circle store", err)
				} else {
					err = sanitizeStoreError(err)
				}
				return storageCheckError("circle store", retry, err)
			}
			report.Circle = circle
			report.Kind = kind
			report.Notice = notice
			return emitStorageReport(cmd.OutOrStdout(), asJSON, report)
		},
	}
	set.Flags().StringVar(&setKind, "kind", "", "backing store kind: git, drive or dhnt ('github' is an alias of git; defaults to git for Git URLs)")
	set.Flags().StringVar(&setAddress, "address", "", "store address: credential-free HTTPS Git URL for git, or rclone:<remote>:<path> for drive (omitted for dhnt)")
	set.Flags().String("owner-secret", "", "bashy secret name holding an owner credential")
	set.Flags().BoolVar(&create, "create", false, "create a private GitHub repository if the credential owns the account and the repository is missing")

	show := &cobra.Command{
		Use:   "show [CIRCLE]",
		Short: "Show configured circle backing stores",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) <= 1 {
				return nil
			}
			verb := circleStoreVerb(cmd)
			return fmt.Errorf("[%s] expected at most one circle name (got %d arguments); use %s show [CIRCLE] --json",
				StorageMissing, len(args), verb)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			verb := circleStoreVerb(cmd)
			asJSON := storeFlagBool(cmd, "json")
			if len(args) == 1 {
				if err := checkStoreCircle(args[0]); err != nil {
					return err
				}
			}
			showFix := verb + " show"
			if len(args) == 1 {
				showFix += " " + quoteStorageArg(args[0])
			}
			c, err := readClient(cmd, showFix)
			if err != nil {
				return err
			}
			baseCtx := cmd.Context()
			if baseCtx == nil {
				baseCtx = context.Background()
			}
			ctx, cancel := context.WithTimeout(baseCtx, 60*time.Second)
			defer cancel()
			p, err := c.GetSelf(ctx)
			if err != nil {
				return storageCheckError("credential", showFix, sanitizeStoreError(err))
			}
			if len(args) == 1 {
				circle := args[0]
				msgs := circleStoreMessages(verb, circleStoreSetFix(verb, circle))
				address, err := ownCircleStorage(p, circle, msgs)
				if err != nil {
					return err
				}
				row, err := buildCircleStoreRow(ctx, c, circle, address, showFix)
				if err != nil {
					return err
				}
				if asJSON {
					return json.NewEncoder(cmd.OutOrStdout()).Encode(row)
				}
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\thub_linked=%t\tdeploy_key=%t\n",
					row.Circle, row.Kind, row.Address, row.HubLinked, row.DeployKey)
				return err
			}

			rows := []CircleStore{}
			for _, circle := range SortedAudiences(p.Cards) {
				if circle == PublicAudience || len(taggedStorageLinks(p.Cards[circle])) == 0 {
					continue
				}
				msgs := circleStoreMessages(verb, circleStoreSetFix(verb, circle))
				address, err := ownCircleStorage(p, circle, msgs)
				if err != nil {
					if p.Visibility == VisibilityPrivate && circle != OutpostStorageCircle {
						continue
					}
					return err
				}
				row, err := buildCircleStoreRow(ctx, c, circle, address, showFix)
				if err != nil {
					return err
				}
				rows = append(rows, row)
			}
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"stores": rows})
			}
			for _, row := range rows {
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\thub_linked=%t\tdeploy_key=%t\n",
					row.Circle, row.Kind, row.Address, row.HubLinked, row.DeployKey); err != nil {
					return err
				}
			}
			return nil
		},
	}

	var verifyWrite bool
	var file, readers string
	verify := &cobra.Command{
		Use:   "verify CIRCLE",
		Short: "Verify a circle's backing store",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				return nil
			}
			verb := circleStoreVerb(cmd)
			return fmt.Errorf("[%s] circle name is required (got %d arguments); use %s verify CIRCLE",
				StorageMissing, len(args), verb)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			verb := circleStoreVerb(cmd)
			circle := args[0]
			if err := checkStoreCircle(circle); err != nil {
				return err
			}
			if storeFlagBool(cmd, "dry-run") {
				_, err := fmt.Fprintf(cmd.OutOrStdout(), "Would verify %s store\n", circle)
				return err
			}
			verifyFix := fmt.Sprintf("%s verify %s", verb, quoteStorageArg(circle))
			c, err := readClient(cmd, verifyFix)
			if err != nil {
				return err
			}
			baseCtx := cmd.Context()
			if baseCtx == nil {
				baseCtx = context.Background()
			}
			ctx, cancel := context.WithTimeout(baseCtx, 60*time.Second)
			defer cancel()
			p, err := c.GetSelf(ctx)
			if err != nil {
				return storageCheckError("credential", verifyFix, sanitizeStoreError(err))
			}
			setFix := circleStoreSetFix(verb, circle)
			address, err := ownCircleStorage(p, circle, circleStoreMessages(verb, setFix))
			if err != nil {
				return err
			}
			if isGitHubHost(address) && newGitHubStorage(address) == nil {
				return storageCheckError("address", setFix, fmt.Errorf("invalid GitHub repository URL; set --address to https://github.com/OWNER/REPO.git"))
			}

			ownerOnly := circle == OutpostStorageCircle
			retry := verifyFix
			if verifyWrite {
				retry += " --write"
			}
			if file != "" {
				retry += " --file " + quoteStorageArg(file)
			}
			if readers != "" {
				retry += " --reader " + quoteStorageArg(readers)
			}
			expected := strings.FieldsFunc(readers, func(r rune) bool { return r == ',' })
			ownerShareFix := fmt.Sprintf("%s verify %s", verb, quoteStorageArg(OutpostStorageCircle))
			// The deliberate check: a person passes the delay, an agent does not.
			checkCtx, fetched, err := guardStoreCheck(ctx, address, principal.ResolveCaller().IsAgent())
			if err != nil {
				return storageCheckError("address", retry, err)
			}
			report, repo, err := checkCircleStoreWith(checkCtx, address, false, verifyWrite, expected, file, ownerOnly, storageProbeFixes{
				verify:        verifyFix,
				addressHelp:   setFix,
				credential:    retry,
				ownerShareFix: ownerShareFix,
				allowHostGH:   true,
			})
			fetched(report)
			logCircleStoreTestOverride(cmd.ErrOrStderr(), report)
			if err != nil {
				return err
			}
			if repo != nil && circle != OutpostStorageCircle { // the owner store is never hub-linked (see set)
				setSpecificFix := fmt.Sprintf("%s set %s --kind git --address %s", verb, quoteStorageArg(circle), quoteStorageArg(address))
				if err := c.verifyCircleStore(ctx, circle); err != nil {
					if IsNotFound(err) {
						return storageCheckError("hub store probe", setSpecificFix, fmt.Errorf("circle %q store is not linked on the hub", circle))
					}
					return hubCircleStoreError("hub store probe", setSpecificFix, err, false)
				}
				tr := true
				report.HubLinked = &tr
				report.HubVerified = &tr
				report.DeployKey = &tr
			}
			report.Circle = circle
			report.Kind = circleStoreKind(address)
			asJSON := storeFlagBool(cmd, "json")
			if err := emitStorageReport(cmd.OutOrStdout(), asJSON, report); err != nil {
				return err
			}
			if report.Share != "verified" && (repo != nil || len(expected) != 0) {
				return storageCheckError("share list", verifyFix, fmt.Errorf("%s; check the repository's access settings and use a provider credential with access to the share list", report.Share))
			}
			return nil
		},
	}
	verify.Flags().StringVar(&file, "file", "", "diagnose a refused message file without printing its body")
	verify.Flags().BoolVar(&verifyWrite, "write", false, "verify push with an empty commit on the message branch")
	verify.Flags().StringVar(&readers, "reader", "", "comma-separated provider logins expected to have read access")

	unlink := &cobra.Command{
		Use:   "unlink CIRCLE",
		Short: "Unlink a circle's store from the hub and remove its deploy key",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				return nil
			}
			verb := circleStoreVerb(cmd)
			return fmt.Errorf("[%s] circle name is required (got %d arguments); use %s unlink CIRCLE",
				StorageMissing, len(args), verb)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			verb := circleStoreVerb(cmd)
			circle := args[0]
			if err := checkStoreCircle(circle); err != nil {
				return err
			}
			unlinkFix := fmt.Sprintf("%s unlink %s", verb, quoteStorageArg(circle))
			namedOwner := storeFlagChanged(cmd, "owner-secret")
			dryRun := storeFlagBool(cmd, "dry-run")
			asJSON := storeFlagBool(cmd, "json")

			c, err := writeClient(cmd, circle, unlinkFix)
			if err != nil {
				return err
			}
			if dryRun {
				_, err := fmt.Fprintf(cmd.OutOrStdout(), "Would unlink %s store\n", circle)
				return err
			}

			baseCtx := cmd.Context()
			if baseCtx == nil {
				baseCtx = context.Background()
			}
			ctx, cancel := context.WithTimeout(baseCtx, 60*time.Second)
			defer cancel()

			retry := unlinkFix
			if namedOwner {
				retry += " --owner-secret " + quoteStorageArg(storeFlagString(cmd, "owner-secret"))
			}

			p, err := c.GetSelf(ctx)
			if err != nil {
				if namedOwner {
					err = ownerCircleStoreError("read circle store", err)
				} else {
					err = sanitizeStoreError(err)
				}
				return storageCheckError("credential", retry, err)
			}
			setFix := circleStoreSetFix(verb, circle)
			msgs := circleStoreMessages(verb, setFix)
			address, addrErr := ownCircleStorage(p, circle, msgs)

			var hubRec hubCircleStore
			var hubLinked bool
			var hubErr error
			if circle != OutpostStorageCircle {
				hubRec, hubLinked, hubErr = c.getCircleStore(ctx, circle)
			}
			if hubErr != nil {
				if namedOwner {
					hubErr = ownerCircleStoreError("read circle store", hubErr)
				}
				return hubCircleStoreError("hub store link", retry, hubErr, namedOwner)
			}
			if addrErr != nil {
				if !hubLinked || hubRec.Address == "" {
					return addrErr
				}
				address = hubRec.Address
			}

			title := "bashy circle " + circle
			if hubLinked && hubRec.Title != "" {
				title = hubRec.Title
			}
			if repo := newGitHubStorage(address); repo != nil {
				tok, err := resolveGitHubToken(ctx, address, true)
				if err != nil {
					return storageCheckError("credential", retry, err)
				}
				repo.token = tok
				repo.fix = retry
				if err := repo.removeDeployKeysByTitle(ctx, title); err != nil {
					return err
				}
			}
			if circle == OutpostStorageCircle {
				// Never linked to the hub (see set); nothing to unlink there.
			} else if err := c.unlinkCircleStore(ctx, circle); err != nil {
				if namedOwner {
					err = ownerCircleStoreError("unlink circle store", err)
				}
				return hubCircleStoreError("hub store link", retry, err, namedOwner)
			}
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{
					"circle":     circle,
					"kind":       circleStoreKind(address),
					"address":    address,
					"unlinked":   true,
					"hub_linked": false,
					"deploy_key": false,
				})
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Unlinked %s store (%s) from hub and removed deploy key\n", circle, address)
			return err
		},
	}
	unlink.Flags().String("owner-secret", "", "bashy secret name holding an owner credential")

	root.AddCommand(set, show, verify, unlink)
	return root
}

func buildCircleStoreRow(ctx context.Context, c *Client, circle, address, showFix string) (CircleStore, error) {
	row := CircleStore{Circle: circle, Kind: circleStoreKind(address), Address: address}
	repo := newGitHubStorage(address)
	if repo == nil || circle == OutpostStorageCircle { // the owner store is never hub-linked (see set)
		return row, nil
	}
	hubRec, linked, err := c.getCircleStore(ctx, circle)
	if err != nil {
		return row, hubCircleStoreError("hub store link", showFix, err, false)
	}
	if linked && (hubRec.Address == "" || sameCircleRepository(hubRec.Address, address)) {
		row.HubLinked = true
	}
	title := "bashy circle " + circle
	var wantKey string
	if row.HubLinked {
		if hubRec.Title != "" {
			title = hubRec.Title
		}
		wantKey = hubRec.PublicKey
	}
	tok, tokErr := resolveGitHubToken(ctx, address, true)
	if tokErr == nil && tok != "" {
		repo.token = tok
		repo.fix = showFix
		hasKey, keyErr := repo.hasWriteDeployKey(ctx, title, wantKey)
		if keyErr != nil {
			return row, keyErr
		}
		row.DeployKey = hasKey
	}
	return row, nil
}

func hubCircleStoreError(step, defaultFix string, err error, namedOwner bool) error {
	if namedOwner {
		return storageCheckError(step, defaultFix, err)
	}
	fix := defaultFix
	var apiErr *APIError
	if errors.As(err, &apiErr) && strings.TrimSpace(apiErr.Fix) != "" {
		fix = strings.ReplaceAll(strings.TrimSpace(apiErr.Fix), "card", "circle store")
	}
	return storageCheckError(step, fix, sanitizeStoreError(err))
}

func circleStoreVerb(cmd *cobra.Command) string {
	for c := cmd; c != nil; c = c.Parent() {
		if c.Name() == "store" && c.Parent() != nil {
			path := c.CommandPath()
			if strings.HasPrefix(path, "bashy ") {
				return path
			}
			return "bashy " + path
		}
	}
	return "bashy member store"
}

func circleStoreSetFix(verb, circle string) string {
	return fmt.Sprintf("%s set %s --kind git --address HTTPS_URL", verb, quoteStorageArg(circle))
}

func checkStoreCircle(circle string) error {
	if validStorageCircle(circle) {
		return nil
	}
	if circle == PublicAudience {
		return fmt.Errorf("[%s] circle %q is public and cannot have a private backing store; choose a circle from bashy member ls or 'owner'",
			StorageMissing, circle)
	}
	return fmt.Errorf("[%s] invalid circle %q (expected 1-32 lowercase letters, digits or hyphens, or 'owner'); choose a circle from bashy member ls",
		StorageMissing, circle)
}

func resolveCircleStoreKind(circle, rawKind, address, setFix string) (string, error) {
	kind := strings.ToLower(strings.TrimSpace(rawKind))
	switch kind {
	case "drive":
		if !rclonestore.ValidAddress(strings.TrimSpace(address)) {
			return "", storageCheckError("address", setFix, fmt.Errorf("--kind drive needs --address rclone:<remote>:<folder> for circle %q (create the remote with bashy rclone config)", circle))
		}
		return "drive", nil
	case "dhnt":
		return "", fmt.Errorf("[%s] circle %q store kind \"dhnt\" is not built yet (dhnt is story 6457c353, drive is story 9e31b467); use %s",
			StorageMissing, circle, setFix)
	case "s3":
		return "", fmt.Errorf("[%s] %q is not a store kind for circle %q: an owner's own S3 is a --kind drive preset (rclone:<remote>:<path>, story 9e31b467); today use %s",
			StorageMissing, strings.TrimSpace(rawKind), circle, setFix)
	case "git", "github":
		if strings.TrimSpace(address) == "" {
			return "", storageCheckError("address", setFix, fmt.Errorf("--address is required for circle %q", circle))
		}
		return "git", nil
	case "":
		if strings.TrimSpace(address) == "" {
			return "", storageCheckError("address", setFix, fmt.Errorf("--address is required for circle %q", circle))
		}
		if isGitURL(address) {
			return "git", nil
		}
		if rclonestore.ValidAddress(strings.TrimSpace(address)) {
			return "drive", nil
		}
		return "", fmt.Errorf("[%s] store --kind is required for circle %q when --address is not a Git URL (--kind defaults to git for Git URLs); use %s",
			StorageMissing, circle, setFix)
	default:
		return "", fmt.Errorf("[%s] unknown store kind %q for circle %q (supported: git, or alias github; planned: drive in story 9e31b467, dhnt in story 6457c353); use %s",
			StorageMissing, rawKind, circle, setFix)
	}
}

func isGitURL(address string) bool {
	trimmed := strings.TrimSpace(address)
	if trimmed == "" {
		return false
	}
	if circleStorageTestAddress(trimmed) {
		return true
	}
	if strings.HasPrefix(trimmed, "git@") && strings.Contains(trimmed, ":") {
		return true
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Hostname() == "" || u.Path == "" || u.Path == "/" {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "https", "http", "git", "ssh":
		return true
	default:
		return false
	}
}

func isGitHubHost(address string) bool {
	u, err := url.Parse(strings.TrimSpace(address))
	return err == nil && strings.EqualFold(strings.TrimSuffix(u.Hostname(), "."), "github.com")
}

func circleStoreKind(address string) string {
	lower := strings.ToLower(strings.TrimSpace(address))
	switch {
	case lower == "" || lower == "dhnt" || strings.HasPrefix(lower, "dhnt:"):
		return "dhnt"
	case strings.HasPrefix(lower, "rclone:"):
		return "drive"
	default:
		return "git"
	}
}

func circleStoreMessages(verb, retrySet string) storageMessages {
	return storageMessages{
		missing: func(circle string) error {
			return fmt.Errorf("[%s] circle %q has no backing store configured; use %s",
				StorageMissing, circle, circleStoreSetFix(verb, circle))
		},
		invalidLink: func(circle string) error {
			return fmt.Errorf("[%s] circle %q has an invalid store configuration; use %s",
				StorageUnreachable, circle, circleStoreSetFix(verb, circle))
		},
		privateErr: func(circle string) error {
			return fmt.Errorf("[%s] circle %q cannot share a backing store while member visibility is private; ask the owner to authorize bashy profile visibility members, then use %s",
				StorageMissing, circle, retrySet)
		},
		duplicateErr: func(circle string) error {
			return fmt.Errorf("[%s] the repository already backs a different circle; choose a separate repository with %s",
				StorageUnreachable, circleStoreSetFix(verb, circle))
		},
		capacityErr: func(circle string, err error) error {
			return fmt.Errorf("[%s] circle %q cannot store that address (%v); shorten the URL or inspect %s show %s --json",
				StorageUnreachable, circle, err, verb, quoteStorageArg(circle))
		},
	}
}

func ownerSecretClientError(setFix string, err error) error {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "could not open bashy secret"):
		return storageCheckError("credential", "bashy secret list, then "+setFix+" --owner-secret NAME",
			errors.New("could not open bashy secret"))
	case strings.Contains(msg, "could not read the owner credential"):
		return storageCheckError("credential", "bashy secret set NAME, then "+setFix+" --owner-secret NAME",
			errors.New("could not read the owner credential from bashy secret"))
	case strings.Contains(msg, "invalid owner hub URL"):
		return storageCheckError("credential", setFix+" --master HTTPS_URL --owner-secret NAME",
			errors.New("invalid hub URL"))
	default:
		return storageCheckError("credential", "bashy secret list, then "+setFix+" --owner-secret NAME",
			errors.New("could not resolve --owner-secret"))
	}
}

func ownerCircleStoreError(op string, err error) error {
	var apiErr *APIError
	var tokenErr *fleet.TokenError
	switch {
	case errors.As(err, &apiErr):
		return fmt.Errorf("circle store: could not %s (HTTP %d)", op, apiErr.Status)
	case errors.As(err, &tokenErr):
		return fmt.Errorf("circle store: could not %s (HTTP %d)", op, tokenErr.Status)
	default:
		return fmt.Errorf("circle store: could not %s", op)
	}
}

func sanitizeStoreError(err error) error {
	if err == nil {
		return nil
	}
	var pending approvalPending
	if errors.As(err, &pending) {
		return err
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return &APIError{Status: apiErr.Status, Code: apiErr.Code, Message: strings.ReplaceAll(apiErr.Message, "card", "circle store")}
	}
	return sanitizeStoreText(err.Error())
}

func sanitizeStoreText(msg string) error {
	msg = strings.TrimPrefix(msg, "profile: ")
	msg = strings.ReplaceAll(msg, "cards", "circle stores")
	msg = strings.ReplaceAll(msg, "card", "circle store")
	return errors.New(msg)
}

func logCircleStoreTestOverride(w io.Writer, report storageReport) {
	if report.TestOverride != "" {
		fmt.Fprintln(w, "circle store: test override active", report.TestOverride)
	}
}

func storeFlagChanged(cmd *cobra.Command, name string) bool {
	for c := cmd; c != nil; c = c.Parent() {
		if f := c.LocalFlags().Lookup(name); f != nil && f.Changed {
			return true
		}
		if f := c.PersistentFlags().Lookup(name); f != nil && f.Changed {
			return true
		}
	}
	return false
}

func storeFlagString(cmd *cobra.Command, name string) string {
	for c := cmd; c != nil; c = c.Parent() {
		if f := c.LocalFlags().Lookup(name); f != nil && f.Changed {
			return f.Value.String()
		}
		if f := c.PersistentFlags().Lookup(name); f != nil && f.Changed {
			return f.Value.String()
		}
	}
	if f := cmd.Flags().Lookup(name); f != nil {
		return f.Value.String()
	}
	return ""
}

func storeFlagBool(cmd *cobra.Command, name string) bool {
	for c := cmd; c != nil; c = c.Parent() {
		if f := c.LocalFlags().Lookup(name); f != nil && f.Changed {
			return f.Value.String() == "true"
		}
		if f := c.PersistentFlags().Lookup(name); f != nil && f.Changed {
			return f.Value.String() == "true"
		}
	}
	v, _ := cmd.Flags().GetBool(name)
	return v
}
