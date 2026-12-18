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
	"net/url"
	"os"
	"slices"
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
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	id := strings.TrimPrefix(r.URL.Path, "/")
	var group string
	if parts, ok := route(r.URL.Path, "teamspace/:id/:group"); ok {
		id, group = parts[0], parts[1]
	} else if id == "" || strings.Contains(id, "/") {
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
	var key, circle string
	var selected card.Card
	var members []string
	var err *apiError
	if group == "" {
		key, selected, err = f.selectProfile(r, target)
		circle = key
	} else {
		key = card.GroupAudiencePrefix + group
		circle, selected, members, err = f.selectTeamPage(r, target, group)
		if err != nil {
			circle, selected, members, err = f.selectOpenTeamPage(r, target, group)
		}
	}
	var ref card.ArtifactRef
	var owner string
	if err == nil {
		owner, ref = target.Email, target.Variants[key].Current
	}
	f.mu.Unlock()

	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	w.Header()["Content-Length"] = nil
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		if r.Method != http.MethodHead {
			_, _ = io.WriteString(w, "<!doctype html><html lang=en><title>Profile not found</title><h1>Profile not found</h1></html>")
		}
		return true
	}
	body := f.readProfileVariant(r.Context(), owner, circle, ref, selected)
	if body == nil {
		if members != nil {
			body = profilepage.RenderTeamDefault(selected, members)
		} else {
			body = profilepage.RenderDefault(selected)
		}
	}
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
	return true
}

// selectTeamPage uses the owner's active circle membership as well as the
// owner group's roster. The caller holds f.mu.
func (f *Fake) selectTeamPage(r *http.Request, target *card.Profile, group string) (string, card.Card, []string, *apiError) {
	viewer, err := f.profileViewer(r)
	if err != nil || viewer == "" || target == nil || !card.ValidGroupName(group) {
		return "", card.Card{}, nil, notFound()
	}
	row := f.memberRow(target.Email, viewer)
	team := f.groups[target.Email+"/"+group]
	if row == nil || row.Status != "active" || row.Circle == "" || team == nil || !slices.Contains(team.Members, viewer) {
		return "", card.Card{}, nil, notFound()
	}
	selected := target.Cards[card.GroupAudiencePrefix+group]
	if selected.DisplayName != "" {
		return row.Circle, selected, nil, nil
	}

	// The default page exposes only active teammates in the viewer's circle.
	members := []string{}
	for _, email := range team.Members {
		if member := f.memberRow(target.Email, email); member != nil && member.Status == "active" && member.Circle == row.Circle {
			members = append(members, email)
		}
	}
	selected.DisplayName = group
	base := f.URL()
	room := base + "/rooms/" + url.PathEscape(row.Circle) + "/" + url.PathEscape(group)
	app := f.teamAppLink(target.Email, viewer, group)
	selected.Links = []string{room, app}
	return row.Circle, selected, members, nil
}

// teamAppLink uses the team recipe's app name and the existing app proxy.
// Use the app page address when the sandbox has no mounted satellite app.
func (f *Fake) teamAppLink(owner, viewer, group string) string {
	var link string
	for _, sat := range f.sats {
		if sat.sat.State != "enabled" || sat.sat.Endpoint == "" {
			continue
		}
		for host := range sat.hosts {
			record := f.hosts[host]
			if record == nil || record.OwnerEmail != owner || sat.apps[host+"\x00"+group] == nil ||
				!f.canReachLocked(viewer, host, group) {
				continue
			}
			candidate := sat.sat.Endpoint + "/matrix/h/" + url.PathEscape(host) + "/app/" + url.PathEscape(group)
			if link == "" || candidate < link {
				link = candidate
			}
		}
	}
	if link == "" {
		link = f.URL() + "/apps/" + url.PathEscape(group)
	}
	return link
}

// selectOpenTeamPage serves a team that is open for applications (S7): any
// signed-in viewer sees the team's card, which carries the details and the
// way to apply or ask for a meeting; the owner sees the candidates, each a
// link to that person's own page, to pick whom to follow up. The caller
// holds f.mu.
func (f *Fake) selectOpenTeamPage(r *http.Request, target *card.Profile, group string) (string, card.Card, []string, *apiError) {
	viewer, err := f.profileViewer(r)
	if err != nil || viewer == "" || target == nil || !card.ValidGroupName(group) {
		return "", card.Card{}, nil, notFound()
	}
	team := f.groups[target.Email+"/"+group]
	if team == nil || !team.Hiring {
		return "", card.Card{}, nil, notFound()
	}
	selected := target.Cards[card.GroupAudiencePrefix+group]
	if selected.DisplayName == "" {
		selected.DisplayName = group
	}
	key := card.GroupAudiencePrefix + group
	if !strings.EqualFold(viewer, target.Email) {
		return key, selected, nil, nil
	}
	pages := []string{}
	for _, c := range team.Candidates {
		if c.PageURL != "" {
			pages = append(pages, c.PageURL)
		}
	}
	return key, selected, pages, nil
}
