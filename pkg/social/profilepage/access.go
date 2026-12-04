package profilepage

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/qiangli/yoke/pkg/social/card"
)

const (
	IndexPath     = "/index.html"
	ReadPath      = "/variant/read"
	ObjectPath    = "/variant/object"
	ServingHeader = "X-Periscope-Serving"
	ServingStamp  = "profile-variant"
	ReadHeader    = "X-Variant-Read"
	RequestHeader = "X-Variant-Request"
	ReadWindow    = 3 * time.Second
	readTTL       = 10 * time.Second
)

type ReadRequest struct {
	Revision string `json:"revision"`
	Circle   string `json:"circle"`
	Digest   string `json:"digest"`
	Request  string `json:"request"`
}

func (r ReadRequest) Version() card.ArtifactVersion {
	return card.ArtifactVersion{Revision: r.Revision, Digest: r.Digest}
}

type ReadResponse struct {
	Reference string `json:"reference"`
	ExpiresIn int    `json:"expires_in"`
}

// ReadRoute reserves the two single-object read paths on a profile app.
func ReadRoute(path string) bool { return path == ReadPath || path == ObjectPath }

type readGrant struct {
	mount     string
	selection ReadRequest
	expires   time.Time
}

// Reads holds short-lived owner-side grants in memory. The transport must
// authenticate the serving stamp before invoking Serve.
type Reads struct {
	mu     sync.Mutex
	grants map[[32]byte]readGrant
}

func (r *Reads) issue(now time.Time, mount string, selection ReadRequest) (string, bool) {
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return "", false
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
		return "", false
	}
	r.grants[key] = readGrant{mount, selection, now.Add(readTTL)}
	return hex.EncodeToString(key[:]), true
}

func (r *Reads) redeem(now time.Time, mount, circle, request, reference string) (card.ArtifactVersion, bool) {
	var key [32]byte
	if len(reference) != hex.EncodedLen(len(key)) {
		return card.ArtifactVersion{}, false
	}
	if _, err := hex.Decode(key[:], []byte(reference)); err != nil {
		return card.ArtifactVersion{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	grant, ok := r.grants[key]
	if !ok {
		return card.ArtifactVersion{}, false
	}
	if !now.Before(grant.expires) {
		delete(r.grants, key)
		return card.ArtifactVersion{}, false
	}
	if grant.mount != mount || grant.selection.Circle != circle || grant.selection.Request != request {
		return card.ArtifactVersion{}, false
	}
	delete(r.grants, key)
	return grant.selection.Version(), true
}

// Serve issues and redeems a read for the bound app. approved must resolve
// only approved immutable objects belonging to this mount and circle.
func (reads *Reads) Serve(w http.ResponseWriter, r *http.Request, now func() time.Time, mount, circle string, approved func(card.ArtifactVersion) ([]byte, error)) {
	w.Header().Set("Cache-Control", "private, no-store")
	if r.Header.Get(ServingHeader) != ServingStamp || r.URL.RawQuery != "" {
		http.NotFound(w, r)
		return
	}
	switch {
	case r.URL.Path == ReadPath && r.Method == http.MethodPost:
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
		decoder.DisallowUnknownFields()
		var selection ReadRequest
		if decoder.Decode(&selection) != nil || decoder.Decode(new(any)) != io.EOF ||
			selection.Circle != circle || !selection.Version().Valid() ||
			selection.Request == "" || strings.IndexFunc(selection.Request, unicode.IsControl) >= 0 {
			break
		}
		if body, err := approved(selection.Version()); err != nil || !strings.EqualFold(Digest(body), selection.Digest) {
			break
		}
		if reference, ok := reads.issue(now(), mount, selection); ok {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(ReadResponse{Reference: reference, ExpiresIn: int(readTTL / time.Second)})
			return
		}
	case r.URL.Path == ObjectPath && r.Method == http.MethodGet:
		version, ok := reads.redeem(now(), mount, circle, r.Header.Get(RequestHeader), r.Header.Get(ReadHeader))
		if ok {
			if body, err := approved(version); err == nil && strings.EqualFold(Digest(body), version.Digest) {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = w.Write(body)
				return
			}
		}
	}
	http.NotFound(w, r)
}
