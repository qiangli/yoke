package fleet

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
	"github.com/qiangli/yoke/pkg/social/card"
)

func TestDirectoryReleaseInstall(t *testing.T) {
	box := cloudboxfake.New(t)
	const owner = "owner@example.invalid"
	token := box.AddOwner(owner)
	profile := card.Profile{ID: "maker", Cards: map[string]card.Card{"public": {DisplayName: "Maker"}}}
	box.SeedProfile(owner, profile)
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	listing := card.NewListing(box.URL(), profile, "club", "Club").Sign(priv)
	put := func(route, credential string, body any) int {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPut, route, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+credential)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if status := put(box.URL()+card.DirectoryPath, token, listing); status != 200 {
		t.Fatalf("publish: %d", status)
	}
	snapshot := ShapedSnapshot{Revision: strings.Repeat("a", 40), Files: []SnapshotFile{{Path: "public/index.html", Mode: "0100644", Content: []byte("approved")}}}
	release, err := (DirectoryRelease{Source: listing.Source, Snapshot: snapshot}).Sign(priv)
	if err != nil {
		t.Fatal(err)
	}
	route := listing.Source + "/release"
	if status := put(route, box.AddOwner("other@example.invalid"), release); status != 403 {
		t.Fatalf("foreign publication: %d", status)
	}

	buyer := t.TempDir()
	t.Setenv("HOME", buyer)
	t.Setenv("BASHY_HOME", buyer)
	t.Setenv("XDG_CONFIG_HOME", buyer)
	dir := filepath.Join(buyer, "outpost")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	pairing := fmt.Sprintf(`{"cloudbox":{"host":"buyer","portal_url":%q,"token":"fixture"}}`, box.URL())
	if err := os.WriteFile(filepath.Join(dir, "agent.json"), []byte(pairing), 0600); err != nil {
		t.Fatal(err)
	}
	catalog := New(WithRoot(t.TempDir()))
	app := App{Name: "copy", Type: AppTypeShaped, Source: listing.Source}
	lookup := func(base, person string) (ed25519.PublicKey, error) {
		if base != box.URL() || person != profile.ID {
			t.Fatalf("wrong identity: %s %s", base, person)
		}
		return pub, nil
	}
	refuse := func(err error, want string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("want %q, got %v", want, err)
		}
		if _, ok := catalog.App(app.Name); ok {
			t.Fatal("registered unverified app")
		}
		if _, err := os.Stat(shapedManagedDir(app.Name)); !os.IsNotExist(err) {
			t.Fatal("unverified checkout")
		}
	}
	refuse(catalog.SaveApp(app), "trusted card key")
	refuse(catalog.saveApp(app, func(string, string) (ed25519.PublicKey, error) {
		return make(ed25519.PublicKey, ed25519.PublicKeySize), nil
	}), "does not match")
	upload := func(r DirectoryRelease) {
		t.Helper()
		if status := put(route, token, r); status != 204 {
			t.Fatalf("upload: %d", status)
		}
	}
	bad := release
	bad.Snapshot.Files = []SnapshotFile{{Path: "public/index.html", Mode: "0100644", Content: []byte("altered")}}
	upload(bad)
	refuse(catalog.saveApp(app, lookup), "invalid directory release signature")
	bad = release
	bad.Snapshot.Revision = strings.Repeat("b", 40)
	upload(bad)
	refuse(catalog.saveApp(app, lookup), "invalid directory release signature")
	bad = release
	bad.Source += "-other"
	bad, err = bad.Sign(priv)
	if err != nil {
		t.Fatal(err)
	}
	upload(bad)
	refuse(catalog.saveApp(app, lookup), "invalid directory release signature")
	upload(release)
	if err := catalog.saveApp(app, lookup); err != nil {
		t.Fatal(err)
	}
	got, ok := catalog.App(app.Name)
	if !ok || !got.SignatureVerified || got.VerifiedRevision != snapshot.Revision || got.Upstream != listing.Source {
		t.Fatalf("wrong receipt: %+v", got)
	}
	if data, err := os.ReadFile(filepath.Join(got.Source, "public", "index.html")); err != nil || string(data) != "approved" {
		t.Fatalf("wrong checkout: %q, %v", data, err)
	}
}
