package muslrt

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

type entry struct{ name, body, link string }

// testApk builds an .apk: several gzip members, the files in the last one.
func testApk(entries ...entry) []byte {
	member := func(es []entry) []byte {
		var tb bytes.Buffer
		tw := tar.NewWriter(&tb)
		for _, e := range es {
			if e.link != "" {
				tw.WriteHeader(&tar.Header{Name: e.name, Linkname: e.link, Mode: 0o777, Typeflag: tar.TypeSymlink})
				continue
			}
			tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0o755, Size: int64(len(e.body)), Typeflag: tar.TypeReg})
			tw.Write([]byte(e.body))
		}
		tw.Close()
		var gb bytes.Buffer
		zw := gzip.NewWriter(&gb)
		zw.Write(tb.Bytes())
		zw.Close()
		return gb.Bytes()
	}
	return append(append(member([]entry{{name: ".SIGN.RSA.x", body: "sig"}}), member([]entry{{name: ".PKGINFO", body: "info"}})...), member(entries)...)
}

func TestFileReadsTheLastMemberAndFollowsSymlinks(t *testing.T) {
	apk := testApk(entry{name: "usr/lib/libstdc++.so.6", link: "libstdc++.so.6.0.34"}, entry{name: "usr/lib/libstdc++.so.6.0.34", body: "CXX"},
		entry{name: "lib/ld-musl-aarch64.so.1", body: "LOADER"})
	if got, mode, err := File(apk, "usr/lib/libstdc++.so.6"); err != nil || string(got) != "CXX" || mode != 0o755 {
		t.Fatalf("File(symlink) = %q %v %v", got, mode, err)
	}
	if got, _, err := File(apk, "lib/ld-musl-aarch64.so.1"); err != nil || string(got) != "LOADER" {
		t.Fatalf("File = %q, %v", got, err)
	}
	if _, _, err := File(apk, "lib/missing"); err == nil {
		t.Fatal("a missing file must be an error")
	}
}

func TestEnsureLibsVerifiesInstallsAndIsOffline(t *testing.T) {
	apk := testApk(entry{name: "usr/lib/libzz-test.so.9", body: "ZZ"})
	sum := sha256.Sum256(apk)
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits++; w.Write(apk) }))
	defer srv.Close()
	dir := t.TempDir()
	libs := []Lib{{Soname: "libzz-test.so.9", Member: "usr/lib/libzz-test.so.9", Pkg: Package{Name: "zz", URL: srv.URL, SHA256: hex.EncodeToString(sum[:])}}}
	used, err := EnsureLibs(context.Background(), dir, libs)
	if err != nil || !used || hits != 1 {
		t.Fatalf("EnsureLibs = %v, %v (hits %d)", used, err, hits)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "libzz-test.so.9")); string(got) != "ZZ" {
		t.Fatalf("installed %q", got)
	}
	srv.Close()
	if used, err := EnsureLibs(context.Background(), dir, libs); err != nil || !used {
		t.Fatalf("second EnsureLibs must be a cache hit: %v, %v", used, err)
	}
	bad := []Lib{{Soname: "libyy.so", Member: "usr/lib/libzz-test.so.9", Pkg: Package{URL: "http://127.0.0.1:1/x", SHA256: "00"}}}
	if _, err := EnsureLibs(context.Background(), t.TempDir(), bad); err == nil {
		t.Fatal("an unreachable or unverified package must fail")
	}
}

func TestPinsAreWellFormed(t *testing.T) {
	for _, m := range []map[string]Package{musl, LibStdCxx, LibGcc, LibSSL, LibCrypto, LibPslNative} {
		for _, goarch := range []string{"amd64", "arm64"} {
			p, ok := m[goarch]
			if !ok || len(p.SHA256) != 64 || p.URL == "" || p.License == "" {
				t.Fatalf("%s pin malformed: %+v", goarch, p)
			}
		}
	}
}

// TestPinsArePublishedLive downloads every pin of every architecture. Alpine
// deletes a package from its mirrors when a newer revision is out, so a pin
// that was right can stop existing. Opt-in because it needs the network; the
// release checks run it.
func TestPinsArePublishedLive(t *testing.T) {
	if os.Getenv("BASHY_LIVE_PINS") != "1" {
		t.Skip("set BASHY_LIVE_PINS=1 to download every pinned Alpine package")
	}
	members := map[string]map[string]string{
		"musl":         {"arm64": "lib/ld-musl-aarch64.so.1", "amd64": "lib/ld-musl-x86_64.so.1"},
		"LibStdCxx":    {"arm64": "usr/lib/libstdc++.so.6", "amd64": "usr/lib/libstdc++.so.6"},
		"LibGcc":       {"arm64": "usr/lib/libgcc_s.so.1", "amd64": "usr/lib/libgcc_s.so.1"},
		"LibSSL":       {"arm64": "usr/lib/libssl.so.3", "amd64": "usr/lib/libssl.so.3"},
		"LibCrypto":    {"arm64": "usr/lib/libcrypto.so.3", "amd64": "usr/lib/libcrypto.so.3"},
		"LibPslNative": {"arm64": "usr/lib/libpsl-native.so", "amd64": "usr/lib/libpsl-native.so"},
	}
	for name, pins := range map[string]map[string]Package{
		"musl": musl, "LibStdCxx": LibStdCxx, "LibGcc": LibGcc,
		"LibSSL": LibSSL, "LibCrypto": LibCrypto, "LibPslNative": LibPslNative,
	} {
		for _, arch := range []string{"arm64", "amd64"} {
			t.Run(name+"/"+arch, func(t *testing.T) {
				t.Parallel()
				pin, ok := pins[arch]
				if !ok {
					t.Fatalf("%s has no pin for %s", name, arch)
				}
				apk, err := Fetch(t.Context(), pin)
				if err != nil {
					t.Fatalf("%v\nPin the revision Alpine publishes now in pkg/muslrt/muslrt.go; take its sha256 only after checking the package against Alpine's signed APKINDEX.", err)
				}
				if body, _, err := File(apk, members[name][arch]); err != nil || len(body) == 0 {
					t.Fatalf("%s: %d bytes, %v", members[name][arch], len(body), err)
				}
			})
		}
	}
}
