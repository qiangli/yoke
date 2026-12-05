package social

import (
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
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	const address = "https://github.com/fixture/storage.git"
	_, _, err := checkCircleStore(t.Context(), address, true, true, nil, "", VerifyStorageFix(address))
	if err == nil || !strings.Contains(err.Error(), "["+StorageUnreachable+"]") ||
		!strings.Contains(err.Error(), "bashy ask --channel rendezvous --kind secret --name GH_TOKEN") ||
		!strings.Contains(err.Error(), VerifyStorageFix(address)) {
		t.Fatalf("missing credential: %v", err)
	}
}
