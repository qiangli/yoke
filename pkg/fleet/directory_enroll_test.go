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
	"github.com/qiangli/yoke/pkg/social/issuerfake"
)

func putJSONForTest(t *testing.T, route, credential string, body any) int {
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

func TestFreshBuyerDirectoryEnrollmentAndKeyChange(t *testing.T) {
	box := cloudboxfake.New(t)
	issuer := issuerfake.New(t)

	const (
		publisherEmail = "maker@example.invalid"
		personID       = "p-maker"
		issuerToken    = "issuer-maker-token"
	)
	boxToken := box.AddOwner(publisherEmail)
	profile := card.Profile{ID: personID, Cards: map[string]card.Card{"public": {DisplayName: "Maker", Bio: "Organize events"}}}
	box.SeedProfile(publisherEmail, profile)
	issuer.AuthorizePublisher(issuerToken, box.URL(), personID)

	pub1, priv1, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	listing1 := card.NewListing(box.URL(), profile, "club", "Club").Sign(priv1)
	if status := putJSONForTest(t, box.URL()+card.DirectoryPath, boxToken, listing1); status != http.StatusOK {
		t.Fatalf("publish listing status = %d", status)
	}
	snapshot := ShapedSnapshot{
		Revision: strings.Repeat("c", 40),
		Files:    []SnapshotFile{{Path: "public/index.html", Mode: "0100644", Content: []byte("approved-v1")}},
	}
	uploadRelease := func(r DirectoryRelease) {
		t.Helper()
		if status := putJSONForTest(t, listing1.Source+"/release", boxToken, r); status != http.StatusNoContent {
			t.Fatalf("upload release status = %d", status)
		}
	}
	rel1, err := (DirectoryRelease{Source: listing1.Source, Snapshot: snapshot}).Sign(priv1)
	if err != nil {
		t.Fatal(err)
	}
	uploadRelease(rel1)

	// Fresh buyer home: no trusted-directory-contacts.json, no copied publisher key.
	buyerHome := t.TempDir()
	t.Setenv("HOME", buyerHome)
	t.Setenv("BASHY_HOME", buyerHome)
	t.Setenv("XDG_CONFIG_HOME", buyerHome)
	outpostDir := filepath.Join(buyerHome, "outpost")
	if err := os.MkdirAll(outpostDir, 0o700); err != nil {
		t.Fatal(err)
	}
	pairing := fmt.Sprintf(`{"cloudbox":{"host":"buyer","portal_url":%q,"token":"buyer-tok"}}`, box.URL())
	if err := os.WriteFile(filepath.Join(outpostDir, "agent.json"), []byte(pairing), 0o600); err != nil {
		t.Fatal(err)
	}
	catalog := New(WithRoot(t.TempDir()))
	app := App{Name: "club-copy", Type: AppTypeShaped, Source: listing1.Source}

	// Before issuer config or enrollment, contact and install both refuse.
	if _, err := VerifyTrustedDirectoryPerson(t.Context(), box.URL(), personID); err == nil || !strings.Contains(err.Error(), "missing trusted card key") {
		t.Fatalf("expected missing trusted card key before confirm, got %v", err)
	}
	if err := catalog.SaveApp(app); err == nil || !strings.Contains(err.Error(), "missing trusted card key") {
		t.Fatalf("expected install refusal before confirm, got %v", err)
	}
	if _, _, _, err := VerifyDirectoryPublisherEnrollment(t.Context(), box.URL(), personID); err == nil || !strings.Contains(err.Error(), "no pretrusted directory issuer") {
		t.Fatalf("expected unconfigured issuer refusal, got %v", err)
	}

	// Configure ONLY the pretrusted independent authority root (never publisher keys).
	if err := SaveDirectoryIssuer(issuer.URL(), issuer.PublicKey()); err != nil {
		t.Fatal(err)
	}

	// Publisher not yet enrolled at the issuer -> buyer verification fails closed.
	if _, _, _, err := VerifyDirectoryPublisherEnrollment(t.Context(), box.URL(), personID); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("expected unenrolled publisher refusal, got %v", err)
	}

	// Publisher enrolls pub1 at the independent authority with PoP.
	if _, err := card.EnrollDirectoryKey(t.Context(), issuer.URL(), issuerToken, box.URL(), personID, issuer.PublicKey(), priv1); err != nil {
		t.Fatal(err)
	}

	// Compromised hub substitutes its own signed listing key -> buyer verification refuses before consent!
	_, roguePriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	rogueListing := card.NewListing(box.URL(), profile, "club", "Club").Sign(roguePriv)
	box.ReplaceDirectoryListingForTest(rogueListing)
	if _, _, _, err := VerifyDirectoryPublisherEnrollment(t.Context(), box.URL(), personID); err == nil || !strings.Contains(err.Error(), "does not match pretrusted issuer") {
		t.Fatalf("expected hub key substitution refusal, got %v", err)
	}

	// Restore authentic listing1 -> verification succeeds, still does NOT write trust file until consent!
	box.ReplaceDirectoryListingForTest(listing1)
	verifiedListing, verifiedEnroll, digest1, err := VerifyDirectoryPublisherEnrollment(t.Context(), box.URL(), personID)
	if err != nil || digest1 == "" || !bytes.Equal(verifiedEnroll.PublicKey, pub1) {
		t.Fatalf("VerifyDirectoryPublisherEnrollment: %v", err)
	}
	if _, err := VerifyTrustedDirectoryPerson(t.Context(), box.URL(), personID); err == nil {
		t.Fatal("VerifyDirectoryPublisherEnrollment must not persist trust before buyer consent")
	}

	// After buyer approves digest1 via normal path, SaveTrustedDirectoryContact persists exact tuple + issuer.
	if err := SaveTrustedDirectoryContact(box.URL(), personID, verifiedListing.PublicKey); err != nil {
		t.Fatal(err)
	}

	// Deleting directory-issuer.json after confirmation still fails closed (recorded Issuer on contact entry).
	issuerCfgPath, err := directoryIssuerConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(issuerCfgPath); err != nil {
		t.Fatal(err)
	}
	if err := VerifyDirectoryContact(box.URL(), personID, listing1); err == nil || !strings.Contains(err.Error(), "no pretrusted directory issuer") {
		t.Fatalf("expected fail-closed refusal when issuer config removed, got %v", err)
	}
	if err := catalog.SaveApp(app); err == nil || !strings.Contains(err.Error(), "no pretrusted directory issuer") {
		t.Fatalf("expected install refusal when issuer config removed, got %v", err)
	}
	if err := SaveDirectoryIssuer(issuer.URL(), issuer.PublicKey()); err != nil {
		t.Fatal(err)
	}

	// Same verified binding now gates BOTH contact/invite (VerifyTrustedDirectoryPerson + VerifyDirectoryContact) AND approved install (SaveApp).
	if got, err := VerifyTrustedDirectoryPerson(t.Context(), box.URL(), personID); err != nil || got.Source != listing1.Source {
		t.Fatalf("VerifyTrustedDirectoryPerson after confirm: %+v, %v", got, err)
	}
	if err := catalog.SaveApp(app); err != nil {
		t.Fatalf("SaveApp after confirm: %v", err)
	}

	// Key change / replacement: publisher rotates to priv2, enrolls at issuer and updates listing + release.
	// Existing buyer trust file MUST reject the replaced key without sending or installing until re-confirmed!
	pub2, priv2, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	listing2 := card.NewListing(box.URL(), profile, "club", "Club").Sign(priv2)
	box.ReplaceDirectoryListingForTest(listing2)
	rel2, err := (DirectoryRelease{Source: listing2.Source, Snapshot: snapshot}).Sign(priv2)
	if err != nil {
		t.Fatal(err)
	}
	uploadRelease(rel2)
	if _, err := card.EnrollDirectoryKey(t.Context(), issuer.URL(), issuerToken, box.URL(), personID, issuer.PublicKey(), priv2); err != nil {
		t.Fatal(err)
	}

	if _, err := VerifyTrustedDirectoryPerson(t.Context(), box.URL(), personID); err == nil || !strings.Contains(err.Error(), "changed at pretrusted issuer") {
		t.Fatalf("expected replaced key refusal on contact before re-confirm, got %v", err)
	}
	app2 := App{Name: "club-copy-2", Type: AppTypeShaped, Source: listing2.Source}
	if err := catalog.SaveApp(app2); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("expected replaced key refusal on install before re-confirm, got %v", err)
	}

	// Re-verifying produces a distinct digest for pub2 (serial 2); saving after fresh approval updates cleanly without duplicate entries.
	_, verifiedEnroll2, digest2, err := VerifyDirectoryPublisherEnrollment(t.Context(), box.URL(), personID)
	if err != nil || digest2 == "" || digest2 == digest1 || !bytes.Equal(verifiedEnroll2.PublicKey, pub2) || verifiedEnroll2.Serial != 2 {
		t.Fatalf("re-verify rotated key: serial=%d digest2=%s err=%v", verifiedEnroll2.Serial, digest2, err)
	}
	if err := SaveTrustedDirectoryContact(box.URL(), personID, pub2); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyTrustedDirectoryPerson(t.Context(), box.URL(), personID); err != nil {
		t.Fatalf("VerifyTrustedDirectoryPerson after rotated key approval: %v", err)
	}
	if err := catalog.SaveApp(app2); err != nil {
		t.Fatalf("SaveApp after rotated key approval: %v", err)
	}

	// Revocation after buyer approval refuses invite, contact and install immediately.
	if !issuer.Revoke(box.URL(), personID) {
		t.Fatal("Revoke returned false")
	}
	if _, err := VerifyTrustedDirectoryPerson(t.Context(), box.URL(), personID); err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("expected revocation refusal on VerifyTrustedDirectoryPerson, got %v", err)
	}
	if err := VerifyDirectoryContact(box.URL(), personID, listing2); err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("expected revocation refusal on VerifyDirectoryContact, got %v", err)
	}
	app3 := App{Name: "club-copy-3", Type: AppTypeShaped, Source: listing2.Source}
	if err := catalog.SaveApp(app3); err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("expected revocation refusal on SaveApp, got %v", err)
	}
}
