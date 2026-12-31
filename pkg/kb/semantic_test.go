package kb

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/dbvec"
)

type fakePageEmbedder struct {
	modelID string
	dim     int
	calls   atomic.Int64
	delay   time.Duration
	table   map[string][]float32
	fallback []float32
}

func (f *fakePageEmbedder) ModelID() string {
	if f.modelID != "" {
		return f.modelID
	}
	return "fake-bge@test#0000"
}
func (f *fakePageEmbedder) Dim() int {
	if f.dim > 0 {
		return f.dim
	}
	return 4
}
func (f *fakePageEmbedder) lookup(text string) []float32 {
	low := strings.ToLower(text)
	for k, v := range f.table {
		if strings.Contains(low, strings.ToLower(k)) {
			return v
		}
	}
	if len(f.fallback) > 0 {
		return f.fallback
	}
	v := make([]float32, f.Dim())
	v[f.Dim()-1] = 1
	return v
}
func (f *fakePageEmbedder) EmbedPassages(ctx context.Context, texts []string) ([][]float32, error) {
	f.calls.Add(1)
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	out := make([][]float32, len(texts))
	for i, txt := range texts {
		out[i] = f.lookup(txt)
	}
	return out, nil
}
func (f *fakePageEmbedder) EmbedQuery(ctx context.Context, query string) ([]float32, error) {
	f.calls.Add(1)
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return f.lookup(query), nil
}

func isolateKBEnv(t *testing.T) (home, kbDir string) {
	t.Helper()
	root := t.TempDir()
	home = filepath.Join(root, "bashy-home")
	kbDir = filepath.Join(root, "kb")
	t.Setenv("HOME", root)
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_KB_DIR", kbDir)
	t.Setenv(DefaultsDirEnv, filepath.Join(root, "no-defaults"))
	return home, kbDir
}

func runKBWithErr(t *testing.T, dir string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	cmd := NewKBCmd()
	var out, errb bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errb)
	cmd.SetArgs(append([]string{"--dir", dir}, args...))
	err = cmd.Execute()
	return out.String(), errb.String(), err
}

