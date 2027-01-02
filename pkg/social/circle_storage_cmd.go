package social

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/feed"
	"github.com/qiangli/yoke/pkg/feed/gitstore"
	"github.com/qiangli/yoke/pkg/feed/rclonestore"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/spf13/cobra"
)

const circleStorageNotice = "Every member of this circle can read every message kept here. Every member of the circle has super admin access to the circle's messages. Include only people you would give that access to."

var probeRcloneCircleStore = rclonestore.Probe

type storageReport struct {
	Circle       string   `json:"circle,omitempty"`
	Kind         string   `json:"kind,omitempty"`
	Address      string   `json:"address"`
	Branch       string   `json:"branch,omitempty"`
	Readers      []string `json:"readers,omitempty"`
	Share        string   `json:"share_list"`
	Push         bool     `json:"push_verified"`
	Pull         bool     `json:"pull_verified"`
	HubLinked    *bool    `json:"hub_linked,omitempty"`
	HubVerified  *bool    `json:"hub_verified,omitempty"`
	DeployKey    *bool    `json:"deploy_key,omitempty"`
	Protect      string   `json:"force_push_protection,omitempty"`
	Notice       string   `json:"notice,omitempty"`
	TestOverride string   `json:"test_override,omitempty"`

	asked, answered bool // git ran; it fetched the store
}

func emitStorageReport(w io.Writer, jsonOutput bool, report storageReport) error {
	if jsonOutput {
		return json.NewEncoder(w).Encode(report)
	}
	var text strings.Builder
	if rclonestore.ValidAddress(report.Address) && report.Circle != "" {
		fmt.Fprintf(&text, "Circle %s store (%s) %s (write, read and delete verified)\n", report.Circle, report.Kind, report.Address)
	} else if rclonestore.ValidAddress(report.Address) {
		fmt.Fprintf(&text, "Storage %s (write, read and delete verified)\n", report.Address)
	} else if report.Circle != "" {
		fmt.Fprintf(&text, "Circle %s store (%s) %s (branch %s, push verified %t, pull verified %t)\n",
			report.Circle, report.Kind, report.Address, report.Branch, report.Push, report.Pull)
	} else {
		fmt.Fprintf(&text, "Storage %s (branch %s, push verified %t, pull verified %t)\n", report.Address, report.Branch, report.Push, report.Pull)
	}
	fmt.Fprintf(&text, "Provider share list: %s\n", report.Share)
	if len(report.Readers) != 0 {
		fmt.Fprintf(&text, "Provider-reported readers: %s\n", strings.Join(report.Readers, ", "))
	}
	if report.Protect != "" {
		fmt.Fprintf(&text, "Force-push protection: %s\n", report.Protect)
	}
	if report.HubLinked != nil {
		deployKey := false
		if report.DeployKey != nil {
			deployKey = *report.DeployKey
		}
		fmt.Fprintf(&text, "Hub link: %t (deploy key: %t)\n", *report.HubLinked, deployKey)
	}
	if report.TestOverride != "" {
		fmt.Fprintf(&text, "Test storage override: %s\n", report.TestOverride)
	}
	if report.Notice != "" {
		fmt.Fprintln(&text, report.Notice)
	}
	_, err := io.WriteString(w, text.String())
	return err
}

func logStorageTestOverride(w io.Writer, report storageReport) {
	if report.TestOverride != "" {
		fmt.Fprintln(w, "profile storage: test override active", report.TestOverride)
	}
}

func storageCheckError(step, fix string, err error) error {
	return fmt.Errorf("[%s] %s check failed: %w; use %s", StorageUnreachable, step, err, fix)
}

