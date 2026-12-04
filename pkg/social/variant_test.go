package social_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
	"github.com/qiangli/yoke/pkg/social"
	"github.com/qiangli/yoke/pkg/social/card"
	"github.com/qiangli/yoke/pkg/social/profilepage"
)

func artifact(t *testing.T, app, version, page string) social.ArtifactRef {
	t.Helper()
	ref, err := card.NewArtifactRef("paired-host", app, strings.Repeat(version, 40), fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(page))))
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

func TestVariantPublication(t *testing.T) {
	ctx := context.Background()
	f := cloudboxfake.New(t)
	owner := f.AddOwner("owner@example.invalid")
	client := &social.Client{BaseURL: f.URL(), Token: owner}
	retail := social.Card{DisplayName: "Retail card"}
	region := social.Card{DisplayName: "Regional card"}
	f.SeedProfile("owner@example.invalid", social.Profile{ID: "sample", Visibility: "public", Cards: map[string]social.Card{
		"retail": retail, "region": region,
	}})
	_, firstETag, err := client.GetSelfWithETag(ctx)
	if err != nil || firstETag == "" {
		t.Fatalf("management read failed: %v", err)
	}
	first := social.Variant{Current: artifact(t, "retail", "1", "first document")}
	previous := first.Current.Version()
	second := social.Variant{Current: artifact(t, "retail", "2", "second document"), Previous: &previous}
	regionPage := social.Variant{Current: artifact(t, "region", "3", "regional document")}
	firstChange := social.VariantTransition{ProfileID: "sample", Circle: "retail", Card: retail, Desired: &first}
	secondChange := social.VariantTransition{ProfileID: "sample", Circle: "retail", Card: retail, Expected: &first, Desired: &second}
	for _, change := range []social.VariantTransition{
		firstChange, secondChange, secondChange,
		{ProfileID: "sample", Circle: "region", Card: region, Desired: &regionPage},
	} {
		if err := client.PublishVariant(ctx, change); err != nil {
			t.Fatal(err)
		}
	}
	if err := client.PublishVariant(ctx, firstChange); !errors.Is(err, social.ErrVariantStale) {
		t.Fatalf("old approval: %v", err)
	}
	p, etag, err := client.GetSelfWithETag(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := client.PutSelf(ctx, p, firstETag); err == nil || !strings.Contains(err.Error(), "412") {
		t.Fatalf("old If-Match: %v", err)
	}
	encoded, err := json.Marshal(p.Variants["retail"])
	if err != nil {
		t.Fatal(err)
	}
	members := keysOf(t, encoded)
	currentFields, previousFields := keysOf(t, members["current"]), keysOf(t, members["previous"])
	if len(members) != 2 || len(currentFields) != 4 || len(previousFields) != 2 ||
		currentFields["host"] == nil || currentFields["app"] == nil || currentFields["revision"] == nil || currentFields["digest"] == nil ||
		previousFields["revision"] == nil || previousFields["digest"] == nil ||
		strings.Contains(string(encoded), "Retail card") ||
		strings.Contains(string(encoded), "second document") || strings.Contains(string(encoded), owner) {
		t.Fatal("stored variant contains fields beyond the two references")
	}
	if err := client.PublishVariant(ctx, social.VariantTransition{
		ProfileID: "sample", Circle: "retail", Card: retail, Expected: &second, Desired: &first,
	}); err != nil {
		t.Fatal(err)
	}
	p, _, err = client.GetSelfWithETag(ctx)
	if err != nil || p.Variants["retail"] != first || p.Variants["region"] != regionPage {
		t.Fatalf("one-circle undo: %#v, %v", p.Variants, err)
	}
	legacy := []byte(`{"visibility":"public","cards":{"retail":{"display_name":"Retail card"},"region":{"display_name":"Changed"}}}`)
	if status, _, _ := rawDo(t, "PUT", f.URL()+"/api/v1/profile", owner, legacy, map[string]string{"If-Match": etag}); status != 412 {
		t.Fatalf("undo did not move ETag: %d", status)
	}
	_, etag, _ = client.GetSelfWithETag(ctx)
	status, _, body := rawDo(t, "PUT", f.URL()+"/api/v1/profile", owner, legacy, map[string]string{"If-Match": etag})
	var persisted social.Profile
	if status != 200 || json.Unmarshal(body, &persisted) != nil || len(persisted.Variants) != 1 || persisted.Variants["retail"] != first {
		t.Fatal("legacy write did not preserve the unchanged circle and clear the changed circle")
	}
	_, etag, _ = client.GetSelfWithETag(ctx)
	status, _, body = rawDo(t, "PUT", f.URL()+"/api/v1/profile", owner, []byte(`{"visibility":"public","cards":{}}`), map[string]string{"If-Match": etag})
	if status != 200 || keysOf(t, body)["variants"] != nil {
		t.Fatal("removed card retained a variant")
	}
}

func TestVariantMapWireValidation(t *testing.T) {
	f := cloudboxfake.New(t)
	const email = "owner@example.invalid"
	token := f.AddOwner(email)
	f.SeedProfile(email, social.Profile{ID: "profile-page", Visibility: "public",
		Cards: map[string]social.Card{"public": {DisplayName: "Public"}}})
	client := &social.Client{BaseURL: f.URL(), Token: token}
	digest := profilepage.Digest([]byte("fixture"))
	valid := `{"current":{"host":"owner-host","app":"profile","revision":"rev:1_A.2-3","digest":"` + digest +
		`"},"previous":{"revision":"previous","digest":"` + digest + `"}}`
	base := `{"visibility":"public","cards":{"public":{"display_name":"Public"}}`
	for _, tc := range []struct {
		name, entry string
		key         string
		status      int
	}{
		{"unknown key", valid, "unregistered", 422},
		{"unknown entry member", strings.Replace(valid, `{"current":`, `{"extra":true,"current":`, 1), "public", 400},
		{"obsolete locator", strings.Replace(valid, `"host":`, `"locator":`, 1), "public", 400},
		{"predecessor host", strings.Replace(valid, `"previous":{`, `"previous":{"host":"owner-host",`, 1), "public", 400},
		{"bad host", strings.Replace(valid, "owner-host", "owner/host", 1), "public", 422},
		{"bad app", strings.Replace(valid, `"app":"profile"`, `"app":".."`, 1), "public", 422},
		{"bad revision", strings.Replace(valid, "rev:1_A.2-3", strings.Repeat("r", 129), 1), "public", 422},
		{"bad digest", strings.Replace(valid, digest, "sha256:123", 1), "public", 422},
		{"valid", valid, "public", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, etag, err := client.GetSelfWithETag(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			raw := base + `,"variants":{"` + tc.key + `":` + tc.entry + `}}`
			status, _, _ := rawDo(t, http.MethodPut, f.URL()+"/api/v1/profile", token, []byte(raw), map[string]string{"If-Match": etag})
			if status != tc.status {
				t.Fatalf("got %d, want %d", status, tc.status)
			}
		})
	}
	for _, tc := range []struct {
		payload string
		kept    bool
	}{{base + "}", true}, {base + `,"variants":{}}`, false}} {
		_, etag, err := client.GetSelfWithETag(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		status, _, body := rawDo(t, http.MethodPut, f.URL()+"/api/v1/profile", token, []byte(tc.payload), map[string]string{"If-Match": etag})
		if status != 200 || (keysOf(t, body)["variants"] != nil) != tc.kept {
			t.Fatalf("unexpected variant state after write: HTTP %d", status)
		}
	}
}

func TestVariantViewerMount(t *testing.T) {
	const ownerEmail = "owner@example.invalid"
	f := cloudboxfake.New(t)
	owner := f.AddOwner(ownerEmail)
	f.PairHost(t, owner, "paired-host")
	f.SetProfileHostState("paired-host", time.Now(), time.Minute, true, false)
	public := "<!doctype html><html lang=en><head><title>Public</title><style>p{color:black}</style></head><body><p>Public sentinel</p></body></html>"
	private := strings.ReplaceAll(public, "Public", "Private")
	pubRef := artifact(t, "public", "1", public)
	privRef := artifact(t, "private", "2", private)
	f.SeedProfile(ownerEmail, social.Profile{ID: "profile-page", Visibility: "public", Cards: map[string]social.Card{
		"public": {DisplayName: "Public default"}, "private": {DisplayName: "Private default"},
	}, Variants: map[string]social.Variant{"public": {Current: pubRef}, "private": {Current: privRef}}})
	f.MountProfileApp("", "paired-host", "public", ownerEmail, "public", func(_ context.Context, rev string) (io.ReadCloser, error) {
		if rev != strings.Repeat("1", 40) {
			return nil, errors.New("unknown revision")
		}
		return io.NopCloser(strings.NewReader(public)), nil
	})
	f.MountProfileApp("", "paired-host", "private", ownerEmail, "private", func(context.Context, string) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(private)), nil
	})
	privateMember := f.AddOwner("private-member@example.invalid")
	addMember(t, f, owner, privateMember, "private-member@example.invalid", "private")
	otherMember := f.AddOwner("other-member@example.invalid")
	addMember(t, f, owner, otherMember, "other-member@example.invalid", "region")
	reversed := f.AddOwner("reversed@example.invalid")
	addMember(t, f, reversed, owner, ownerEmail, "private")
	pending := f.AddOwner("pending@example.invalid")
	invite, _ := json.Marshal(map[string]any{"email": "pending@example.invalid", "circle": "private", "notify": false})
	if status, _, _ := rawDo(t, http.MethodPost, f.URL()+"/api/v1/members", owner, invite,
		map[string]string{"Content-Type": "application/json"}); status/100 != 2 {
		t.Fatalf("pending invitation: %d", status)
	}
	for _, token := range []string{"", owner, otherMember, reversed, pending} {
		status, headers, body := rawDo(t, http.MethodGet, f.URL()+"/profile-page?circle=private&digest="+privRef.Digest, token, nil, nil)
		if status != 200 || string(body) != public || headers.Get("Cache-Control") != "private, no-store" {
			t.Fatalf("viewer response %d %q", status, body)
		}
		status, head, body := rawDo(t, http.MethodHead, f.URL()+"/profile-page", token, nil, nil)
		if status != 200 || len(body) != 0 || head.Get("Content-Length") != headers.Get("Content-Length") {
			t.Fatalf("viewer HEAD %d %q", status, body)
		}
	}
	status, _, body := rawDo(t, http.MethodGet, f.URL()+"/profile-page?circle=public", privateMember, nil, nil)
	if status != 200 || string(body) != private {
		t.Fatal("the explicitly assigned private member did not receive the eligible page")
	}
	client := &social.Client{BaseURL: f.URL(), Token: owner}
	visibility := social.VisibilityPrivate
	if _, err := client.UpdateSelf(context.Background(), social.ProfileUpdate{Visibility: &visibility}); err != nil {
		t.Fatal(err)
	}
	status, headers, hidden := rawDo(t, http.MethodGet, f.URL()+"/profile-page", privateMember, nil, nil)
	missing, missingHeaders, missingBody := rawDo(t, http.MethodGet, f.URL()+"/unknown", privateMember, nil, nil)
	if status != 404 || missing != status || string(hidden) != string(missingBody) ||
		headers.Get("Cache-Control") != missingHeaders.Get("Cache-Control") ||
		headers.Get("Content-Type") != missingHeaders.Get("Content-Type") {
		t.Fatal("hidden viewer response differed from unknown")
	}
	visibility = social.VisibilityPublic
	if _, err := client.UpdateSelf(context.Background(), social.ProfileUpdate{Visibility: &visibility}); err != nil {
		t.Fatal(err)
	}
	status, _, body = rawDo(t, http.MethodGet, f.URL()+"/matrix/h/paired-host/app/private/index.html?digest="+privRef.Digest, owner, nil, nil)
	if status != 404 || strings.Contains(string(body), "Private") {
		t.Fatal("ordinary app mount exposed an approved object")
	}
	for method, route := range map[string]string{http.MethodPost: profilepage.ReadPath, http.MethodGet: profilepage.ObjectPath} {
		raw, _ := json.Marshal(profilepage.ReadRequest{Revision: privRef.Revision, Circle: "private", Digest: privRef.Digest, Request: "forged"})
		status, _, body = rawDo(t, method, f.URL()+"/matrix/h/paired-host/app/private"+route, owner, raw, map[string]string{
			profilepage.ServingHeader: profilepage.ServingStamp, profilepage.RequestHeader: "forged", profilepage.ReadHeader: "forged",
		})
		if status != 404 || strings.Contains(string(body), "Private") {
			t.Fatal("caller-supplied serving stamp reached the profile app")
		}
	}
	f.MountProfileApp("", "paired-host", "public", ownerEmail, "public", func(context.Context, string) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(private)), nil
	})
	status, _, body = rawDo(t, http.MethodGet, f.URL()+"/profile-page", "", nil, nil)
	if status != 200 || !strings.Contains(string(body), "Public default") || strings.Contains(string(body), "Private") {
		t.Fatal("mismatched object escaped fallback")
	}
}

