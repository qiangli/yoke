package social_test

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
	"github.com/qiangli/yoke/pkg/social"
	"github.com/qiangli/yoke/pkg/social/card"
	"github.com/qiangli/yoke/pkg/social/issuerfake"
)

func TestDirectoryIssuerEnrollmentAndRefusals(t *testing.T) {
	box := cloudboxfake.New(t)
	issuer := issuerfake.New(t)
	now := time.Date(2026, 12, 15, 20, 0, 0, 0, time.UTC)
	issuer.SetNow(func() time.Time { return now })
	issuer.SetTTL(2 * time.Hour)

	const (
		publisherEmail = "maker@example.invalid"
		personID       = "p-maker"
		issuerToken    = "iss-tok-maker"
	)
	boxToken := box.AddOwner(publisherEmail)
	profile := card.Profile{
		ID: personID,
		Cards: map[string]card.Card{
			"public":  {DisplayName: "Maker", Bio: "Organize events", Emails: []string{publisherEmail}},
			"private": {Bio: "internal"},
		},
	}
	box.SeedProfile(publisherEmail, profile)
	pub1, priv1, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	listing := card.NewListing(box.URL(), profile, "club", "Club").Sign(priv1)
	client := social.Client{BaseURL: box.URL(), Token: boxToken}
	if err := client.PublishListing(t.Context(), listing); err != nil {
		t.Fatal(err)
	}

	// Exact person lookup returns the publisher without exposing private email.
	byPerson, err := social.LookupDirectoryPerson(t.Context(), box.URL(), personID)
	if err != nil || len(byPerson) != 1 || byPerson[0].Person != personID {
		t.Fatalf("LookupDirectoryPerson: %v, %v", byPerson, err)
	}

	// Unregistered token is refused (no TOFU at the authority).
	if _, err := social.EnrollDirectoryKey(t.Context(), issuer.URL(), "unregistered", box.URL(), personID, issuer.PublicKey(), priv1); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("expected unauthorized refusal, got %v", err)
	}

	issuer.AuthorizePublisher(issuerToken, box.URL(), personID)

	// Wrong origin or wrong profile for that token is refused.
	if _, err := social.EnrollDirectoryKey(t.Context(), issuer.URL(), issuerToken, box.URL(), "p-other", issuer.PublicKey(), priv1); err == nil {
		t.Fatal("accepted enrollment for unauthorized profile")
	}

	//Forged PoP signature (signing challenge with a different private key) is refused.
	_, otherPriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	chBody, _ := json.Marshal(card.EnrollmentChallengeRequest{Directory: box.URL(), Person: personID, PublicKey: pub1})
	req, _ := http.NewRequest(http.MethodPost, issuer.URL()+card.DirectoryEnrollmentChallengePath, bytes.NewReader(chBody))
	req.Header.Set("Authorization", "Bearer "+issuerToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("challenge: %v %v", resp, err)
	}
	var ch card.EnrollmentChallenge
	_ = json.NewDecoder(resp.Body).Decode(&ch)
	resp.Body.Close()

	badSig, err := card.SignEnrollmentPoP(otherPriv, issuer.URL(), box.URL(), personID, ch.Nonce)
	if err != nil {
		t.Fatal(err)
	}
	enrBody, _ := json.Marshal(card.EnrollmentRequest{Directory: box.URL(), Person: personID, PublicKey: pub1, Nonce: ch.Nonce, PoPSignature: badSig})
	putReq, _ := http.NewRequest(http.MethodPut, issuer.URL()+card.DirectoryEnrollmentPath, bytes.NewReader(enrBody))
	putReq.Header.Set("Authorization", "Bearer "+issuerToken)
	putResp, err := http.DefaultClient.Do(putReq)
	if err != nil {
		t.Fatal(err)
	}
	putResp.Body.Close()
	if putResp.StatusCode != http.StatusForbidden {
		t.Fatalf("forged PoP status = %d, want 403", putResp.StatusCode)
	}

	// Replaying the consumed single-use nonce with a valid signature is also refused.
	goodSig, _ := card.SignEnrollmentPoP(priv1, issuer.URL(), box.URL(), personID, ch.Nonce)
	replayBody, _ := json.Marshal(card.EnrollmentRequest{Directory: box.URL(), Person: personID, PublicKey: pub1, Nonce: ch.Nonce, PoPSignature: goodSig})
	replayReq, _ := http.NewRequest(http.MethodPut, issuer.URL()+card.DirectoryEnrollmentPath, bytes.NewReader(replayBody))
	replayReq.Header.Set("Authorization", "Bearer "+issuerToken)
	replayResp, err := http.DefaultClient.Do(replayReq)
	if err != nil {
		t.Fatal(err)
	}
	replayResp.Body.Close()
	if replayResp.StatusCode != http.StatusForbidden {
		t.Fatalf("replayed challenge status = %d, want 403", replayResp.StatusCode)
	}

	// Valid PoP enrollment succeeds and never leaks private email.
	issuer.SetNow(func() time.Time { return time.Now().UTC() })
	enrolled, err := social.EnrollDirectoryKey(t.Context(), issuer.URL(), issuerToken, box.URL(), personID, issuer.PublicKey(), priv1)
	if err != nil {
		t.Fatalf("EnrollDirectoryKey: %v", err)
	}
	rawEnroll, _ := json.Marshal(enrolled)
	if strings.Contains(string(rawEnroll), publisherEmail) {
		t.Fatalf("enrollment leaked private email: %s", rawEnroll)
	}

	// Anonymous buyer fetch verifies under pretrusted issuer key and rejects untrusted issuer key.
	fetched, err := social.FetchDirectoryEnrollment(t.Context(), issuer.URL(), issuer.PublicKey(), box.URL(), personID)
	if err != nil || !bytes.Equal(fetched.PublicKey, pub1) || fetched.Serial != 1 {
		t.Fatalf("FetchDirectoryEnrollment: %+v, %v", fetched, err)
	}
	wrongRootPub, _, _ := ed25519.GenerateKey(nil)
	if _, err := social.FetchDirectoryEnrollment(t.Context(), issuer.URL(), wrongRootPub, box.URL(), personID); err == nil || !strings.Contains(err.Error(), "signature") {
		t.Fatalf("expected untrusted issuer key failure, got %v", err)
	}

	// Expiry refusal.
	if err := fetched.Verify(issuer.URL(), issuer.PublicKey(), box.URL(), personID, fetched.ExpiresAt.Add(time.Second)); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expected expiry refusal, got %v", err)
	}

	// Revocation refusal.
	if !issuer.Revoke(box.URL(), personID) {
		t.Fatal("Revoke returned false")
	}
	if _, err := social.FetchDirectoryEnrollment(t.Context(), issuer.URL(), issuer.PublicKey(), box.URL(), personID); err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("expected revocation refusal, got %v", err)
	}
}