func newCircleStorageCmd(client func() (*Client, error), writeClient func(*cobra.Command) (*Client, error), asJSON, dryRun *bool) *cobra.Command {
	root := &cobra.Command{Use: "storage", Short: "Set or verify a circle's Git or rclone storage"}
	var create bool
	var setAddress string
	set := &cobra.Command{
		Use:   "set CIRCLE",
		Short: "Set the circle card's link to a repository or rclone folder",
		Long: "Set the circle card's link to a repository or rclone folder.\n\n" +
			"To repair storage using an owner credential from a Bashy secret, run\n" +
			"bashy fix-hub-storage CIRCLE --address HTTPS_URL --owner-secret NAME.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			circle := args[0]
			if !validStorageCircle(circle) {
				return invalidStorageCircle(circle)
			}
			if !ValidCircleStorageAddress(setAddress) {
				return storageCheckError("address", "bashy profile storage set --help", fmt.Errorf("set --address to a credential-free HTTPS Git repository URL or rclone:REMOTE:FOLDER"))
			}
			namedOwner := cmd.Flags().Changed("owner-secret")
			var c *Client
			var err error
			if namedOwner || !*dryRun {
				c, err = writeClient(cmd)
				if err != nil {
					if namedOwner {
						return err
					}
					return storageCheckError("credential", circleStorageFix(circle), err)
				}
			}
			notice := circleStorageNotice
			if circle == OutpostStorageCircle {
				notice = "This outpost repository is reserved for the owner."
			}
			if *dryRun {
				_, err := fmt.Fprintf(cmd.OutOrStdout(), "Would set storage for %s at %s\n%s\n", circle, setAddress, notice)
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 60*time.Second)
			defer cancel()
			p, err := c.GetSelf(ctx)
			if err != nil {
				if namedOwner {
					err = ownerProfileError("read profile", err)
				}
				return storageCheckError("credential", circleStorageFix(circle), err)
			}
			if err := changeCircleStorage(&p, circle, setAddress); err != nil {
				return err
			}

			retry := "bashy profile storage set --address " + quoteStorageArg(setAddress)
			if create {
				retry += " --create"
			}
			// Setup runs git too. It passes no delay, whoever calls: the
			// verify command is the one a person uses to try sooner.
			checkCtx, fetched, err := guardStoreCheck(ctx, setAddress, true)
			if err != nil {
				return storageCheckError("address", VerifyStorageFix(setAddress), err)
			}
			report, repo, err := checkCircleStore(checkCtx, setAddress, create, true, nil, "", retry+" -- "+quoteStorageArg(circle), circle == OutpostStorageCircle)
			fetched(report)
			logStorageTestOverride(cmd.ErrOrStderr(), report)
			if err != nil {
				return err
			}
			if repo != nil {
				report.Protect = repo.protect(ctx, report.Branch)
			} else if !rclonestore.ValidAddress(setAddress) {
				report.Protect = "unavailable from this provider"
			}
			_, err = c.updateSelf(ctx, func(p *Profile) error {
				return changeCircleStorage(p, circle, setAddress)
			})
			if err != nil {
				if namedOwner {
					err = ownerProfileError("write profile", err)
				}
				return storageCheckError("contact card", circleStorageFix(circle), err)
			}
			report.Notice = notice
			return emitStorageReport(cmd.OutOrStdout(), *asJSON, report)
		},
	}
	addOwnerWriteFlag(set)
	set.Flags().StringVar(&setAddress, "address", "", "credential-free HTTPS Git URL or rclone:REMOTE:FOLDER")
	set.Flags().BoolVar(&create, "create", false, "create a private GitHub repository if the credential owns the account and the repository is missing")

	var verifyAddress string
	var verifyWrite bool
	var file string
	var readers string
	verify := &cobra.Command{
		Use: "verify [CIRCLE]", Short: "Verify Git storage or probe rclone folder access", Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if (len(args) == 0) == (verifyAddress == "") {
				return fmt.Errorf("[%s] supply one circle or --address; see bashy profile storage verify --help", StorageMissing)
			}
			if *dryRun {
				_, err := fmt.Fprintf(cmd.OutOrStdout(), "Would verify circle storage\n")
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 60*time.Second)
			defer cancel()
			address := verifyAddress
			if len(args) == 1 {
				c, err := client()
				if err != nil {
					return storageCheckError("credential", circleStorageFix(args[0]), err)
				}
				p, err := c.GetSelf(ctx)
				if err != nil {
					return storageCheckError("credential", circleStorageFix(args[0]), err)
				}
				address, err = OwnCircleStorage(p, args[0])
				if err != nil {
					return err
				}
			}
			ownerOnly := len(args) == 1 && args[0] == OutpostStorageCircle
			retry := VerifyStorageFix(address)
			if ownerOnly {
				retry = VerifyOwnerStorage
			}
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
			// This is also the command that tries a store again before its
			// delay ends: for a person only, one fetch at a time.
			ctx, fetched, err := guardStoreCheck(ctx, address, principal.ResolveCaller().IsAgent())
			if err != nil {
				return storageCheckError("address", retry, err)
			}
			report, _, err := checkCircleStore(ctx, address, false, verifyWrite, expected, file, retry, ownerOnly)
			fetched(report)
			logStorageTestOverride(cmd.ErrOrStderr(), report)
			if err != nil {
				return err
			}
			if err := emitStorageReport(cmd.OutOrStdout(), *asJSON, report); err != nil {
				return err
			}
			if !rclonestore.ValidAddress(address) && report.Share != "verified" && (report.TestOverride == "" || len(expected) != 0) {
				return storageCheckError("share list", VerifyStorageFix(address), fmt.Errorf("%s; check the repository's access settings and use a provider credential with access to the share list", report.Share))
			}
			return nil
		},
	}
	verify.Flags().StringVar(&verifyAddress, "address", "", "verify a repository or rclone folder directly")
	verify.Flags().StringVar(&file, "file", "", "diagnose a refused message file without printing its body")
	verify.Flags().BoolVar(&verifyWrite, "write", false, "verify push with an empty commit on the message branch")
	verify.Flags().StringVar(&readers, "reader", "", "comma-separated provider logins expected to have read access")
	root.AddCommand(set, verify)
	return root
}

