package fleet

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/qiangli/yoke/pkg/binmgr"
)

func upgradeFixture(t *testing.T, withChecksums bool, ensure func(context.Context, binmgr.Tool) (string, error), probe LiveProbe, approve func(context.Context, string, string, string, string, string) error) ([]Option, string) {
	t.Helper()
	platform := runtime.GOOS + "/" + runtime.GOARCH
	checksums := ""
	if withChecksums {
		checksums = "    checksums: https://vendor.test/releases/v{version}/SHA256SUMS\n"
	}
	doc := "name: fixture\nkind: cli\ncli:\n  binary: fixture\n  managed:\n    source: github-release\n    version: 1.0.0\n    license: MIT\n" + checksums +
		"    assets:\n      " + platform + ":\n        url: https://github.com/vendor/fixture/releases/download/v{version}/fixture-" + runtime.GOOS + "-" + runtime.GOARCH + ".tar.gz\n        sha256: " + strings.Repeat("1", 64) + "\n        member: fixture\n  launch:\n    exec: fixture --model {model} {prompt}\n"
	base := fstest.MapFS{
		"baseline/tools/fixture.yaml": {Data: []byte(doc)},
		"baseline/models/model.yaml":  {Data: []byte("name: model\nkind: subscription\n")},
		"baseline/agents/agent.yaml":  {Data: []byte("agents:\n  - name: fixture-agent\n    tool: fixture\n    model: model\n")},
	}
	root := t.TempDir()
	resolve := func(context.Context, Tool, string) (binmgr.Tool, error) {
		return binmgr.Tool{Name: "fixture", Version: "2.0.0", Assets: map[string]binmgr.Asset{
			platform: {URL: "https://vendor.test/fixture.tar.gz", SHA256: strings.Repeat("a", 64), Binary: "fixture"},
		}}, nil
	}
	return []Option{
		WithRoot(root), WithoutCloudOverlay(), WithBaselineFS(base), WithLiveProbe(probe),
		withUpgradeResolver(resolve), withUpgradeEnsure(ensure), WithUpgradeApproval(approve),
		WithUpgradeFeedback(func(string, []string, int, string, string) {}),
	}, root
}

