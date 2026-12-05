package contacts

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/contacts/book"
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
		profile, err := social.CircleStorageProfile(ctx)
		if err != nil {
			return "", fmt.Errorf("[%s] could not read the profile; use bashy profile show --json: %w",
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

// CircleStorageAddresses lists store addresses for inbox intake, including
// circles whose first message has not yet created a local mirror.
func CircleStorageAddresses() []string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	addresses := IncomingCircleStorageAddresses()
	if p, err := social.CircleStorageProfile(ctx); err == nil {
		for circle := range p.Cards {
			if address, err := social.OwnCircleStorage(p, circle); err == nil {
				addresses = append(addresses, address)
			}
		}
	}
	slices.Sort(addresses)
	return slices.Compact(addresses)
}

// IncomingCircleStorageAddresses reads other owners' stores from active
// incoming memberships in the contact book.
func IncomingCircleStorageAddresses() []string {
	cached, err := book.Load("", "")
	if err != nil {
		return nil
	}
	var addresses []string
	for id := range cached.CircleOwners {
		if cached.Members[id] == "" {
			continue
		}
		name, address, err := social.CircleStorageLink(cached.Cards[id].Card)
		if err == nil && name != social.OutpostStorageCircle && address != "" {
			addresses = append(addresses, address)
		}
	}
	return addresses
}
