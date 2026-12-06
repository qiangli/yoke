package social

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/qiangli/yoke/pkg/feed/gitstore"
	"github.com/qiangli/yoke/pkg/feed/rclonestore"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/social/card"
)

const (
	circleStorageFragment = "#bashy-circle-storage="
	StorageMissing        = "hub-storage-not-configured"
	StorageUnreachable    = "hub-storage-unreachable"
	StorageTestOverride   = "BASHY_CIRCLE_STORAGE_TEST_LOCAL"
	OutpostStorageCircle  = card.OwnerAudience
	VerifyOwnerStorage    = "bashy profile storage verify owner"
)

var circleName = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

func validStorageCircle(circle string) bool {
	return circleName.MatchString(circle) && circle != PublicAudience
}

// ValidCircleStorageAddress accepts a publishable Git HTTPS or rclone address.
// Credentials belong to the storage client, not the contact card.
func ValidCircleStorageAddress(address string) bool {
	if circleStorageTestAddress(address) || rclonestore.ValidAddress(address) {
		return true
	}
	u, err := url.Parse(address)
	return err == nil && u.Scheme == "https" && validStorageURL(u, address)
}

func validStorageURL(u *url.URL, address string) bool {
	return u.Hostname() != "" && u.User == nil && u.Path != "" && u.Path != "/" &&
		!u.ForceQuery && u.RawQuery == "" && !strings.ContainsAny(address, "#\t\r\n\x00 ")
}

// circleStorageTestAddress only grants an exception for local test stores.
func circleStorageTestAddress(address string) bool {
	if os.Getenv(StorageTestOverride) != "1" || strings.ContainsAny(address, "#\t\r\n\x00") {
		return false
	}
	if filepath.IsAbs(address) {
		// Windows UNC and Unix double-slash paths can refer to network shares.
		volume := filepath.VolumeName(address)
		return !strings.HasPrefix(address, "//") && (volume == "" || len(volume) == 2 && volume[1] == ':')
	}
	u, err := url.Parse(address)
	return err == nil && u.Scheme == "http" && validStorageURL(u, address) &&
		(strings.EqualFold(u.Hostname(), "localhost") || net.ParseIP(u.Hostname()).IsLoopback())
}

// CircleStorageLink extracts the single tagged address from a selected circle
// card. An untagged link is an ordinary profile link.
func CircleStorageLink(c Card) (circle, address string, err error) {
	for _, link := range c.Links {
		base, name, tagged := strings.Cut(link, circleStorageFragment)
		if !tagged {
			continue
		}
		if circle != "" || !validStorageCircle(name) || !ValidCircleStorageAddress(base) {
			return "", "", errors.New("invalid or duplicate circle storage link")
		}
		circle, address = name, base
	}
	return circle, address, nil
}

func circleStorageFix(circle string) string {
	return "bashy fix-hub-storage " + quoteStorageArg(circle)
}

