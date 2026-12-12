// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package artifact

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCaptureProfileModelsPinsManifestAndLayers(t *testing.T) {
	ctx := context.Background()
	artRoot := filepath.Join(t.TempDir(), "artifacts")
	modelsDir := filepath.Join(t.TempDir(), "ollama-models")

	srcCoding := writeSyntheticOllamaModel(t, modelsDir, "qwen3.5:4b", "4B")
	srcEmbed := writeSyntheticOllamaModel(t, modelsDir, "qwen3-embedding:0.6b", "0.6B")

	store, err := OpenStore(ctx, StoreOptions{Root: artRoot})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	prof := SelfHostProfileV1(CurrentPlatform())
	pinned, roots, err := CaptureProfileModels(ctx, store, modelsDir, prof, nil)
	if err != nil {
		t.Fatalf("CaptureProfileModels: %v", err)
	}
	if len(roots) != 2 || len(pinned.Models) != 2 {
		t.Fatalf("expected 2 roots and 2 models, got %d and %d", len(roots), len(pinned.Models))
	}

	// The source profile must be untouched: pinning is a bootstrap output.
	if pinned.Models[0].PackDigest == "" && pinned.Models[1].PackDigest == "" {
		t.Fatal("expected pinned pack digests to be filled")
	}
	if prof.Models[0].PackDigest != "" || prof.Models[1].PackDigest != "" {
		t.Fatal("CaptureProfileModels must not mutate the input profile")
	}

	// Manifest pin is the digest of the on-disk manifest bytes; layer pins
	// are the blob digests in manifest order.
	wantManifestDigests := map[string]string{
		"qwen3.5:4b":           DigestBytes(srcCoding.manifestRaw),
		"qwen3-embedding:0.6b": DigestBytes(srcEmbed.manifestRaw),
	}
	for _, m := range pinned.Models {
		if !m.Pinned() {
			t.Fatalf("model %q is not pinned after capture: %+v", m.Name, m)
		}
		if got := m.ManifestDigest; got != wantManifestDigests[m.Name] {
			t.Fatalf("model %q manifest_digest = %s, want %s", m.Name, got, wantManifestDigests[m.Name])
		}
		var parsed OllamaDiskManifest
		if err := json.Unmarshal(mustManifestRaw(t, store, m.PackDigest), &parsed); err != nil {
			t.Fatalf("decode captured manifest for %q: %v", m.Name, err)
		}
		if m.ConfigDigest != parsed.Config.Digest {
			t.Fatalf("model %q config_digest = %s, want %s", m.Name, m.ConfigDigest, parsed.Config.Digest)
		}
		if len(m.LayerDigests) != len(parsed.Layers) {
			t.Fatalf("model %q layer_digests = %d, want %d", m.Name, len(m.LayerDigests), len(parsed.Layers))
		}
		for i, l := range parsed.Layers {
			if m.LayerDigests[i] != l.Digest {
				t.Fatalf("model %q layer_digest[%d] = %s, want %s", m.Name, i, m.LayerDigests[i], l.Digest)
			}
		}
		if m.ManifestDigest == "" || !ValidDigest(m.ManifestDigest) {
			t.Fatalf("model %q has invalid manifest pin", m.Name)
		}
	}

	// profile.json round-trip preserves pins and the profile digest.
	if err := SaveProfile(artRoot, pinned); err != nil {
		t.Fatalf("SaveProfile: %v", err)
	}
	loaded, ok, err := LoadSavedProfile(artRoot)
	if err != nil || !ok {
		t.Fatalf("LoadSavedProfile = (%+v, %v, %v)", loaded, ok, err)
	}
	for i := range pinned.Models {
		got, want := loaded.Models[i], pinned.Models[i]
		if got.Name != want.Name || got.ManifestDigest != want.ManifestDigest || got.ConfigDigest != want.ConfigDigest ||
			got.PackDigest != want.PackDigest || !slices.Equal(got.LayerDigests, want.LayerDigests) {
			t.Fatalf("model %d lost its pin across profile.json round-trip: %+v vs %+v", i, got, want)
		}
	}
	d1, err := pinned.Digest()
	if err != nil {
		t.Fatalf("pinned.Digest: %v", err)
	}
	d2, err := loaded.Digest()
	if err != nil {
		t.Fatalf("loaded.Digest: %v", err)
	}
	if d1 != d2 {
		t.Fatalf("profile digest changed across round-trip: %s vs %s", d1, d2)
	}

	// Legacy unpinned profiles still validate.
	if err := SelfHostProfileV1(CurrentPlatform()).Validate(); err != nil {
		t.Fatalf("unpinned SelfHostProfileV1 must remain valid: %v", err)
	}
}

