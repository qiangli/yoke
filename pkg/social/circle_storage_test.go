package social

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestCircleStorageAddressTestOverride(t *testing.T) {
	local := filepath.Join(t.TempDir(), "test store.git")
	for _, tc := range []struct {
		address      string
		strict, test bool
	}{
		{"https://git.example.invalid/group/store.git", true, true},
		{local, false, true},
		{"http://localhost:8080/store.git", false, true},
		{"http://127.0.0.1:8080/store.git", false, true},
		{"http://[::1]:8080/store.git", false, true},
		{"http://localhost.example.invalid/store.git", false, false},
		{"http://localhost@remote.example.invalid/store.git", false, false},
		{"https://" + "user:password@git.example.invalid/group/store.git", false, false},
		{"relative/store.git", false, false},
		{local + "#fragment", false, false},
	} {
		t.Setenv(StorageTestOverride, "")
		if got := ValidCircleStorageAddress(tc.address); got != tc.strict {
			t.Errorf("default address %q: got %t, want %t", tc.address, got, tc.strict)
		}
		t.Setenv(StorageTestOverride, "1")
		if got := ValidCircleStorageAddress(tc.address); got != tc.test {
			t.Errorf("test address %q: got %t, want %t", tc.address, got, tc.test)
		}
	}
}

func TestCircleStorageMissingCredentialNamesApprovalPath(t *testing.T) {
	vault := httptest.NewServer(http.NotFoundHandler())
	defer vault.Close()
	t.Setenv("BASHY_CLOUDBOX_URL", vault.URL)
	t.Setenv("BASHY_SECRETS_TOKEN", "fixture-vault-token")
	const address = "https://github.com/fixture/storage.git"
	_, _, err := checkCircleStore(t.Context(), address, true, true, nil, "", VerifyStorageFix(address), false)
	if err == nil || !strings.Contains(err.Error(), "["+StorageUnreachable+"]") ||
		!strings.Contains(err.Error(), "bashy secret set github-circle-fixture.storage") ||
		!strings.Contains(err.Error(), VerifyStorageFix(address)) {
		t.Fatalf("missing credential: %v", err)
	}
}

func TestPrivateProfileOwnerCanSetAndReadStorage(t *testing.T) {
	profile := Profile{Visibility: VisibilityPrivate, Cards: map[string]Card{}}
	const store = "https://git.example.invalid/owner/outpost-store.git"
	if err := changeCircleStorage(&profile, OutpostStorageCircle, store); err != nil {
		t.Fatal(err)
	}
	if err := ValidateProfile(profile); err != nil {
		t.Fatalf("edited profile fails the profile wire validation: %v", err)
	}
	if got, err := OwnCircleStorage(profile, OutpostStorageCircle); got != store || err != nil {
		t.Fatalf("owner storage = %q, %v", got, err)
	}
	profile.Visibility = VisibilityMembers
	profile.Cards[PublicAudience] = Card{DisplayName: "Public"}
	for _, memberCircle := range []string{"outposts", "team", "owner"} {
		_, selected, visible := SelectCard(profile, "member@example.invalid", memberCircle, false, true)
		if !visible || len(selected.Links) != 0 {
			t.Errorf("member of %q got card %+v, visible %t", memberCircle, selected, visible)
		}
	}
}

func TestPrivateProfileRefusesMemberCircleStorage(t *testing.T) {
	const address = "https://git.example.invalid/owner/team.git"
	profile := Profile{Visibility: VisibilityPrivate, Cards: map[string]Card{
		"team": {Links: []string{address + circleStorageFragment + "team"}},
	}}
	if err := changeCircleStorage(&profile, "team", address); err == nil || !strings.Contains(err.Error(), "private") {
		t.Errorf("private profile accepted a member storage edit: %v", err)
	}
	// A private profile reads no member store: the refusal is the same
	// unavailable-store repair as on a profile whose link is simply unset.
	// Only the owner circle is exempt.
	if got, err := OwnCircleStorage(profile, "team"); got != "" || err == nil || !strings.Contains(err.Error(), "["+StorageMissing+"]") {
		t.Errorf("private profile member store = %q, %v", got, err)
	}
}

func TestPrivateProfileRejectsMemberStoreThatDuplicatesOwnerStore(t *testing.T) {
	const address = "https://github.com/fixture/circle.git"
	p := Profile{Visibility: VisibilityPrivate, Cards: map[string]Card{
		"owner": {Links: []string{address + "#bashy-circle-storage=owner"}},
		"team":  {Links: []string{address + "#bashy-circle-storage=team"}},
	}}
	if _, err := OwnCircleStorage(p, "team"); err == nil || !strings.Contains(err.Error(), "fix-hub-storage") {
		t.Fatalf("private member storage = %v", err)
	}
}

func TestRcloneCircleStorageAddress(t *testing.T) {
	for _, address := range []string{"rclone:gdrive:circles/family", "rclone:s3:bucket/family"} {
		if !ValidCircleStorageAddress(address) {
			t.Errorf("rejected %q", address)
			continue
		}
		p := Profile{Visibility: VisibilityMembers, Cards: map[string]Card{}}
		if err := changeCircleStorage(&p, "family", address); err != nil {
			t.Fatal(err)
		}
		if got, err := OwnCircleStorage(p, "family"); got != address || err != nil {
			t.Fatalf("saved address = %q, %v", got, err)
		}
		if err := changeCircleStorage(&p, "friends", address+"/"); err == nil {
			t.Fatal("accepted the same folder for another circle")
		}
	}
	for _, address := range []string{"rclone:gdrive:", "rclone:gdrive", "rclone::local:/tmp/circle",
		"rclone:s3,option=value:bucket/family", "rclone:gdrive:../family", "rclone:gdrive:family#fragment"} {
		if ValidCircleStorageAddress(address) {
			t.Errorf("accepted %q", address)
		}
	}
}

func TestVerifyRcloneCircleStorage(t *testing.T) {
	const address = "rclone:gdrive:circles/family"
	old := probeRcloneCircleStore
	t.Cleanup(func() { probeRcloneCircleStore = old })
	calls := 0
	probeRcloneCircleStore = func(_ context.Context, got string) error {
		calls++
		if got != address {
			t.Fatalf("probe address = %q, want %q", got, address)
		}
		return nil
	}
	asJSON, dryRun := true, false
	cmd := newCircleStorageCmd(nil, nil, &asJSON, &dryRun)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"verify", "--address", address})
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	var report storageReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || !report.Push || !report.Pull || report.Share != "unavailable from rclone" {
		t.Fatalf("probe calls = %d, report = %+v", calls, report)
	}
}