func quoteStorageArg(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

// NoCircleStorage reports the repair available to the circle's owner.
func NoCircleStorage(circle string) error {
	return fmt.Errorf("[%s] circle %q has no available storage address; use %s", StorageMissing, circle, circleStorageFix(circle))
}

// VerifyStorageFix returns the repair command for a saved store address, even
// when intake fails before its room is created locally.
func VerifyStorageFix(address string) string {
	return gitstore.VerifyCommand(address)
}

// CircleStorageProfile reads the profile of the account paired with this host.
func CircleStorageProfile(ctx context.Context) (Profile, error) {
	base, token, paired := fleet.ResolveSocialAccount("", "")
	if token == "" {
		return Profile{}, nil
	}
	return (&Client{BaseURL: base, Token: token, paired: paired}).GetSelf(ctx)
}

// OwnerCircleStorage resolves the owner card through the outpost's pairing.
func OwnerCircleStorage(ctx context.Context) (host, address string, err error) {
	host, address, _, err = OwnerCircleStorageProfile(ctx)
	return
}

// OwnerCircleStorageProfile binds the store and its account ID to the same profile read.
func OwnerCircleStorageProfile(ctx context.Context) (host, address, profileID string, err error) {
	host, base, token := fleet.PairedOutpost()
	if host == "" || base == "" || token == "" {
		return "", "", "", fmt.Errorf("[%s] owner storage needs a paired outpost identity; check outpost peers status and pair this outpost", StorageUnreachable)
	}
	profile, err := (&Client{BaseURL: base, Token: token, paired: true}).GetSelf(ctx)
	if err != nil {
		return "", "", "", fmt.Errorf("[%s] could not read the paired profile: %w; check it with bashy profile show --json", StorageUnreachable, err)
	}
	address, err = OwnCircleStorage(profile, OutpostStorageCircle)
	return host, address, profile.ID, err
}

type storageMessages struct {
	missing      func(circle string) error
	invalidLink  func(circle string) error
	privateErr   func(circle string) error
	duplicateErr func(circle string) error
	capacityErr  func(circle string, err error) error
}

var defaultStorageMessages = storageMessages{
	missing: NoCircleStorage,
	invalidLink: func(circle string) error {
		return fmt.Errorf("[%s] circle %q has an invalid storage link; use %s", StorageUnreachable, circle, circleStorageFix(circle))
	},
	privateErr: func(circle string) error {
		return fmt.Errorf("[%s] the profile is private; ask the owner to authorize bashy profile visibility members, then use %s",
			StorageMissing, circleStorageFix(circle))
	},
	duplicateErr: func(circle string) error {
		return fmt.Errorf("[%s] the repository already serves a different circle; choose a separate repository with %s",
			StorageUnreachable, circleStorageFix(circle))
	},
	capacityErr: func(_ string, err error) error {
		return fmt.Errorf("[%s] the circle card cannot hold the storage link (%v); inspect its links with bashy profile show --json",
			StorageUnreachable, err)
	},
}

// OwnCircleStorage reads the tagged address from an owned circle's card.
func OwnCircleStorage(p Profile, circle string) (string, error) {
	return ownCircleStorage(p, circle, defaultStorageMessages)
}

func ownCircleStorage(p Profile, circle string, msgs storageMessages) (string, error) {
	if !validStorageCircle(circle) {
		return "", fmt.Errorf("[%s] invalid circle %q; choose a circle from bashy member list", StorageMissing, circle)
	}
	name, address, err := CircleStorageLink(p.Cards[circle])
	if err != nil || name != "" && name != circle {
		return "", msgs.invalidLink(circle)
	}
	if address == "" {
		return "", msgs.missing(circle)
	}
	if p.Visibility == VisibilityPrivate && circle != OutpostStorageCircle {
		return "", msgs.missing(circle)
	}
	if circle == OutpostStorageCircle {
		if err := separateCircleStorageWith(p.Cards, circle, address, msgs.duplicateErr); err != nil {
			return "", err
		}
	}
	return address, nil
}

// changeCircleStorage applies the edit inside the profile's conditional update
// so concurrent edits or a second circle setup cannot overwrite its links.
func changeCircleStorage(p *Profile, circle, address string) error {
	return changeCircleStorageWith(p, circle, address, defaultStorageMessages)
}

func changeCircleStorageWith(p *Profile, circle, address string, msgs storageMessages) error {
	if p.Visibility == VisibilityPrivate && circle != OutpostStorageCircle {
		return msgs.privateErr(circle)
	}
	if err := separateCircleStorageWith(p.Cards, circle, address, msgs.duplicateErr); err != nil {
		return err
	}

	c := p.Cards[circle]
	c.Links = slices.DeleteFunc(slices.Clone(c.Links), func(link string) bool {
		return strings.Contains(link, circleStorageFragment)
	})
	c.Links = append(c.Links, address+circleStorageFragment+circle)
	if err := ValidateCard(c); err != nil {
		return msgs.capacityErr(circle, err)
	}
	p.Cards[circle] = c
	return nil
}

// taggedStorageLinks isolates the links managed by profile storage set.
func taggedStorageLinks(c Card) []string {
	var links []string
	for _, link := range c.Links {
		if strings.Contains(link, circleStorageFragment) {
			links = append(links, link)
		}
	}
	return links
}

// separateCircleStorage keeps one repository to one circle: the owner store
// especially must never share its repository with another circle, or a
// member store could inherit the owner store's admission rule.
func separateCircleStorage(cards map[string]Card, circle, address string) error {
	return separateCircleStorageWith(cards, circle, address, defaultStorageMessages.duplicateErr)
}

func separateCircleStorageWith(cards map[string]Card, circle, address string, duplicateErr func(string) error) error {
	for audience, c := range cards {
		if audience == circle {
			continue
		}
		_, other, err := CircleStorageLink(c)
		if err == nil && sameCircleRepository(other, address) {
			if rclonestore.ValidAddress(address) {
				return fmt.Errorf("[%s] the folder already serves a different circle; set a separate folder with bashy profile storage set %s --address rclone:REMOTE:FOLDER",
					StorageUnreachable, quoteStorageArg(circle))
			}
			return duplicateErr(circle)
		}
	}

	return nil
}

func sameCircleRepository(left, right string) bool {
	if left == right {
		return true
	}
	if rclonestore.ValidAddress(left) && rclonestore.ValidAddress(right) {
		return strings.TrimRight(left, "/") == strings.TrimRight(right, "/")
	}
	a, b := newGitHubStorage(left), newGitHubStorage(right)
	return a != nil && b != nil && strings.EqualFold(a.owner, b.owner) && strings.EqualFold(a.repo, b.repo)
}