func mustManifestRaw(t *testing.T, store *Store, packDigest string) []byte {
	t.Helper()
	pack, err := loadPackDigest(context.Background(), store, packDigest)
	if err != nil {
		t.Fatalf("loadPackDigest(%s): %v", packDigest, err)
	}
	return pack.ManifestRaw
}

func TestResolveSealedModelRestoresFromStoreAndFailsWithPreload(t *testing.T) {
	ctx := context.Background()
	artRoot := filepath.Join(t.TempDir(), "artifacts")
	modelsDir := filepath.Join(t.TempDir(), "ollama-models")

	srcCoding := writeSyntheticOllamaModel(t, modelsDir, "qwen3.5:4b", "4B")
	srcEmbed := writeSyntheticOllamaModel(t, modelsDir, "qwen3-embedding:0.6b", "0.6B")

	store, err := OpenStore(ctx, StoreOptions{Root: artRoot})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	prof := SelfHostProfileV1(CurrentPlatform())
	pinned, _, err := CaptureProfileModels(ctx, store, modelsDir, prof, nil)
	if err != nil {
		t.Fatalf("CaptureProfileModels: %v", err)
	}

	// Wipe the managed models dir: sealed resolution must reconstruct from
	// the artifact store alone (no registry access exists in this path).
	if err := os.RemoveAll(modelsDir); err != nil {
		t.Fatal(err)
	}
	pack, err := ResolveSealedModel(ctx, store, modelsDir, pinned, "qwen3.5:4b")
	if err != nil {
		t.Fatalf("ResolveSealedModel(qwen3.5:4b): %v", err)
	}
	if pack.Model != "qwen3.5:4b" || pack.ManifestDigest != DigestBytes(srcCoding.manifestRaw) {
		t.Fatalf("unexpected resolved pack: %+v", pack)
	}
	gotManifest, err := os.ReadFile(srcCoding.manifestPath)
	if err != nil {
		t.Fatalf("missing restored manifest: %v", err)
	}
	if !bytes.Equal(gotManifest, srcCoding.manifestRaw) {
		t.Fatal("restored manifest is not byte-identical to the captured manifest")
	}
	for fname, want := range srcCoding.blobs {
		got, err := os.ReadFile(filepath.Join(modelsDir, "blobs", fname))
		if err != nil {
			t.Fatalf("missing restored blob %s: %v", fname, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("restored blob %s is not byte-identical", fname)
		}
	}

	// The embedding model restores the same way.
	if _, err := ResolveSealedModel(ctx, store, modelsDir, pinned, "qwen3-embedding:0.6b"); err != nil {
		t.Fatalf("ResolveSealedModel(qwen3-embedding:0.6b): %v", err)
	}
	if _, err := os.Stat(srcEmbed.manifestPath); err != nil {
		t.Fatalf("missing restored embedding manifest: %v", err)
	}

	// A model the profile does not name fails closed naming the preload command.
	_, err = ResolveSealedModel(ctx, store, modelsDir, pinned, "nonexistent-model:latest")
	if !errors.Is(err, ErrSealedNetworkDenied) {
		t.Fatalf("unnamed model error = %v, want ErrSealedNetworkDenied", err)
	}
	if !strings.Contains(err.Error(), ModelPreloadCommand) {
		t.Fatalf("unnamed model error must name %q: %v", ModelPreloadCommand, err)
	}

	// A pin pointing at a pack that was never captured is unresolvable, and
	// the failure names the preload command rather than a registry pull.
	ghost := pinned
	ghost.Models = append([]ModelProfileSpec(nil), pinned.Models...)
	ghost.Models[1].PackDigest = DigestBytes([]byte("never-captured-pack-bytes"))
	ghost.Models[1].ManifestDigest = DigestBytes([]byte("never-captured-manifest"))
	ghost.Models[1].ConfigDigest = DigestBytes([]byte("never-captured-config"))
	ghost.Models[1].LayerDigests = []string{DigestBytes([]byte("never-captured-layer"))}
	_, err = ResolveSealedModel(ctx, store, modelsDir, ghost, "qwen3-embedding:0.6b")
	if !errors.Is(err, ErrSealedNetworkDenied) {
		t.Fatalf("missing pinned model error = %v, want ErrSealedNetworkDenied", err)
	}
	if !strings.Contains(err.Error(), ModelPreloadCommand) {
		t.Fatalf("missing pinned model error must name %q: %v", ModelPreloadCommand, err)
	}
	if strings.Contains(err.Error(), "registry.ollama.ai") {
		t.Fatalf("sealed failure must not name a registry pull: %v", err)
	}
}

func TestPinnedModelMismatchFailsResolveAndSealCheck(t *testing.T) {
	ctx := context.Background()
	artRoot := filepath.Join(t.TempDir(), "artifacts")
	modelsDir := filepath.Join(t.TempDir(), "ollama-models")

	writeSyntheticOllamaModel(t, modelsDir, "qwen3.5:4b", "4B")
	writeSyntheticOllamaModel(t, modelsDir, "qwen3-embedding:0.6b", "0.6B")

	store, err := OpenStore(ctx, StoreOptions{Root: artRoot})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	prof := SelfHostProfileV1(CurrentPlatform())
	pinned, _, err := CaptureProfileModels(ctx, store, modelsDir, prof, nil)
	if err != nil {
		t.Fatalf("CaptureProfileModels: %v", err)
	}

	// Tamper with one layer pin: the stored pack no longer matches the profile.
	tampered := pinned
	tampered.Models = append([]ModelProfileSpec(nil), pinned.Models...)
	tampered.Models[0].LayerDigests = append([]string(nil), pinned.Models[0].LayerDigests...)
	tampered.Models[0].LayerDigests[0] = DigestBytes([]byte("tampered-layer"))

	if _, err := ResolveSealedModel(ctx, store, modelsDir, tampered, "qwen3.5:4b"); !errors.Is(err, ErrCorruptPayload) {
		t.Fatalf("tampered pin ResolveSealedModel = %v, want ErrCorruptPayload", err)
	}
	if err := VerifyPinnedModelPresent(ctx, store, tampered.Models[0]); !errors.Is(err, ErrCorruptPayload) {
		t.Fatalf("tampered pin VerifyPinnedModelPresent = %v, want ErrCorruptPayload", err)
	}
	// Untouched pin verifies cleanly.
	if err := VerifyPinnedModelPresent(ctx, store, pinned.Models[0]); err != nil {
		t.Fatalf("untouched pin VerifyPinnedModelPresent = %v", err)
	}
	// Legacy unpinned spec is trivially satisfied.
	if err := VerifyPinnedModelPresent(ctx, store, prof.Models[0]); err != nil {
		t.Fatalf("unpinned spec VerifyPinnedModelPresent = %v", err)
	}
}

func TestPartialPinFailsProfileValidation(t *testing.T) {
	prof := SelfHostProfileV1(CurrentPlatform())
	prof.Models[0].ManifestDigest = DigestBytes([]byte("manifest-only"))
	if err := prof.Validate(); err == nil || !strings.Contains(err.Error(), "pin requires") {
		t.Fatalf("partial pin Validate = %v, want pin error", err)
	}

	prof2 := SelfHostProfileV1(CurrentPlatform())
	prof2.Models[1].PackDigest = "sha256:not-hex"
	prof2.Models[1].ManifestDigest = "sha256:not-hex"
	prof2.Models[1].ConfigDigest = "sha256:not-hex"
	prof2.Models[1].LayerDigests = []string{"sha256:not-hex"}
	if err := prof2.Validate(); err == nil {
		t.Fatal("invalid pin digests must fail Validate")
	}
}

func TestCaptureProfileModelsMissingDiskModelFailsWithPreload(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(ctx, StoreOptions{Root: filepath.Join(t.TempDir(), "artifacts")})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	modelsDir := filepath.Join(t.TempDir(), "empty-models")
	prof := SelfHostProfileV1(CurrentPlatform())
	_, _, err = CaptureProfileModels(ctx, store, modelsDir, prof, nil)
	if err == nil || !strings.Contains(err.Error(), ModelPreloadCommand) {
		t.Fatalf("capture from empty models dir = %v, want error naming %q", err, ModelPreloadCommand)
	}
}
