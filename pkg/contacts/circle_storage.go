package contacts

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/social"
)

// CircleStorage resolves an owned circle by name or a remote one by
// owner-profile-id/circle. Only an active incoming membership can supply a
// remote store. The circle tag comes from the owner-selected contact card.
func CircleStorage(ctx context.Context, ref string) (string, error) {
	owner, circle, remote := strings.Cut(ref, "/")
	if remote && circle == social.OutpostStorageCircle {
		return "", social.NoCircleStorage(ref)
	}
	if !remote {
		if ref == social.OutpostStorageCircle {
			_, address, err := social.OwnerCircleStorage(ctx)
			return address, err
		}
		profile, err := social.CircleStorageProfile(ctx)
		if err != nil {
			return "", fmt.Errorf("[%s] could not read the circle card; use bashy profile show --json: %w",
				social.StorageUnreachable, err)
		}
		return social.OwnCircleStorage(profile, ref)
	}
	cached, err := book.Load("", "")
	if err != nil {
		return "", fmt.Errorf("[%s] could not read the contact book; refresh with bashy contacts sync: %w", social.StorageUnreachable, err)
	}
	if cached.CircleOwners[owner] && cached.Members[owner] != "" {
		name, address, err := social.CircleStorageLink(cached.Cards[owner].Card)
		if err == nil && name == circle && address != "" {
			return address, nil
		}
	}
	return "", social.NoCircleStorage(ref)
}

// IncomingCircleStorageAddresses lists the member stores advertised by contacts.
func IncomingCircleStorageAddresses() []string {
	var addresses []string
	if cached, err := book.Load("", ""); err == nil {
		for id := range cached.CircleOwners {
			if cached.Members[id] == "" {
				continue
			}
			if circle, address, err := social.CircleStorageLink(cached.Cards[id].Card); err == nil &&
				address != "" && circle != social.OutpostStorageCircle {
				addresses = append(addresses, address)
			}
		}
	}
	slices.Sort(addresses)
	return slices.Compact(addresses)
}

// CircleStorageAddresses lists store addresses for inbox intake, including
// circles whose first message has not yet created a local mirror.
func CircleStorageAddresses() []string {
	addresses := IncomingCircleStorageAddresses()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if p, err := social.CircleStorageProfile(ctx); err == nil {
		host, _, _ := fleet.PairedOutpost()
		for circle := range p.Cards {
			if circle == social.OutpostStorageCircle && host == "" {
				continue
			}
			if address, err := social.OwnCircleStorage(p, circle); err == nil {
				addresses = append(addresses, address)
			}
		}
	}
	slices.Sort(addresses)
	return slices.Compact(addresses)
}
