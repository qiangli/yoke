package profilepage

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"github.com/qiangli/yoke/pkg/social/card"
)

// IndexPath is the single object path on an existing shaped app mount.
// Issuance uses POST. Redemption uses GET with both headers.
const (
	IndexPath     = "/index.html"
	ReadHeader    = "X-Niwota-Read"
	RequestHeader = "X-Niwota-Request"
	readTTL       = 10 * time.Second
)

// Selection comes from the authenticated serving host after card selection.
type Selection struct {
	ProfileID string           `json:"profile_id"`
	Circle    string           `json:"circle"`
	Reference card.ArtifactRef `json:"reference"`
	Request   string           `json:"request"`
}

type readGrant struct {
	who       string
	selection Selection
	expires   time.Time
}

// Reads holds only unredeemed, short-lived owner-side grants in memory.
type Reads struct {
	mu     sync.Mutex
	grants map[[32]byte]readGrant
}

func (r *Reads) Issue(now time.Time, principal string, selection Selection) (string, error) {
	request, err := hex.DecodeString(selection.Request)
	if err != nil || len(request) != 16 || principal == "" {
		return "", errors.New("profile page: invalid serving request")
	}
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return "", err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.grants == nil {
		r.grants = make(map[[32]byte]readGrant)
	}
	for k, grant := range r.grants {
		if !now.Before(grant.expires) {
			delete(r.grants, k)
		}
	}
	if len(r.grants) >= 1024 {
		return "", errors.New("profile page: too many pending reads")
	}
	r.grants[key] = readGrant{principal, selection, now.Add(readTTL)}
	return hex.EncodeToString(key[:]), nil
}

func (r *Reads) Redeem(now time.Time, principal, request, credential, profileID, circle, app string) (card.ArtifactRef, bool) {
	var key [32]byte
	if len(credential) != hex.EncodedLen(len(key)) {
		return card.ArtifactRef{}, false
	}
	if _, err := hex.Decode(key[:], []byte(credential)); err != nil {
		return card.ArtifactRef{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	grant, ok := r.grants[key]
	if !ok {
		return card.ArtifactRef{}, false
	}
	if !now.Before(grant.expires) {
		delete(r.grants, key)
		return card.ArtifactRef{}, false
	}
	selection := grant.selection
	_, approvedApp, _, valid := selection.Reference.Target()
	if !valid || grant.who != principal || selection.Request != request ||
		selection.ProfileID != profileID || selection.Circle != circle || approvedApp != app {
		return card.ArtifactRef{}, false
	}
	delete(r.grants, key)
	return selection.Reference, true
}
