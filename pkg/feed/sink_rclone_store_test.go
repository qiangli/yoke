package feed

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/qiangli/yoke/external/rclone"
)

const (
	fixtureStore = "rclone:gdrive:circles/family"
	fixturePath  = "rooms/room/msg/one.json"
)

func useRoomRcloneRunner(t *testing.T, run func(context.Context, ...string) ([]byte, error)) {
	t.Helper()
	old := runRoomRclone
	t.Cleanup(func() { runRoomRclone = old })
	runRoomRclone = run
}

func TestPutRcloneStoreFile(t *testing.T) {
	called := false
	useRoomRcloneRunner(t, func(_ context.Context, args ...string) ([]byte, error) {
		called = true
		if len(args) != 3 || args[0] != "copyto" || args[2] != "gdrive:circles/family/"+fixturePath {
			t.Fatalf("unexpected rclone args: %v", args)
		}
		data, err := os.ReadFile(args[1])
		if err != nil || string(data) != "post" {
			t.Fatalf("upload contents = %q, %v", data, err)
		}
		return nil, nil
	})
	if err := PutStoreFile(t.Context(), fixtureStore, fixturePath, []byte("post")); err != nil || !called {
		t.Fatalf("PutStoreFile ran copyto=%t, error=%v", called, err)
	}
}

func TestVisitRcloneStoreCursor(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	body, hash := "one", "hash-one"
	reads := 0
	useRoomRcloneRunner(t, func(_ context.Context, args ...string) ([]byte, error) {
		switch args[0] {
		case "lsjson":
			if !reflect.DeepEqual(args[1:], []string{"gdrive:circles/family/rooms", "-R", "--files-only", "--hash"}) {
				t.Fatalf("list args = %v", args)
			}
			return fmt.Appendf(nil, `[{"Path":"room/msg/one.json","Size":3,"Hashes":{"MD5":%q}},{"Path":"room/msg/large.json","Size":5}]`, hash), nil
		case "cat":
			if !reflect.DeepEqual(args[1:], []string{"gdrive:circles/family/" + fixturePath, "--count", "5"}) {
				t.Fatalf("read args = %v", args)
			}
			reads++
			return []byte(body), nil
		default:
			t.Fatalf("unexpected rclone args: %v", args)
			return nil, nil
		}
	})
	refused := errors.New("test: refuse oversized envelope")
	var delivered []string
	run := func() {
		t.Helper()
		err := VisitNewStoreFiles(t.Context(), fixtureStore, "rooms", 4, func(path string, data []byte) error {
			switch path {
			case fixturePath:
				delivered = append(delivered, string(data))
			case "rooms/room/msg/large.json":
				if data != nil {
					t.Fatalf("oversized file was loaded: %q", data)
				}
				return refused
			default:
				t.Fatalf("unexpected visit: %q", path)
			}
			return nil
		})
		if !errors.Is(err, refused) {
			t.Fatalf("oversized file should stay pending: %v", err)
		}
	}
	run()
	run()
	body, hash = "two", "hash-two"
	run()
	if !reflect.DeepEqual(delivered, []string{"one", "two"}) || reads != 2 {
		t.Fatalf("delivered %v, downloaded %d times", delivered, reads)
	}
}

func TestRcloneStoreMissingRemote(t *testing.T) {
	useRoomRcloneRunner(t, func(context.Context, ...string) ([]byte, error) {
		return nil, errors.New("didn't find section in config file")
	})
	err := PutStoreFile(t.Context(), fixtureStore, fixturePath, []byte("post"))
	for _, want := range []string{"not configured", "bashy rclone config create gdrive drive", "bashy rclone config create gdrive s3", "bashy rclone lsd gdrive:"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v lacks %q", err, want)
		}
	}
}

func TestRcloneLocalStoreRoundTrip(t *testing.T) {
	// Use exactly the managed binary used by the production runner, without downloads.
	t.Setenv("BASHY_OFFLINE", "1")
	if _, err := rclone.Path(t.Context(), ""); err != nil {
		t.Skipf("provisioned rclone unavailable: %v", err)
	}
	t.Setenv("BASHY_HOME", t.TempDir())
	address := "rclone::local:" + filepath.ToSlash(filepath.Join(t.TempDir(), "circle"))
	want := map[string]string{fixturePath: "first", "rooms/room/msg/two.json": "second"}
	var seen = map[string]string{}
	visit := func(path string, data []byte) error {
		if _, duplicate := seen[path]; duplicate {
			t.Fatalf("duplicate visit: %s", path)
		}
		seen[path] = string(data)
		return nil
	}
	for path, data := range want {
		if err := PutStoreFile(t.Context(), address, path, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := VisitNewStoreFiles(t.Context(), address, "rooms", 1024, visit); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(seen, want) {
		t.Fatalf("round trip = %v, want %v", seen, want)
	}
}
