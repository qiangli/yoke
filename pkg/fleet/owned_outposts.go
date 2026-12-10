package fleet

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"
)

var ownedOutposts struct {
	sync.Mutex
	base, token string
	until       time.Time
	hosts       []string
}

// OwnedOutpost returns the canonical name if the paired account owns host.
// The account credential keys the snapshot and a failed refresh never grants
// access from an expired list.
func OwnedOutpost(host string) (string, error) {
	_, base, token := PairedMaster()
	if base == "" || token == "" {
		return "", nil
	}

	ownedOutposts.Lock()
	defer ownedOutposts.Unlock()
	if base != ownedOutposts.base || token != ownedOutposts.token || !time.Now().Before(ownedOutposts.until) {
		client := PairedHostsClient{BaseURL: base, Token: token, HTTP: httpClient()}
		peers, _, err := client.ListPeers()
		if err != nil {
			// Master-mode hubs do not serve the peer board. Without it,
			// the paired account cannot establish ownership of another outpost.
			var apiErr *ProvisionError
			if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
				return "", err
			}
		}
		ownedOutposts.hosts = ownedOutposts.hosts[:0]
		for _, peer := range peers {
			if peer.Owned && peer.Host != "" {
				ownedOutposts.hosts = append(ownedOutposts.hosts, peer.Host)
			}
		}
		ownedOutposts.base, ownedOutposts.token = base, token
		ownedOutposts.until = time.Now().Add(15 * time.Second)
	}
	for _, name := range ownedOutposts.hosts {
		if strings.EqualFold(name, host) {
			return name, nil
		}
	}
	return "", nil
}
