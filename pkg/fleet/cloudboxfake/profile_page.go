package cloudboxfake

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/social/card"
	"github.com/qiangli/yoke/pkg/social/profilepage"
)

// ProfileObject reads an approved revision from the fake owner app's storage.
type ProfileObject func(ctx context.Context, revision string) (io.ReadCloser, error)

type profileApp struct {
	owner, circle, satellite string
	read                     ProfileObject
}

type profileHostState struct {
	lastPoll     time.Time
	pollInterval time.Duration
	tunnel       bool
	departing    bool
}

// SetProfileHostState models the serving hub's view of a direct owner host.
func (f *Fake) SetProfileHostState(host string, lastPoll time.Time, pollInterval time.Duration, tunnel, departing bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.profileHosts[host] = profileHostState{lastPoll, pollInterval, tunnel, departing}
}

// MountProfileApp binds a fake owner app to one circle. An empty satellite
// ID uses the direct app route.
func (f *Fake) MountProfileApp(satellite, host, app, owner, circle string, read ProfileObject) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.profileApps[host+"/"+app] = profileApp{strings.ToLower(owner), circle, satellite, read}
}

// servePublicProfileMount models the untrusted app proxy entrance. Stamped
// reads originate inside readProfileVariant after the hub selects the card.
func (f *Fake) servePublicProfileMount(w http.ResponseWriter, r *http.Request) bool {
	r.Header.Del(profilepage.ServingHeader)
	r.Header.Del(profilepage.ReadHeader)
	r.Header.Del(profilepage.RequestHeader)
	parts, ok := route(r.URL.Path, "matrix/h/:host/app/:app/variant/:step")
	if !ok || !profilepage.ReadRoute("/variant/"+parts[2]) {
		parts, ok = route(r.URL.Path, "matrix/h/:host/app/:app/index.html")
	}
	if !ok {
		return false
	}
	f.mu.Lock()
	_, registered := f.profileApps[parts[0]+"/"+parts[1]]
	f.mu.Unlock()
	if registered {
		w.Header().Set("Cache-Control", "private, no-store")
		http.NotFound(w, r)
	}
	return registered
}

func (f *Fake) readProfileVariant(ctx context.Context, owner, circle string, ref card.ArtifactRef, selected card.Card) []byte {
	host, app, revision, valid := ref.Target()
	if !valid {
		return nil
	}
	mountKey := host + "/" + app
	f.mu.Lock()
	record := f.hosts[host]
	mount := f.profileApps[mountKey]
	state := f.profileHosts[host]
	online := record != nil && strings.EqualFold(record.OwnerEmail, owner) &&
		state.tunnel && !state.departing && state.pollInterval > 0 && !state.lastPoll.IsZero() &&
		f.now().Sub(state.lastPoll) < 3*state.pollInterval
	f.mu.Unlock()
	if !online || mount.read == nil || mount.satellite != "" || mount.owner != owner || mount.circle != circle {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, profilepage.ReadWindow)
	defer cancel()
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil
	}
	request := hex.EncodeToString(id[:])
	limit := profilepage.BufferLimit(selected)
	now := func() time.Time {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.now()
	}
	approved := func(version card.ArtifactVersion) ([]byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		body, err := mount.read(ctx, version.Revision)
		if err != nil || body == nil {
			return nil, os.ErrNotExist
		}
		defer body.Close()
		data, err := io.ReadAll(io.LimitReader(body, int64(limit)+1))
		if err != nil || len(data) > limit {
			return nil, os.ErrNotExist
		}
		return data, nil
	}
	result := make(chan []byte, 1)
	go func() {
		raw, _ := json.Marshal(profilepage.ReadRequest{Revision: revision, Circle: circle, Digest: ref.Digest, Request: request})
		post := httptest.NewRequestWithContext(ctx, http.MethodPost, profilepage.ReadPath, bytes.NewReader(raw))
		post.Header.Set(profilepage.ServingHeader, profilepage.ServingStamp)
		issued := httptest.NewRecorder()
		f.profileReads.Serve(issued, post, now, mountKey, circle, approved)
		var grant profilepage.ReadResponse
		if issued.Code != http.StatusOK || json.Unmarshal(issued.Body.Bytes(), &grant) != nil ||
			grant.Reference == "" || len(grant.Reference) > 1024 || grant.ExpiresIn <= 0 {
			result <- nil
			return
		}
		get := httptest.NewRequestWithContext(ctx, http.MethodGet, profilepage.ObjectPath, nil)
		get.Header.Set(profilepage.ServingHeader, profilepage.ServingStamp)
		get.Header.Set(profilepage.ReadHeader, grant.Reference)
		get.Header.Set(profilepage.RequestHeader, request)
		object := httptest.NewRecorder()
		f.profileReads.Serve(object, get, now, mountKey, circle, approved)
		body := object.Body.Bytes()
		if object.Code != http.StatusOK || len(body) > limit || profilepage.CheckStatic(body) != nil ||
			!strings.EqualFold(profilepage.Digest(body), ref.Digest) {
			body = nil
		}
		result <- body
	}()
	select {
	case body := <-result:
		if ctx.Err() == nil {
			return body
		}
	case <-ctx.Done():
	}
	return nil
}

// serveProfilePageRoute is the fake front door for viewer requests. The API
// lookup routes retain their original card-only JSON response.
func (f *Fake) serveProfilePageRoute(w http.ResponseWriter, r *http.Request) bool {
	if strings.HasPrefix(r.URL.Path, "/matrix/h/") {
		return f.servePublicProfileMount(w, r)
	}
	id := strings.TrimPrefix(r.URL.Path, "/")
	if id == "" || strings.Contains(id, "/") || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		return false
	}

	f.mu.Lock()
	var target *card.Profile
	for _, p := range f.profiles {
		if p.ID == id {
			target = p
			break
		}
	}
	key, selected, err := f.selectProfile(r, target)
	var ref card.ArtifactRef
	var owner string
	if err == nil {
		owner, ref = target.Email, target.Variants[key].Current
	}
	f.mu.Unlock()

	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src 'self'; base-uri 'none'; form-action 'none'")
	w.Header()["Content-Length"] = nil
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		if r.Method != http.MethodHead {
			_, _ = io.WriteString(w, "<!doctype html><html lang=en><title>Profile not found</title><h1>Profile not found</h1></html>")
		}
		return true
	}
	body := f.readProfileVariant(r.Context(), owner, key, ref, selected)
	if body == nil {
		body = profilepage.RenderDefault(selected)
	}
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
	return true
}