func TestKBSearchNoModelAndBrokenModelFallback(t *testing.T) {
	home, kbDir := isolateKBEnv(t)
	s := Open(kbDir)
	if err := s.Write(&Page{
		Slug: "disk-hygiene", Type: TypeRunbook,
		Title: "Disk and cache hygiene", Description: "Clean temporary build folders safely",
		Body: "Remove go-build temp directories.",
	}, "add"); err != nil {
		t.Fatal(err)
	}

	// 1. Missing model: auto falls back to lexical with one-line notice naming bashy kb prepare.
	stdout, stderr, err := runKBWithErr(t, kbDir, "search", "disk", "cache", "--mode", "auto", "--json")
	if err != nil {
		t.Fatalf("auto search with no model failed: %v (stderr=%s)", err, stderr)
	}
	var env struct {
		Mode     string          `json:"mode"`
		Fallback bool            `json:"fallback"`
		Notice   string          `json:"notice"`
		Pages    []searchHitJSON `json:"pages"`
	}
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("unmarshal json: %v\n%s", err, stdout)
	}
	if env.Mode != ModeLexical || !env.Fallback || !strings.Contains(env.Notice, "bashy kb prepare") {
		t.Fatalf("unexpected fallback envelope: %+v", env)
	}
	if len(env.Pages) != 1 || env.Pages[0].Slug != "disk-hygiene" {
		t.Fatalf("expected disk-hygiene hit, got %+v", env.Pages)
	}

	// Text mode prints the one-line notice on stderr.
	_, stderr, err = runKBWithErr(t, kbDir, "search", "disk", "--mode", "auto")
	if err != nil {
		t.Fatalf("text auto search failed: %v", err)
	}
	if !strings.Contains(stderr, "bashy kb prepare") {
		t.Fatalf("expected prepare notice on stderr, got: %s", stderr)
	}

	// Explicit semantic/hybrid fail cleanly when no model exists.
	for _, m := range []string{ModeSemantic, ModeHybrid} {
		if _, _, err := runKBWithErr(t, kbDir, "search", "disk", "--mode", m); err == nil {
			t.Fatalf("expected --mode %s to fail without model", m)
		}
	}

	// Invalid mode fails.
	if _, _, err := runKBWithErr(t, kbDir, "search", "disk", "--mode", "bogus"); err == nil {
		t.Fatalf("expected invalid mode error")
	}

	// 2. Broken model (corrupted SHA-256): auto falls back to words only with SHA-256 notice, zero network.
	mdir := ModelDir(home)
	if err := os.MkdirAll(mdir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, spec := range pinnedModelFiles {
		if err := os.WriteFile(filepath.Join(mdir, spec.Name), []byte("corrupted"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stdout, _, err = runKBWithErr(t, kbDir, "search", "disk", "--mode", "auto", "--json")
	if err != nil {
		t.Fatalf("auto search with broken model failed: %v", err)
	}
	env = struct {
		Mode     string          `json:"mode"`
		Fallback bool            `json:"fallback"`
		Notice   string          `json:"notice"`
		Pages    []searchHitJSON `json:"pages"`
	}{}
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatal(err)
	}
	if env.Mode != ModeLexical || !env.Fallback || !strings.Contains(env.Notice, "SHA-256") || !strings.Contains(env.Notice, "bashy kb prepare") {
		t.Fatalf("unexpected broken-model fallback: %+v", env)
	}
	if _, _, err := runKBWithErr(t, kbDir, "search", "disk", "--mode", "hybrid"); err == nil {
		t.Fatalf("expected hybrid to fail on broken model")
	}
}

func TestKBPrepareDownloadIntegrity(t *testing.T) {
	// Test DownloadModelFiles with tiny synthetic files served over loopback httptest.
	orig := pinnedModelFiles
	t.Cleanup(func() { pinnedModelFiles = orig })

	goodConfig := []byte(`{"hidden_size":4}`)
	goodVocab := []byte("[PAD]\n[UNK]\n[CLS]\n[SEP]\n")
	goodWeights := []byte("synthetic-weights-bytes")
	sumHex := func(b []byte) string {
		s := sha256.Sum256(b)
		return hex.EncodeToString(s[:])
	}
	pinnedModelFiles = []modelFileSpec{
		{Name: "config.json", Size: int64(len(goodConfig)), SHA256: sumHex(goodConfig)},
		{Name: "vocab.txt", Size: int64(len(goodVocab)), SHA256: sumHex(goodVocab)},
		{Name: "model.safetensors", Size: int64(len(goodWeights)), SHA256: sumHex(goodWeights)},
	}

	corruptWeights := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/config.json":
			_, _ = w.Write(goodConfig)
		case "/vocab.txt":
			_, _ = w.Write(goodVocab)
		case "/model.safetensors":
			if corruptWeights {
				_, _ = w.Write([]byte("wrong-bytes-wrong-bytes"))
				return
			}
			_, _ = w.Write(goodWeights)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Reject non-HTTPS non-loopback URL.
	if _, err := DownloadModelFiles(context.Background(), t.TempDir(), "http://example.com/model", srv.Client()); err == nil {
		t.Fatalf("expected non-https non-loopback URL to be refused")
	}

	// Default client refuses redirect to non-HTTPS non-loopback URL, while allowing loopback redirect.
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/config.json" {
			http.Redirect(w, r, "http://example.com/config.json", http.StatusFound)
			return
		}
		http.NotFound(w, r)
	}))
	defer redirSrv.Close()
	if _, err := DownloadModelFiles(context.Background(), t.TempDir(), redirSrv.URL, nil); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("expected default client to refuse non-https redirect, got: %v", err)
	}
	loopbackRedirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, srv.URL+r.URL.Path, http.StatusFound)
	}))
	defer loopbackRedirSrv.Close()
	if n, err := DownloadModelFiles(context.Background(), t.TempDir(), loopbackRedirSrv.URL, nil); err != nil || n != 3 {
		t.Fatalf("expected default client to allow loopback redirect, got (%d, %v)", n, err)
	}

	// Reject corrupted SHA-256 without leaving partial file behind.
	corruptWeights = true
	badDir := t.TempDir()
	if _, err := DownloadModelFiles(context.Background(), badDir, srv.URL, srv.Client()); err == nil {
		t.Fatalf("expected SHA-256 mismatch error")
	}
	if _, err := os.Stat(filepath.Join(badDir, "model.safetensors")); !os.IsNotExist(err) {
		t.Fatalf("corrupted model.safetensors should not be renamed into place")
	}

	// Succeed on valid SHA-256 and skip on second call.
	corruptWeights = false
	goodDir := t.TempDir()
	n, err := DownloadModelFiles(context.Background(), goodDir, srv.URL, srv.Client())
	if err != nil || n != 3 {
		t.Fatalf("DownloadModelFiles = (%d, %v), want (3, nil)", n, err)
	}
	if err := VerifyModelFiles(goodDir); err != nil {
		t.Fatalf("VerifyModelFiles: %v", err)
	}
	n2, err := DownloadModelFiles(context.Background(), goodDir, srv.URL, srv.Client())
	if err != nil || n2 != 0 {
		t.Fatalf("second DownloadModelFiles = (%d, %v), want (0, nil)", n2, err)
	}
}