func TestVariantServesMaximumCardAndFallsBackOffline(t *testing.T) {
	const ownerEmail, ownerHost, app = "owner@example.invalid", "paired-host", "profile"
	f := cloudboxfake.New(t)
	owner := f.AddOwner(ownerEmail)
	now := time.Now()
	f.SetNow(func() time.Time { return now })

	maxURL := func(n int) string {
		const prefix = "https://example.invalid/"
		return prefix + strings.Repeat("x", n-len(prefix))
	}
	selected := social.Card{DisplayName: strings.Repeat("&", card.MaxDisplayName), Embed: maxURL(card.MaxURLLen)}
	for range card.MaxListItems {
		const domain = "@example.invalid"
		selected.Emails = append(selected.Emails, strings.Repeat("a", card.MaxItemLen-len(domain))+domain)
		selected.Phones = append(selected.Phones, "+"+strings.Repeat("1", card.MaxItemLen-1))
		selected.Links = append(selected.Links, maxURL(card.MaxItemLen))
	}
	for range card.MaxAgents {
		selected.Agents = append(selected.Agents, social.AgentEntry{
			Name:       "agent:" + strings.Repeat("x", card.MaxAgentName-len("agent:")),
			A2ACardURL: maxURL(card.MaxURLLen), MCPEndpoint: maxURL(card.MaxURLLen), SphereChat: true,
		})
	}
	document, err := profilepage.Render([]byte("headings: {contact: Approved contacts}"), selected, strings.Repeat("1", 40))
	if err != nil || len(document) <= profilepage.MaxMarkup || len(document) > profilepage.BufferLimit(selected) {
		t.Fatalf("invalid maximum-card fixture: %d bytes, %v", len(document), err)
	}
	ref := artifact(t, app, "1", string(document))
	f.SeedProfile(ownerEmail, social.Profile{ID: "business", Visibility: "public",
		Cards: map[string]social.Card{"public": selected}, Variants: map[string]social.Variant{"public": {Current: ref}}})
	var reads atomic.Int32
	read := func(context.Context, string) (io.ReadCloser, error) {
		reads.Add(1)
		return io.NopCloser(strings.NewReader(string(document))), nil
	}
	f.MountProfileApp("", ownerHost, app, ownerEmail, "public", read)
	defaultPage := profilepage.RenderDefault(selected)
	get := func(want []byte, wantReads int32) http.Header {
		t.Helper()
		status, headers, body := rawDo(t, http.MethodGet, f.URL()+"/business", "", nil, nil)
		if status != 200 || string(body) != string(want) || reads.Load() != wantReads {
			t.Fatalf("HTTP %d, body bytes %d (want %d), object reads %d (want %d)", status, len(body), len(want), reads.Load(), wantReads)
		}
		return headers
	}
	f.SetProfileHostState(ownerHost, now, time.Minute, true, false)
	get(defaultPage, 0) // no host registration
	f.PairHost(t, owner, ownerHost)
	for _, tc := range []struct {
		lastPoll          time.Time
		tunnel, departing bool
	}{
		{now, false, false},
		{now, true, true},
		{time.Time{}, true, false},
		{now.Add(-3 * time.Minute), true, false},
	} {
		f.SetProfileHostState(ownerHost, tc.lastPoll, time.Minute, tc.tunnel, tc.departing)
		get(defaultPage, 0)
	}
	f.SetProfileHostState(ownerHost, now, time.Minute, true, false)
	f.MountProfileApp("satellite", ownerHost, app, ownerEmail, "public", read)
	get(defaultPage, 0)
	f.MountProfileApp("", ownerHost, app, ownerEmail, "public", read)
	defaultHeaders := get(document, 2)
	f.MountProfileApp("", ownerHost, app, ownerEmail, "public", func(ctx context.Context, rev string) (io.ReadCloser, error) {
		if reads.Load() == 2 {
			return read(ctx, rev)
		}
		reads.Add(1)
		return io.NopCloser(io.MultiReader(strings.NewReader("partial approved bytes"), interruptedProfileRead{})), nil
	})
	fallbackHeaders := get(defaultPage, 4)
	for _, key := range []string{"Cache-Control", "Content-Type", "Content-Length", "Content-Security-Policy", "X-Content-Type-Options"} {
		if defaultHeaders.Get(key) != fallbackHeaders.Get(key) {
			t.Fatalf("variant and fallback differed on %s", key)
		}
	}
}

type interruptedProfileRead struct{}

func (interruptedProfileRead) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