// guardStoreCheck takes the computer's one Git fetch for a check of address and
// reserves the host's try, before git can ask for a credential. With waits the
// check does not pass the delay of a failed host. fetched records the result
// and frees the lock. An rclone folder, and an address the check refuses, run
// no git and are not guarded.
func guardStoreCheck(ctx context.Context, address string, waits bool) (context.Context, func(storageReport), error) {
	if rclonestore.ValidAddress(address) || !ValidCircleStorageAddress(address) {
		return ctx, func(storageReport) {}, nil
	}
	guarded, done, err := feed.BeginDirectFetch(ctx, address, waits)
	if err != nil {
		return ctx, nil, err
	}
	return guarded, func(r storageReport) { done(r.asked, r.Pull || r.answered) }, nil
}

func invalidStorageCircle(circle string) error {
	return fmt.Errorf("[%s] invalid circle %q; choose a circle from bashy member list", StorageMissing, circle)
}

type storageProbeFixes struct {
	verify        string
	addressHelp   string
	credential    string
	ownerShareFix string
	allowHostGH   bool
}

func checkCircleStore(ctx context.Context, address string, create, write bool, expected []string, file, credentialRetry string, ownerOnly bool) (storageReport, *githubStorage, error) {
	fix := VerifyStorageFix(address)
	if ownerOnly {
		fix = VerifyOwnerStorage
	}
	return checkCircleStoreWith(ctx, address, create, write, expected, file, ownerOnly, storageProbeFixes{
		verify:        fix,
		addressHelp:   "bashy profile storage verify --help",
		credential:    credentialRetry,
		ownerShareFix: "bashy fix-hub-storage owner",
	})
}