func TestKBSearchModesChangedDeletedSupersededAndRuleKey(t *testing.T) {
	home, kbDir := isolateKBEnv(t)
	emb := &fakePageEmbedder{
		dim: 4,
		table: map[string][]float32{
			"gpu-freeze":          {1, 0, 0, 0},
			"graphics card hangs": {0.98, 0.2, 0, 0}, // paraphrase of gpu-freeze (zero overlapping words!)
			"dns-change":          {0, 1, 0, 0},
			"updated-gpu":         {0, 0, 1, 0},
			"pizza dough":         {0, 0, 0, 1}, // orthogonal nonsense
		},
		fallback: []float32{0, 0, 0, 1},
	}
	origEmb := testPageEmbedder
	testPageEmbedder = emb
	t.Cleanup(func() { testPageEmbedder = origEmb })

	s := Open(kbDir)
	if err := s.Write(&Page{
		Slug: "gpu-freeze", Type: TypeGotcha,
		Title: "gfx1151 ROCm stall", Description: "gpu-freeze at 1280x720",
		Body: "Lower resolution to avoid gpu-freeze.",
	}, "add"); err != nil {
		t.Fatal(err)
	}
	if err := s.Write(&Page{
		Slug: "dns-change", Type: TypeRunbook,
		Title: "Squarespace DNS", Description: "dns-change records",
		Body: "Point A record at gateway.",
	}, "add"); err != nil {
		t.Fatal(err)
	}
	// Approval rule page with rule_key must never be embedded.
	if err := s.Write(&Page{
		Slug: "approval-rule-1", Type: TypeFact, RuleKey: "approve:rm-rf",
		Title: "Approval rule", Description: "gpu-freeze approval rule",
		Body: "Approved once.",
	}, "add"); err != nil {
		t.Fatal(err)
	}

	// Prepare once.
	prepOut, _, err := runKBWithErr(t, kbDir, "prepare", "--json")
	if err != nil {
		t.Fatalf("kb prepare: %v", err)
	}
	var prep prepareResultJSON
	if err := json.Unmarshal([]byte(prepOut), &prep); err != nil {
		t.Fatal(err)
	}
	if prep.Indexed != 2 {
		t.Fatalf("expected 2 indexed pages (rule_key skipped), got %+v", prep)
	}

	// Lexical mode never calls embedder and misses paraphrase.
	beforeCalls := emb.calls.Load()
	stdout, _, err := runKBWithErr(t, kbDir, "search", "graphics card hangs", "--mode", "lexical", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if emb.calls.Load() != beforeCalls {
		t.Fatalf("lexical mode must not call embedder")
	}
	var env struct {
		Mode  string          `json:"mode"`
		Pages []searchHitJSON `json:"pages"`
	}
	_ = json.Unmarshal([]byte(stdout), &env)
	if env.Mode != ModeLexical || len(env.Pages) != 0 {
		t.Fatalf("lexical should miss paraphrase, got %+v", env)
	}

	// Auto (hybrid) and semantic find paraphrased page.
	for _, m := range []string{ModeAuto, ModeSemantic, ModeHybrid} {
		stdout, _, err := runKBWithErr(t, kbDir, "search", "graphics card hangs", "--mode", m, "--json")
		if err != nil {
			t.Fatalf("--mode %s: %v", m, err)
		}
		var out struct {
			Mode  string          `json:"mode"`
			Pages []searchHitJSON `json:"pages"`
		}
		if err := json.Unmarshal([]byte(stdout), &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Pages) == 0 || out.Pages[0].Slug != "gpu-freeze" {
			t.Fatalf("--mode %s: expected gpu-freeze #1, got %+v", m, out.Pages)
		}
	}

	// Nonsense query returns empty in hybrid & semantic.
	for _, m := range []string{ModeAuto, ModeSemantic, ModeHybrid} {
		stdout, _, err := runKBWithErr(t, kbDir, "search", "pizza dough", "--mode", m, "--json")
		if err != nil {
			t.Fatalf("nonsense --mode %s: %v", m, err)
		}
		var out struct {
			Pages []searchHitJSON `json:"pages"`
		}
		_ = json.Unmarshal([]byte(stdout), &out)
		if len(out.Pages) != 0 {
			t.Fatalf("nonsense --mode %s: expected empty, got %+v", m, out.Pages)
		}
	}

	// Changed page: update gpu-freeze so its embedding shifts away from "graphics card hangs".
	if _, _, err := runKBWithErr(t, kbDir, "update", "gpu-freeze", "--body", "updated-gpu content now", "--description", "updated-gpu"); err != nil {
		t.Fatal(err)
	}
	stdout, _, err = runKBWithErr(t, kbDir, "search", "graphics card hangs", "--mode", "semantic", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var afterUpdate struct {
		Pages []searchHitJSON `json:"pages"`
	}
	_ = json.Unmarshal([]byte(stdout), &afterUpdate)
	if len(afterUpdate.Pages) != 0 {
		t.Fatalf("changed page should have been re-embedded away from old vector, got %+v", afterUpdate.Pages)
	}

	// Superseded page: hidden unless --all.
	if _, _, err := runKBWithErr(t, kbDir, "supersede", "dns-change", "--title", "New DNS", "--description", "replacement", "--body", "Use new DNS."); err != nil {
		t.Fatal(err)
	}
	stdout, _, err = runKBWithErr(t, kbDir, "search", "dns-change", "--mode", "hybrid", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var afterSup struct {
		Pages []searchHitJSON `json:"pages"`
	}
	_ = json.Unmarshal([]byte(stdout), &afterSup)
	for _, p := range afterSup.Pages {
		if p.Slug == "dns-change" {
			t.Fatalf("superseded page must be excluded from default search")
		}
	}

	// Deleted page on disk: removed from results and vectors pruned.
	if err := os.Remove(s.PagePath("gpu-freeze")); err != nil {
		t.Fatal(err)
	}
	stdout, _, err = runKBWithErr(t, kbDir, "search", "updated-gpu", "--mode", "semantic", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var afterDel struct {
		Pages []searchHitJSON `json:"pages"`
	}
	_ = json.Unmarshal([]byte(stdout), &afterDel)
	if len(afterDel.Pages) != 0 {
		t.Fatalf("deleted page must not appear, got %+v", afterDel.Pages)
	}
	// Verify deleted page's vector row is gone from documents.db.
	tDoc := kbDocTarget(home)
	if _, err := kbCatOp(context.Background(), tDoc, dbvec.OpGet, dbvec.Input{
		Collection: KBVectorCollection,
		ID:         storeVectorKey(s) + ":gpu-freeze",
	}, false, time.Second); err == nil {
		t.Fatalf("expected deleted page vector to be removed from documents.db")
	}
}

func TestKBRingIsolationAndIndependentModelConfig(t *testing.T) {
	home, hostDir := isolateKBEnv(t)
	root := filepath.Dir(hostDir)
	repoDir := filepath.Join(root, "repo-kb")
	agentDir := filepath.Join(root, "agent-kb")

	// Same vector for secret pages in every ring — only store filtering prevents leakage!
	emb := &fakePageEmbedder{
		dim: 4,
		table: map[string][]float32{
			"alpha": {1, 0, 0, 0},
			"query": {1, 0, 0, 0},
		},
	}
	origEmb := testPageEmbedder
	testPageEmbedder = emb
	t.Cleanup(func() { testPageEmbedder = origEmb })

	hostStore := Open(hostDir)
	repoStore := OpenRepo(repoDir)
	agentA := OpenAgentRing(agentDir, "agent-a")
	agentB := OpenAgentRing(agentDir, "agent-b")

	if err := hostStore.Write(&Page{Slug: "host-secret", Type: TypeFact, Title: "alpha host", Description: "alpha host", Body: "host private"}, "add"); err != nil {
		t.Fatal(err)
	}
	if err := repoStore.Write(&Page{Slug: "repo-note", Type: TypeFact, Title: "alpha repo", Description: "alpha repo", Body: "repo public"}, "add"); err != nil {
		t.Fatal(err)
	}
	if err := agentA.Write(&Page{Slug: "agent-a-note", Type: TypeFact, Title: "alpha agent a", Description: "alpha", Source: &Source{Tool: "agent-a"}, Body: "agent A private"}, "add"); err != nil {
		t.Fatal(err)
	}
	if err := agentB.Write(&Page{Slug: "agent-b-note", Type: TypeFact, Title: "alpha agent b", Description: "alpha", Source: &Source{Tool: "agent-b"}, Body: "agent B private"}, "add"); err != nil {
		t.Fatal(err)
	}

	// Index all 4 rings into the SAME $BASHY_HOME/index/documents.db!
	for _, st := range []*Store{hostStore, repoStore, agentA, agentB} {
		pages, err := st.List()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := SyncKBVectors(context.Background(), home, st, pages, emb, 0, DefaultPrepareLockWait, false, nil); err != nil {
			t.Fatal(err)
		}
	}

	// Write a different embed_model into indexer's state.json (simulating `bashy search index model other-model`)
	// and prove kb search is completely unaffected!
	if err := os.WriteFile(filepath.Join(kbIndexDir(home), "state.json"), []byte(`{"schema_version":1,"embed_model":"other-indexer-model"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Check each ring sees ONLY its own page (k=1 proves filter happens BEFORE top-k!).
	checks := []struct {
		name     string
		store    *Store
		wantSlug string
	}{
		{"host", hostStore, "host-secret"},
		{"repo", repoStore, "repo-note"},
		{"agent-a", agentA, "agent-a-note"},
		{"agent-b", agentB, "agent-b-note"},
	}
	for _, tc := range checks {
		pages, err := tc.store.List()
		if err != nil {
			t.Fatal(err)
		}
		res, err := SearchWithMode(context.Background(), tc.store, pages, Query{Terms: Terms("query"), K: 1}, SemanticSearchOptions{
			Mode:     ModeSemantic,
			RawQuery: "query",
			Home:     home,
			Embedder: emb,
		})
		if err != nil {
			t.Fatalf("%s search: %v", tc.name, err)
		}
		if len(res.Hits) != 1 || res.Hits[0].Page.Slug != tc.wantSlug {
			t.Fatalf("%s ring leak or miss: got %+v, want only %s", tc.name, res.Hits, tc.wantSlug)
		}
	}

	// Collection model mismatch: switching the embedder model ID makes auto mode
	// fall back to lexical with the prepare notice, and `kb prepare` rebuilds.
	newEmb := &fakePageEmbedder{
		modelID: "fake-bge@v2#9999",
		dim:     4,
		table:   emb.table,
	}
	testPageEmbedder = newEmb
	stdout, _, err := runKBWithErr(t, hostDir, "search", "alpha", "--mode", "auto", "--json")
	if err != nil {
		t.Fatalf("mismatch fallback search: %v", err)
	}
	var env struct {
		Mode     string          `json:"mode"`
		Fallback bool            `json:"fallback"`
		Notice   string          `json:"notice"`
		Pages    []searchHitJSON `json:"pages"`
	}
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatal(err)
	}
	if env.Mode != ModeLexical || !env.Fallback || !strings.Contains(env.Notice, "model mismatch") || !strings.Contains(env.Notice, "bashy kb prepare") {
		t.Fatalf("expected model mismatch fallback, got %+v", env)
	}
	if _, _, err := runKBWithErr(t, hostDir, "prepare", "--json"); err != nil {
		t.Fatalf("kb prepare rebuild after mismatch: %v", err)
	}
	stdout, _, err = runKBWithErr(t, hostDir, "search", "query", "--mode", "semantic", "--json")
	if err != nil {
		t.Fatalf("semantic search after rebuild: %v", err)
	}
	env.Pages = nil
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatal(err)
	}
	if len(env.Pages) != 1 || env.Pages[0].Slug != "host-secret" {
		t.Fatalf("expected host-secret after prepare rebuild, got %+v", env.Pages)
	}
}

func TestKBForgottenVectorsRemoved(t *testing.T) {
	home, kbDir := isolateKBEnv(t)
	emb := &fakePageEmbedder{
		dim:   4,
		table: map[string][]float32{"secret-fact": {1, 0, 0, 0}},
	}
	s := Open(kbDir)
	p := &Page{Slug: "secret-fact", Type: TypeFact, Title: "Secret fact", Description: "secret-fact", Body: "Never leak after forget."}
	if err := s.Write(p, "add"); err != nil {
		t.Fatal(err)
	}
	pages, _ := s.List()
	if _, err := SyncKBVectors(context.Background(), home, s, pages, emb, 0, DefaultPrepareLockWait, false, nil); err != nil {
		t.Fatal(err)
	}
	// Confirm vector exists before forget.
	tDoc := kbDocTarget(home)
	vid := storeVectorKey(s) + ":secret-fact"
	if _, err := kbCatOp(context.Background(), tDoc, dbvec.OpGet, dbvec.Input{Collection: KBVectorCollection, ID: vid}, false, time.Second); err != nil {
		t.Fatalf("expected vector %s before forget: %v", vid, err)
	}

	// Forget with NO embedder loaded (testPageEmbedder is nil, no model on disk).
	if _, err := s.Forget(p, "obsolete", time.Now()); err != nil {
		t.Fatalf("Forget: %v", err)
	}

	// Vector must be physically gone from documents.db.
	if _, err := kbCatOp(context.Background(), tDoc, dbvec.OpGet, dbvec.Input{Collection: KBVectorCollection, ID: vid}, false, time.Second); err == nil {
		t.Fatalf("forgotten page vector %s is STILL present in documents.db", vid)
	}

	// Search (even with --all) must never return it.
	tombs, _ := s.Tombstones()
	vis := HideForgotten(pages, tombs, time.Now())
	res, err := SearchWithMode(context.Background(), s, vis, Query{Terms: Terms("secret-fact"), All: true}, SemanticSearchOptions{
		Mode:     ModeHybrid,
		RawQuery: "secret-fact",
		Home:     home,
		Embedder: emb,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 0 {
		t.Fatalf("forgotten page appeared in search: %+v", res.Hits)
	}
}

func TestKBBoundedSyncBudgetAndLockContention(t *testing.T) {
	home, kbDir := isolateKBEnv(t)
	fastEmb := &fakePageEmbedder{dim: 4, table: map[string][]float32{"page-a": {1, 0, 0, 0}, "page-b": {0, 1, 0, 0}, "page-c": {0, 0, 1, 0}}}
	s := Open(kbDir)
	for _, slug := range []string{"page-a", "page-b", "page-c"} {
		if err := s.Write(&Page{Slug: slug, Type: TypeFact, Title: slug, Description: slug, Body: slug}, "add"); err != nil {
			t.Fatal(err)
		}
	}
	// Prepare only page-a first so collection exists.
	pA, _ := s.Load("page-a")
	if _, err := SyncKBVectors(context.Background(), home, s, []*Page{pA}, fastEmb, 0, DefaultPrepareLockWait, false, nil); err != nil {
		t.Fatal(err)
	}

	// 1. Tight budget with slow embedder: stops cleanly, returns existing page-a, reports stale pages > 0.
	pages, _ := s.List()
	slowEmb := &fakePageEmbedder{dim: 4, delay: 80 * time.Millisecond, table: fastEmb.table}
	t0 := time.Now()
	res, err := SearchWithMode(context.Background(), s, pages, Query{Terms: Terms("page-a")}, SemanticSearchOptions{
		Mode:       ModeAuto,
		RawQuery:   "page-a",
		Home:       home,
		Embedder:   slowEmb,
		SyncBudget: 50 * time.Millisecond,
		LockWait:   100 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("bounded sync search should not error: %v", err)
	}
	if time.Since(t0) > 1500*time.Millisecond {
		t.Fatalf("bounded sync search took too long: %s", time.Since(t0))
	}
	if res.StalePages < 1 {
		t.Fatalf("expected StalePages >= 1 after budget expiry, got %d", res.StalePages)
	}
	if len(res.Hits) == 0 || res.Hits[0].Page.Slug != "page-a" {
		t.Fatalf("expected existing page-a hit even when sync hit budget, got %+v", res.Hits)
	}

	// 2. Lock contention: another process holds kb.lock; search does not stall and does not fail.
	held, err := lockfile.AcquireWithin(filepath.Join(kbIndexDir(home), "kb.lock"), time.Second, lockfile.Holder{Name: "other", PID: os.Getpid()})
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()

	t1 := time.Now()
	res2, err := SearchWithMode(context.Background(), s, pages, Query{Terms: Terms("page-a")}, SemanticSearchOptions{
		Mode:       ModeAuto,
		RawQuery:   "page-a",
		Home:       home,
		Embedder:   fastEmb,
		SyncBudget: 500 * time.Millisecond,
		LockWait:   60 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("lock-contended search should not fail: %v", err)
	}
	if time.Since(t1) > 1500*time.Millisecond {
		t.Fatalf("lock-contended search stalled: %s", time.Since(t1))
	}
	if res2.StalePages < 1 {
		t.Fatalf("expected StalePages > 0 under lock contention, got %d", res2.StalePages)
	}
	if len(res2.Hits) == 0 || res2.Hits[0].Page.Slug != "page-a" {
		t.Fatalf("expected existing page-a hit under lock contention, got %+v", res2.Hits)
	}
}

func TestKBPrepareInterruptAndResume(t *testing.T) {
	home, kbDir := isolateKBEnv(t)
	s := Open(kbDir)
	for _, slug := range []string{"p1", "p2", "p3"} {
		if err := s.Write(&Page{Slug: slug, Type: TypeFact, Title: slug, Description: slug, Body: slug}, "add"); err != nil {
			t.Fatal(err)
		}
	}
	pages, _ := s.List()
	ctx, cancel := context.WithCancel(context.Background())
	var count atomic.Int64
	emb := &cancelAfterOneEmbedder{
		base: &fakePageEmbedder{dim: 4, table: map[string][]float32{"p1": {1, 0, 0, 0}, "p2": {0, 1, 0, 0}, "p3": {0, 0, 1, 0}}},
		cancelAfter: 1,
		cancel: cancel,
		count: &count,
	}
	var prog bytes.Buffer
	st1, err := SyncKBVectors(ctx, home, s, pages, emb, 0, DefaultPrepareLockWait, false, &prog)
	if err == nil {
		t.Fatalf("expected cancellation error on interrupted prepare")
	}
	if st1.Indexed != 1 || st1.OutOfDate != 2 {
		t.Fatalf("expected 1 indexed and 2 remaining after interrupt, got %+v", st1)
	}
	if !strings.Contains(prog.String(), "kb prepare: 1/3") {
		t.Fatalf("expected progress output, got %q", prog.String())
	}

	// Resume with fresh context: skips the 1 already-indexed page and embeds only the remaining 2.
	count.Store(0)
	emb.cancelAfter = 0
	prog.Reset()
	st2, err := SyncKBVectors(context.Background(), home, s, pages, emb, 0, DefaultPrepareLockWait, false, &prog)
	if err != nil {
		t.Fatalf("resume SyncKBVectors: %v", err)
	}
	if st2.Skipped != 1 || st2.Indexed != 2 || st2.OutOfDate != 0 || count.Load() != 2 {
		t.Fatalf("expected resume to skip 1 and embed 2, got stats=%+v calls=%d", st2, count.Load())
	}
}

type cancelAfterOneEmbedder struct {
	base        *fakePageEmbedder
	cancelAfter int64
	cancel      context.CancelFunc
	count       *atomic.Int64
}

func (c *cancelAfterOneEmbedder) ModelID() string { return c.base.ModelID() }
func (c *cancelAfterOneEmbedder) Dim() int        { return c.base.Dim() }
func (c *cancelAfterOneEmbedder) EmbedQuery(ctx context.Context, q string) ([]float32, error) {
	return c.base.EmbedQuery(ctx, q)
}
func (c *cancelAfterOneEmbedder) EmbedPassages(ctx context.Context, texts []string) ([][]float32, error) {
	n := c.count.Add(1)
	vecs, err := c.base.EmbedPassages(ctx, texts)
	if c.cancelAfter > 0 && n >= c.cancelAfter {
		c.cancel()
	}
	return vecs, err
}

func TestKBSearchFilteredPreservesOtherPageVectors(t *testing.T) {
	home, kbDir := isolateKBEnv(t)
	emb := &fakePageEmbedder{
		dim: 4,
		table: map[string][]float32{
			"gpu-stall":  {1, 0, 0, 0},
			"dns-record": {0, 1, 0, 0},
			"disk-clean": {0, 0, 1, 0},
		},
	}
	origEmb := testPageEmbedder
	testPageEmbedder = emb
	t.Cleanup(func() { testPageEmbedder = origEmb })

	s := Open(kbDir)
	for _, p := range []*Page{
		{Slug: "gpu-stall", Type: TypeGotcha, Title: "GPU stall", Description: "gpu-stall at high res", Body: "Lower res."},
		{Slug: "dns-record", Type: TypeRunbook, Title: "DNS record", Description: "dns-record update", Body: "Point A record."},
		{Slug: "disk-clean", Type: TypeLesson, Title: "Disk clean", Description: "disk-clean temp dirs", Body: "Remove temp dirs."},
	} {
		if err := s.Write(p, "add"); err != nil {
			t.Fatal(err)
		}
	}

	if _, _, err := runKBWithErr(t, kbDir, "prepare", "--json"); err != nil {
		t.Fatalf("prepare: %v", err)
	}

	ctx := context.Background()
	tDoc := kbDocTarget(home)
	storeKey := storeVectorKey(s)
	before, err := listStoreVectorState(ctx, tDoc, emb.ModelID(), emb.Dim(), storeKey, time.Second)
	if err != nil {
		t.Fatalf("listStoreVectorState before: %v", err)
	}
	if len(before) != 3 {
		t.Fatalf("expected 3 vectors before filtered search, got %d", len(before))
	}

	// Filtered search (--type gotcha) must not delete vectors of runbook/lesson pages.
	stdout, stderr, err := runKBWithErr(t, kbDir, "search", "gpu-stall", "--type", "gotcha", "--mode", "hybrid", "--json")
	if err != nil {
		t.Fatalf("filtered hybrid search failed: %v (stderr=%s)", err, stderr)
	}
	var env struct {
		Mode       string          `json:"mode"`
		StalePages int             `json:"stale_pages"`
		Pages      []searchHitJSON `json:"pages"`
	}
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("unmarshal search json: %v\n%s", err, stdout)
	}
	if env.StalePages != 0 {
		t.Fatalf("expected stale_pages=0, got %d", env.StalePages)
	}
	if len(env.Pages) != 1 || env.Pages[0].Slug != "gpu-stall" {
		t.Fatalf("expected only gpu-stall hit, got %+v", env.Pages)
	}

	after, err := listStoreVectorState(ctx, tDoc, emb.ModelID(), emb.Dim(), storeKey, time.Second)
	if err != nil {
		t.Fatalf("listStoreVectorState after: %v", err)
	}
	if len(after) != len(before) {
		t.Fatalf("filtered search changed store vector count: before=%d after=%d", len(before), len(after))
	}

	// Same check through the MCP tool surface.
	mcpStdout, mcpStderr, code := MCPSearchCommand().Run(ctx, []string{"--dir", kbDir, "--type", "gotcha", "--mode", "hybrid", "gpu-stall"}, "", "")
	if code != 0 {
		t.Fatalf("MCP filtered hybrid search failed (code=%d): %s", code, mcpStderr)
	}
	env = struct {
		Mode       string          `json:"mode"`
		StalePages int             `json:"stale_pages"`
		Pages      []searchHitJSON `json:"pages"`
	}{}
	if err := json.Unmarshal([]byte(mcpStdout), &env); err != nil {
		t.Fatalf("unmarshal MCP json: %v\n%s", err, mcpStdout)
	}
	if env.StalePages != 0 || len(env.Pages) != 1 || env.Pages[0].Slug != "gpu-stall" {
		t.Fatalf("unexpected MCP filtered result: %+v", env)
	}
	afterMCP, err := listStoreVectorState(ctx, tDoc, emb.ModelID(), emb.Dim(), storeKey, time.Second)
	if err != nil {
		t.Fatalf("listStoreVectorState after MCP: %v", err)
	}
	if len(afterMCP) != len(before) {
		t.Fatalf("MCP filtered search changed store vector count: before=%d after=%d", len(before), len(afterMCP))
	}
}