func TestToolUpgradeWritesSparsePlatformOverlayAfterApproval(t *testing.T) {
	var gotDigest string
	var feedbackClass string
	opts, root := upgradeFixture(t, true,
		func(context.Context, binmgr.Tool) (string, error) { return "/managed/fixture", nil },
		func(context.Context, string, time.Duration) (string, string, bool) { return "ok", "", true },
		func(_ context.Context, tool, from, to, digest, undo string) error {
			if tool != "fixture" || from != "1.0.0" || to != "2.0.0" || !strings.Contains(undo, "tool rm fixture") {
				t.Fatalf("approval = %q %q %q %q", tool, from, to, undo)
			}
			gotDigest = digest
			return nil
		})
	opts = append(opts, WithUpgradeFeedback(func(_ string, _ []string, _ int, class, _ string) { feedbackClass = class }))

	got, err := UpgradeManagedTool(context.Background(), "fixture", "", false, opts...)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Upgraded || gotDigest != strings.Repeat("a", 64) || feedbackClass != "self-heal" {
		t.Fatalf("result = %+v, digest = %q, feedback = %q", got, gotDigest, feedbackClass)
	}
	body, err := os.ReadFile(filepath.Join(root, "tools", "fixture.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	for _, want := range []string{"overlay: true", "version: 2.0.0", runtime.GOOS + "/" + runtime.GOARCH, strings.Repeat("a", 64)} {
		if !strings.Contains(text, want) {
			t.Fatalf("overlay missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "launch:") || strings.Contains(text, "license:") {
		t.Fatalf("overlay is not sparse:\n%s", text)
	}
}

func TestToolUpgradeRollsBackOnDigestOrLiveVerifyFailure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		ensure func(context.Context, binmgr.Tool) (string, error)
		probe  LiveProbe
	}{
		{"checksum mismatch", func(context.Context, binmgr.Tool) (string, error) { return "", errors.New("sha256 mismatch") }, func(context.Context, string, time.Duration) (string, string, bool) { return "ok", "", true }},
		{"live verify", func(context.Context, binmgr.Tool) (string, error) { return "/managed/fixture", nil }, func(context.Context, string, time.Duration) (string, string, bool) {
			return "bad-model", "rejected", false
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts, root := upgradeFixture(t, true, tc.ensure, tc.probe, func(context.Context, string, string, string, string, string) error { return nil })
			if _, err := UpgradeManagedTool(context.Background(), "fixture", "", false, opts...); err == nil {
				t.Fatal("upgrade succeeded")
			}
			if _, err := os.Stat(filepath.Join(root, "tools", "fixture.yaml")); !os.IsNotExist(err) {
				t.Fatalf("failed upgrade left overlay: %v", err)
			}
		})
	}
}

func TestToolUpgradeRefusesMissingChecksumTemplateWithFix(t *testing.T) {
	opts, root := upgradeFixture(t, false, nil, nil, nil)
	opts = append(opts, withUpgradeResolver(nil))
	_, err := UpgradeManagedTool(context.Background(), "fixture", "", false, opts...)
	if err == nil || !strings.Contains(err.Error(), "add checksums:") {
		t.Fatalf("error = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, "tools", "fixture.yaml")); !os.IsNotExist(statErr) {
		t.Fatalf("refusal wrote overlay: %v", statErr)
	}
}

func TestToolUpgradeDutySkipsCurrentAndRespectsDeniedNeed(t *testing.T) {
	var approvals int
	opts, _ := upgradeFixture(t, true,
		func(context.Context, binmgr.Tool) (string, error) {
			t.Fatal("denied upgrade fetched artifact")
			return "", nil
		},
		func(context.Context, string, time.Duration) (string, string, bool) { return "ok", "", true },
		func(context.Context, string, string, string, string, string) error {
			approvals++
			return errors.New("upgrade denied")
		})
	// Mark the current managed pin as in use without consulting PATH.
	t.Setenv("BASHY_BIN_CACHE", t.TempDir())
	current := filepath.Join(os.Getenv("BASHY_BIN_CACHE"), "fixture", "1.0.0", binmgr.BinaryName("fixture"))
	if err := os.MkdirAll(filepath.Dir(current), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(current, []byte("fixture"), 0o755); err != nil {
		t.Fatal(err)
	}

	errs := UpgradeManagedToolsInUse(context.Background(), opts...)
	if len(errs) != 1 || approvals != 1 || !strings.Contains(errs[0].Error(), "denied") {
		t.Fatalf("errors = %v, approvals = %d", errs, approvals)
	}

	// When newest equals current, the duty does not ask.
	opts = append(opts, withUpgradeResolver(func(context.Context, Tool, string) (binmgr.Tool, error) {
		return binmgr.Tool{Name: "fixture", Version: "1.0.0", Assets: map[string]binmgr.Asset{binmgr.Platform(): {SHA256: strings.Repeat("1", 64)}}}, nil
	}))
	errs = UpgradeManagedToolsInUse(context.Background(), opts...)
	if len(errs) != 0 || approvals != 1 {
		t.Fatalf("current duty errors = %v, approvals = %d", errs, approvals)
	}
}

func TestToolUpgradeProtectsExistingOverlay(t *testing.T) {
	approvals := 0
	opts, root := upgradeFixture(t, true,
		func(context.Context, binmgr.Tool) (string, error) { return "/managed/fixture", nil },
		func(context.Context, string, time.Duration) (string, string, bool) { return "broken", "", false },
		func(context.Context, string, string, string, string, string) error { approvals++; return nil })
	old := "overlay: true\nname: fixture\ncli:\n  managed:\n    version: 1.1.0\n"
	dir := filepath.Join(root, "tools")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "fixture.yaml")
	if err := os.WriteFile(file, []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	for _, override := range []string{"/override/fixture", ""} {
		t.Setenv("BASHY_TOOL_BINARY_FIXTURE", override)
		if _, err := UpgradeManagedTool(t.Context(), "fixture", "", false, opts...); err == nil {
			t.Fatal("unexpected upgrade")
		}
		if body, err := os.ReadFile(file); err != nil || string(body) != old {
			t.Fatal("lost existing overlay", err, string(body))
		}
	}
	if approvals != 1 {
		t.Fatalf("expected only managed binary to reach approval, got %d", approvals)
	}
}