func checkCircleStoreWith(ctx context.Context, address string, create, write bool, expected []string, file string, ownerOnly bool, fixes storageProbeFixes) (storageReport, *githubStorage, error) {
	report := storageReport{Address: address}
	fix := fixes.verify
	if !ValidCircleStorageAddress(address) {
		return report, nil, storageCheckError("address", fixes.addressHelp, fmt.Errorf("expected a credential-free HTTPS Git repository URL or rclone:REMOTE:FOLDER"))
	}
	if rclonestore.ValidAddress(address) {
		switch {
		case ownerOnly:
			return report, nil, ownerStorageShareErrorWith(fixes.ownerShareFix, "rclone cannot confirm the required owner-only share list; choose a private GitHub repository")
		case create:
			return report, nil, storageCheckError("address", "bashy profile storage set --help", fmt.Errorf("--create applies to GitHub repositories; set the rclone folder without --create"))
		case len(expected) != 0:
			return report, nil, storageCheckError("share list", fix, fmt.Errorf("rclone cannot verify provider readers; check access from each outpost with bashy rclone lsd REMOTE:"))
		case file != "":
			return report, nil, storageCheckError("stored file", fix, fmt.Errorf("--file diagnoses Git blobs; inspect the rclone object with bashy rclone lsjson --stat %s",
				quoteStorageArg(strings.TrimRight(strings.TrimPrefix(address, rclonestore.Prefix), "/")+"/"+file)))
		}
		if err := probeRcloneCircleStore(ctx, address); err != nil {
			return report, nil, err
		}
		report.Share, report.Push, report.Pull = "unavailable from rclone", true, true
		return report, nil, nil
	}
	if circleStorageTestAddress(address) {
		report.TestOverride = StorageTestOverride + "=1"
	}
	repo := newGitHubStorage(address)
	if create && repo == nil {
		return report, nil, storageCheckError("address", fix, fmt.Errorf("repository creation is available for GitHub; adopt an existing HTTPS Git repository"))
	}
	if repo != nil {
		repo.fix = fix
		token, err := resolveGitHubToken(ctx, address, fixes.allowHostGH)
		if err != nil {
			return report, nil, storageCheckError("credential", fixes.credential, err)
		}
		repo.token = token
	}
	if ownerOnly && repo == nil && report.TestOverride == "" {
		return report, nil, ownerStorageShareErrorWith(fixes.ownerShareFix, "provider share list is unavailable; choose a private GitHub repository")
	}
	if repo != nil && (ownerOnly || write && file == "") {
		if err := repo.checkRepository(ctx, create); err != nil {
			return report, repo, err
		}
	}
	if ownerOnly && repo != nil {
		if err := checkStorageReaders(ctx, &report, repo, expected, fix, fixes.ownerShareFix, true); err != nil {
			return report, repo, err
		}
	}
	report.asked = true
	branch, step, err := gitstore.Probe(ctx, address, write, file)
	if err != nil {
		report.answered = step == "stored file" // the store was fetched
		if write {
			fix += " --write"
		}
		if step == "stored file" {
			fix += " --file " + quoteStorageArg(file)
			err = fmt.Errorf("%w; ask the repository owner to review the file at the branch head", err)
		}
		return report, nil, storageCheckError(step, fix, err)
	}
	report.Branch, report.Pull, report.Push = branch, true, write
	if repo == nil {
		report.Share = "unavailable from this provider"
		return report, nil, nil
	}
	if ownerOnly {
		return report, repo, nil
	}
	if !write || file != "" {
		if err := repo.checkRepository(ctx, false); err != nil {
			return report, repo, err
		}
	}
	err = checkStorageReaders(ctx, &report, repo, expected, fix, fixes.ownerShareFix, false)
	return report, repo, err
}

func ownerStorageShareErrorWith(fix, cause string) error {
	return storageCheckError("share list", fix, fmt.Errorf("%s", cause))
}

func checkStorageReaders(ctx context.Context, report *storageReport, repo *githubStorage, expected []string, fix, ownerFix string, ownerOnly bool) error {
	var err error
	report.Readers, err = repo.readers(ctx)
	if err != nil {
		report.Share = err.Error()
		if ownerOnly {
			return ownerStorageShareErrorWith(ownerFix, report.Share+"; use a credential that can read repository access settings")
		}
		return nil
	}
	if ownerOnly {
		for _, reader := range report.Readers {
			if !strings.EqualFold(reader, repo.owner) {
				return ownerStorageShareErrorWith(ownerFix, fmt.Sprintf("the owner store is shared with %q; remove their repository access", reader))
			}
		}
	}
	for _, name := range expected {
		name = strings.TrimSpace(name)
		if ownerOnly && !strings.EqualFold(name, repo.owner) {
			return ownerStorageShareErrorWith(ownerFix, fmt.Sprintf("%q cannot be a reader of the owner store; remove the --reader option", name))
		}
		if !slices.ContainsFunc(report.Readers, func(reader string) bool { return strings.EqualFold(reader, name) }) {
			return storageCheckError("share list", fix+" --reader "+quoteStorageArg(name), fmt.Errorf("provider did not list %q as a reader; grant that login access in the repository settings", name))
		}
	}
	report.Share = "verified"
	return nil
}
