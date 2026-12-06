package rclonestore

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestRcloneStoreProbeSteps(t *testing.T) {
	for _, fail := range []string{"", "write", "read", "delete"} {
		t.Run("failure="+fail, func(t *testing.T) {
			var steps []string
			var target, body string
			run := func(_ context.Context, args ...string) ([]byte, error) {
				var step string
				switch args[0] {
				case "copyto":
					step, target = "write", args[2]
					if !strings.HasPrefix(target, "gdrive:circles/family/") {
						t.Fatalf("probe outside circle folder: %q", target)
					}
					data, err := os.ReadFile(args[1])
					if err != nil {
						t.Fatal(err)
					}
					body = string(data)
				case "cat":
					step = "read"
				case "deletefile":
					step = "delete"
				default:
					t.Fatalf("unexpected rclone args: %v", args)
				}
				if step != "write" && args[1] != target {
					t.Fatalf("probe target = %q, want %q", args[1], target)
				}
				steps = append(steps, step)
				if step == fail {
					return nil, errors.New("fixture denied")
				}
				return []byte(body), nil
			}
			err := probeWithRunner(t.Context(), "rclone:gdrive:circles/family", run)
			want := []string{"write", "read", "delete"}
			if fail == "write" {
				want = want[:1]
			}
			if !reflect.DeepEqual(steps, want) {
				t.Fatalf("steps = %v, want %v", steps, want)
			}
			if fail == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			for _, want := range []string{fail, "fixture denied", "bashy rclone config", "bashy rclone lsd gdrive:"} {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("error %v lacks %q", err, want)
				}
			}
		})
	}
}
