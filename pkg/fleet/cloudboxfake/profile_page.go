package cloudboxfake

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"time"

	"github.com/qiangli/yoke/pkg/social/card"
	"github.com/qiangli/yoke/pkg/social/profilepage"
)

const (
	maxVariantBytes   = 64 << 10
	profileReadWindow = 250 * time.Millisecond
)

// ProfileObject is the fake owner app's immutable version reader. It is
// called only after selection and admission on the existing app mount.
type ProfileObject func(ctx context.Context, revision string) (io.ReadCloser, error)

type profileApp struct {
	owner, circle, satellite string
	read                     ProfileObject
}

// MountProfileApp binds a fake owner app to one circle. The owner app owns
// its object storage. An empty satellite ID uses the direct app route.
func (f *Fake) MountProfileApp(satellite, host, app, owner, circle string, read ProfileObject) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.profileApps[host+"/"+app] = profileApp{strings.ToLower(owner), circle, satellite, read}
}

// profileRead is an in-process, one-use grant for the fake transport. Only
// the authenticated selection seam can attach one to an app request.
type profileRead struct {
	owner, circle string
	ref           card.ArtifactRef
	expires       time.Time
	used          atomic.Bool
}
type profileReadKey struct{}

func (f *Fake) serveProfileMount(s *satServer, w http.ResponseWriter, r *http.Request) bool {
	parts, ok := route(r.URL.Path, "matrix/h/:host/app/:app/index.html")
	if !ok {
		return false
	}
	f.mu.Lock()
	app, registered := f.profileApps[parts[0]+"/"+parts[1]]
	now := f.now()
	available := app.satellite == "" && s == nil ||
		s != nil && s.sat.ID == app.satellite && s.sat.State == "enabled"
	f.mu.Unlock()
	if !registered {
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	grant, _ := r.Context().Value(profileReadKey{}).(*profileRead)
	if grant == nil || !available || app.read == nil || r.Method != http.MethodGet ||
		grant.owner != app.owner || grant.circle != app.circle || !now.Before(grant.expires) {
		http.NotFound(w, r)
		return true
	}
	host, name, revision, valid := grant.ref.Target()
	if !valid || host != parts[0] || name != parts[1] || !grant.used.CompareAndSwap(false, true) {
		http.NotFound(w, r)
		return true
	}
	body, err := app.read(r.Context(), revision)
	if err != nil || body == nil {
		http.NotFound(w, r)
		return true
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, maxVariantBytes+1))
	if err != nil {
		http.NotFound(w, r)
		return true
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(data)
	return true
}

func (f *Fake) readProfileVariant(ctx context.Context, grant *profileRead) []byte {
	host, app, _, valid := grant.ref.Target()
	if !valid {
		return nil
	}
	f.mu.Lock()
	mount := f.profileApps[host+"/"+app]
	sat := f.sats[mount.satellite]
	offline := mount.read == nil || (mount.satellite != "" && (sat == nil || sat.sat.State != "enabled"))
	f.mu.Unlock()
	if offline {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, profileReadWindow)
	defer cancel()
	ctx = context.WithValue(ctx, profileReadKey{}, grant)
	result := make(chan []byte, 1)
	go func() {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/matrix/h/"+host+"/app/"+app+profilepage.IndexPath, nil)
		if f.serveProfileMount(sat, rec, req) && rec.Code == http.StatusOK {
			body := rec.Body.Bytes()
			if len(body) <= maxVariantBytes && profilepage.CheckStatic(body) == nil &&
				profilepage.Digest(body) == grant.ref.Digest {
				result <- body
				return
			}
		}
		result <- nil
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
		return f.serveProfileMount(nil, w, r)
	}
	id := strings.TrimPrefix(r.URL.Path, "/")
	if id == "" || strings.Contains(id, "/") || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")

	f.mu.Lock()
	var target *card.Profile
	for _, p := range f.profiles {
		if p.ID == id {
			target = p
			break
		}
	}
	key, selected, err := f.selectProfile(r, target)
	var grant *profileRead
	if err == nil {
		if v, ok := target.Variants[key]; ok {
			grant = &profileRead{owner: target.Email, circle: key, ref: v.Current, expires: f.now().Add(time.Second)}
		}
	}
	f.mu.Unlock()
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		if r.Method != http.MethodHead {
			_, _ = io.WriteString(w, "<!doctype html><html lang=en><title>Profile not found</title><h1>Profile not found</h1></html>")
		}
		return true
	}
	var body []byte
	if grant != nil {
		body = f.readProfileVariant(r.Context(), grant)
	}
	if body == nil {
		body, _ = profilepage.Render([]byte("{}"), selected, strings.Repeat("0", 40))
		if body == nil {
			var fallback bytes.Buffer
			fmt.Fprintf(&fallback, "<!doctype html><html lang=en><title>Profile</title><h1>%s</h1></html>", html.EscapeString(selected.DisplayName))
			body = fallback.Bytes()
		}
	}
	w.Header().Set("Content-Length", fmt.Sprint(len(body)))
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
	return true
}
