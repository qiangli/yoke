package kb

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/dblifecycle"
	"github.com/qiangli/yoke/pkg/dbstore"
	"github.com/qiangli/yoke/pkg/dbstore/vecdb"
	"github.com/qiangli/yoke/pkg/dbvec"
	"github.com/spf13/cobra"
)

const (
	ModeAuto     = "auto"
	ModeLexical  = "lexical"
	ModeSemantic = "semantic"
	ModeHybrid   = "hybrid"

	// KBVectorCollection is the dedicated vec collection inside the shared
	// $BASHY_HOME/index/documents.db sqlite store. Keeping kb vectors in their
	// own collection with their own model identity isolates kb from
	// `bashy search index model` and `indexer.Sync`.
	KBVectorCollection = "kb"

	// BGEQueryPrefix is the official BAAI/bge-small-en-v1.5 retrieval query
	// instruction (added to queries only, never to passages).
	BGEQueryPrefix = "Represent this sentence for searching relevant passages: "

	// Locked fusion and abstention parameters (calibrated on dev_q.tsv):
	// With k=60, w_lex=0.98, w_sem=1.00:
	//   agreement > sem#1 (0.01639) > sem#2 (0.01613) > lex#1 (0.01607) > sem#3 (0.01587) > lex#2 (0.01581)
	// This preserves semantic hit@1 while guaranteeing an exact-term lexical #1
	// can still enter top-3 when semantic misses.
	DefaultLexWeight                 = 0.98
	DefaultSemWeight                 = 1.0
	DefaultRRFK                      = 60.0
	DefaultMinSim                    = 0.59
	DefaultHybridFallbackMinCoverage = 0.5
	defaultStrongLexBM25             = 10.0

	// Bounded sync budgets for `kb search` (never stall or fail a search).
	DefaultSearchSyncBudget = 2 * time.Second
	DefaultSearchLockWait   = 150 * time.Millisecond
	DefaultPrepareLockWait  = 5 * time.Second

	chunk0BodyRunes  = 600
	chunk0TotalRunes = 1800
)

// PageEmbedder turns kb page passages and queries into L2-normalized vectors.
// Production uses the in-process pure-Go BAAI/bge-small-en-v1.5 encoder;
// tests inject a fixed-vector fake with zero model files and zero network.
type PageEmbedder interface {
	ModelID() string
	Dim() int
	EmbedPassages(ctx context.Context, texts []string) ([][]float32, error)
	EmbedQuery(ctx context.Context, query string) ([]float32, error)
}

type bgePageEmbedder struct {
	enc *bertEncoder
}

func (b *bgePageEmbedder) ModelID() string {
	return EmbedModelName + "@" + EmbedModelRevision + "#" + pinnedModelFiles[2].SHA256
}
func (b *bgePageEmbedder) Dim() int { return b.enc.hiddenSize }
func (b *bgePageEmbedder) EmbedPassages(ctx context.Context, texts []string) ([][]float32, error) {
	return b.enc.Embed(ctx, texts)
}
func (b *bgePageEmbedder) EmbedQuery(ctx context.Context, query string) ([]float32, error) {
	vecs, err := b.enc.Embed(ctx, []string{BGEQueryPrefix + query})
	if err != nil {
		return nil, err
	}
	return vecs[0], nil
}

// Test hooks (nil/default in production).
var (
	testPageEmbedder     PageEmbedder
	modelDownloadBaseURL = EmbedModelBaseURL
)

func validSearchMode(mode string) bool {
	switch mode {
	case "", ModeAuto, ModeLexical, ModeSemantic, ModeHybrid:
		return true
	default:
		return false
	}
}

// semanticStatusWeight scales compressed cosine and RRF scores gently so a
// validated page wins ties and near-ties without jumping 15 ranks over a much
// better semantic match (unlike BM25's 1.25x over wide [0.5..30] scores).
func semanticStatusWeight(status string) float64 {
	switch status {
	case StatusValidated:
		return 1.02
	case StatusStale:
		return 0.85
	default:
		return 1.0
	}
}

func bashyIndexHome() string {
	if h := strings.TrimSpace(os.Getenv("BASHY_HOME")); h != "" {
		return h
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return ".bashy"
	}
	return filepath.Join(h, ".bashy")
}

func kbIndexDir(home string) string { return filepath.Join(home, "index") }

func kbDocTarget(home string) dbstore.Target {
	return dbstore.Target{
		Engine: "sqlite",
		Mode:   dbstore.Persistent,
		Path:   filepath.Join(kbIndexDir(home), "documents.db"),
	}
}

func kbCatOp(ctx context.Context, t dbstore.Target, op string, in any, exclusive bool, wait time.Duration) (dblifecycle.Outcome, error) {
	b, err := json.Marshal(in)
	if err != nil {
		return dblifecycle.Outcome{}, err
	}
	_, out, err := (dblifecycle.Service{}).RunCategory(ctx, t, op, b, exclusive, wait)
	return out, err
}

// storeVectorKey uniquely identifies one kb store ring (and owner principal for
// owner-scoped agent rings) from its resolved absolute path, so rings sharing
// documents.db never collide or leak across one another.
func storeVectorKey(s *Store) string {
	dir := s.Dir()
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	dir = filepath.Clean(dir)
	raw := "store:" + dir
	if s.ownerScoped {
		raw = "agent:" + s.owner + ":" + dir
	}
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:8])
}

// pageEmbedChunks produces the bounded passage text(s) for a page.
// Approval-rule pages (type: rule or rule_key) are never embedded.
func pageEmbedChunks(p *Page) []string {
	if p == nil || IsApprovalRule(p) {
		return nil
	}
	var parts []string
	if t := strings.TrimSpace(p.Title); t != "" {
		parts = append(parts, t)
	}
	if d := strings.TrimSpace(p.Description); d != "" {
		parts = append(parts, d)
	}
	if len(p.Tags) > 0 {
		parts = append(parts, strings.Join(p.Tags, " "))
	}
	if body := strings.TrimSpace(p.Body); body != "" {
		parts = append(parts, trimRunes(body, chunk0BodyRunes))
	}
	chunk0 := trimRunes(strings.Join(parts, "\n"), chunk0TotalRunes)
	if strings.TrimSpace(chunk0) == "" {
		return nil
	}
	return []string{chunk0}
}

func trimRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

func chunksContentHash(chunks []string) string {
	h := sha256.New()
	for _, c := range chunks {
		h.Write([]byte(c))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

type kbVecMeta struct {
	Store string `json:"store"`
	Slug  string `json:"slug"`
	Hash  string `json:"hash"`
}

type kbVecCollection struct {
	Name      string `json:"name"`
	Dimension int    `json:"dimension"`
	Metric    string `json:"metric"`
	Model     string `json:"model"`
	Vectors   int64  `json:"vectors"`
}

func findKBCollection(ctx context.Context, t dbstore.Target, wait time.Duration) (kbVecCollection, bool, error) {
	if _, err := os.Stat(t.Path); errors.Is(err, os.ErrNotExist) {
		return kbVecCollection{}, false, nil
	}
	out, err := kbCatOp(ctx, t, dbvec.OpCollectionList, dbvec.Input{}, false, wait)
	if err != nil {
		return kbVecCollection{}, false, err
	}
	b, err := json.Marshal(out.Result)
	if err != nil {
		return kbVecCollection{}, false, err
	}
	var list struct {
		Collections []kbVecCollection `json:"collections"`
	}
	if err := json.Unmarshal(b, &list); err != nil {
		return kbVecCollection{}, false, err
	}
	for _, c := range list.Collections {
		if c.Name == KBVectorCollection {
			return c, true, nil
		}
	}
	return kbVecCollection{}, false, nil
}

func ensureKBCollection(ctx context.Context, home, modelID string, dim int, rebuild bool, wait time.Duration) (dbstore.Target, error) {
	dir := kbIndexDir(home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return dbstore.Target{}, err
	}
	t := kbDocTarget(home)
	if _, err := (dblifecycle.Service{}).Create(ctx, t, wait); err != nil && !errors.Is(err, dbstore.ErrExists) {
		return dbstore.Target{}, err
	}
	coll, exists, err := findKBCollection(ctx, t, wait)
	if err != nil {
		return dbstore.Target{}, err
	}
	if exists {
		if coll.Model == modelID && coll.Dimension == dim {
			return t, nil
		}
		if !rebuild {
			return dbstore.Target{}, fmt.Errorf("kb vector collection model mismatch (have %s dim=%d, want %s dim=%d)", coll.Model, coll.Dimension, modelID, dim)
		}
		if _, err := kbCatOp(ctx, t, dbvec.OpCollectionRm, dbvec.Input{Collection: KBVectorCollection}, true, wait); err != nil {
			return dbstore.Target{}, err
		}
	}
	_, err = kbCatOp(ctx, t, dbvec.OpCollectionAdd, dbvec.Input{
		Collection: KBVectorCollection,
		Model:      modelID,
		Dimension:  dim,
		Metric:     "cosine",
	}, true, wait)
	if err != nil && !errors.Is(err, dbstore.ErrExists) {
		return dbstore.Target{}, err
	}
	return t, nil
}

func encodeVecTagged(vec []float32) (json.RawMessage, error) {
	return json.Marshal(map[string]string{
		"t":     "vec",
		"dtype": "f32",
		"b64":   base64.StdEncoding.EncodeToString(vecdb.F32(vec)),
	})
}

type kbVecSearchHit struct {
	ID       string          `json:"id"`
	Revision int64           `json:"revision"`
	Distance float64         `json:"distance"`
	Metadata json.RawMessage `json:"metadata"`
}

func searchStoreVectors(ctx context.Context, t dbstore.Target, modelID string, queryVec []float32, storeKey string, wait time.Duration) ([]kbVecSearchHit, error) {
	tagged, err := encodeVecTagged(queryVec)
	if err != nil {
		return nil, err
	}
	filter, err := json.Marshal(map[string]any{"field": "store", "op": "eq", "value": storeKey})
	if err != nil {
		return nil, err
	}
	out, err := kbCatOp(ctx, t, dbvec.OpSearch, dbvec.Input{
		Collection: KBVectorCollection,
		Vector:     tagged,
		Model:      modelID,
		Filter:     filter,
		Limit:      dbvec.MaxLimit,
		MaxBytes:   dbvec.MaxMaxBytes,
	}, false, wait)
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(out.Result)
	if err != nil {
		return nil, err
	}
	var res struct {
		Hits []kbVecSearchHit `json:"hits"`
	}
	if err := json.Unmarshal(b, &res); err != nil {
		return nil, err
	}
	return res.Hits, nil
}

type storedSlugInfo struct {
	hash string
	rev  int64
}

func listStoreVectorState(ctx context.Context, t dbstore.Target, modelID string, dim int, storeKey string, wait time.Duration) (map[string]*storedSlugInfo, error) {
	probe := make([]float32, dim)
	probe[0] = 1
	hits, err := searchStoreVectors(ctx, t, modelID, probe, storeKey, wait)
	if err != nil {
		return nil, err
	}
	return indexStoreVectorHits(storeKey, hits), nil
}

func indexStoreVectorHits(storeKey string, hits []kbVecSearchHit) map[string]*storedSlugInfo {
	out := map[string]*storedSlugInfo{}
	for _, h := range hits {
		var meta kbVecMeta
		if json.Unmarshal(h.Metadata, &meta) != nil || meta.Store != storeKey || meta.Slug == "" {
			continue
		}
		out[meta.Slug] = &storedSlugInfo{hash: meta.Hash, rev: h.Revision}
	}
	return out
}

func storeNeedsVectorSync(storeKey string, pages []*Page, hits []kbVecSearchHit) bool {
	existing := indexStoreVectorHits(storeKey, hits)
	liveCount := 0
	for _, p := range pages {
		if p.Status == StatusSuperseded || IsApprovalRule(p) {
			continue
		}
		chunks := pageEmbedChunks(p)
		if len(chunks) == 0 {
			continue
		}
		liveCount++
		cur, ok := existing[p.Slug]
		if !ok || cur.hash != chunksContentHash(chunks) {
			return true
		}
	}
	return len(existing) != liveCount
}

// SyncStats reports what an incremental kb vector sync did.
type SyncStats struct {
	Indexed   int `json:"indexed"`
	Skipped   int `json:"skipped"`
	Removed   int `json:"removed"`
	OutOfDate int `json:"out_of_date"`
}

// SyncKBVectors incrementally synchronizes visible, non-superseded, non-rule
// pages of store into the shared $BASHY_HOME/index/documents.db "kb" collection.
// When budget > 0 (e.g. during kb search), it stops cleanly when the budget
// expires or lock contention occurs and reports how many pages remain out of date.
func SyncKBVectors(ctx context.Context, home string, store *Store, pages []*Page, emb PageEmbedder, budget, lockWait time.Duration, rebuild bool, progress io.Writer) (SyncStats, error) {
	var stats SyncStats
	if emb == nil {
		return stats, fmt.Errorf("kb: no embedder available")
	}
	dir := kbIndexDir(home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return stats, err
	}
	lockPath := filepath.Join(dir, "kb.lock")
	lock, err := lockfile.AcquireWithin(lockPath, lockWait, lockfile.Holder{Name: "kb-vec", PID: os.Getpid(), Intent: "kb vector sync"})
	if err != nil {
		// Another process holds the lock; count all eligible embeddable pages as potentially out of date.
		for _, p := range pages {
			if p.Status != StatusSuperseded && !IsApprovalRule(p) && len(pageEmbedChunks(p)) > 0 {
				stats.OutOfDate++
			}
		}
		return stats, err
	}
	defer lock.Release()

	wait := lockWait
	if wait < 500*time.Millisecond {
		wait = 500 * time.Millisecond
	}
	t, err := ensureKBCollection(ctx, home, emb.ModelID(), emb.Dim(), rebuild, wait)
	if err != nil {
		return stats, err
	}
	storeKey := storeVectorKey(store)
	existing, err := listStoreVectorState(ctx, t, emb.ModelID(), emb.Dim(), storeKey, wait)
	if err != nil {
		return stats, err
	}

	type workItem struct {
		slug   string
		chunks []string
		hash   string
	}
	live := map[string]bool{}
	var todo []workItem
	for _, p := range pages {
		if p.Status == StatusSuperseded || IsApprovalRule(p) {
			continue
		}
		chunks := pageEmbedChunks(p)
		if len(chunks) == 0 {
			continue
		}
		live[p.Slug] = true
		h := chunksContentHash(chunks)
		if cur, ok := existing[p.Slug]; ok && cur.hash == h {
			stats.Skipped++
			continue
		}
		todo = append(todo, workItem{slug: p.Slug, chunks: chunks, hash: h})
	}

	// Remove vectors for deleted, forgotten, or superseded pages first in one batch (fast, no model inference).
	var rmOps []dbvec.BatchOp
	for slug := range existing {
		if live[slug] {
			continue
		}
		rmOps = append(rmOps, dbvec.BatchOp{
			Op: "rm",
			ID: storeKey + ":" + slug,
		})
		stats.Removed++
	}
	if len(rmOps) > 0 {
		if _, err := kbCatOp(ctx, t, dbvec.OpBatch, dbvec.Input{
			Collection: KBVectorCollection,
			Ops:        rmOps,
		}, false, wait); err != nil {
			// Fall back to individual deletes if any entry disappeared concurrently.
			for _, op := range rmOps {
				if _, err := kbCatOp(ctx, t, dbvec.OpRm, dbvec.Input{Collection: KBVectorCollection, ID: op.ID}, false, wait); err != nil && !errors.Is(err, dbstore.ErrNotFound) {
					return stats, err
				}
			}
		}
	}

	var deadline time.Time
	if budget > 0 {
		deadline = time.Now().Add(budget)
	}
	totalTodo := len(todo)
	const flushBatchPages = 16
	var pendingOps []dbvec.BatchOp
	pendingPages := 0
	flush := func(flushCtx context.Context) error {
		if len(pendingOps) == 0 {
			return nil
		}
		if _, err := kbCatOp(flushCtx, t, dbvec.OpBatch, dbvec.Input{
			Collection: KBVectorCollection,
			Ops:        pendingOps,
		}, false, wait); err != nil {
			return err
		}
		stats.Indexed += pendingPages
		pendingOps = pendingOps[:0]
		pendingPages = 0
		if progress != nil && (stats.Indexed == 1 || stats.Indexed%10 == 0 || stats.Indexed == totalTodo || stats.Indexed%flushBatchPages == 0) {
			fmt.Fprintf(progress, "kb prepare: %d/%d pages embedded (%d skipped, %d removed)\n", stats.Indexed, totalTodo, stats.Skipped, stats.Removed)
		}
		return nil
	}

	for i, item := range todo {
		if err := ctx.Err(); err != nil {
			fctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = flush(fctx)
			cancel()
			stats.OutOfDate = totalTodo - stats.Indexed
			return stats, err
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			if err := flush(ctx); err != nil {
				return stats, err
			}
			stats.OutOfDate = totalTodo - i
			return stats, nil
		}
		vecs, err := emb.EmbedPassages(ctx, item.chunks)
		if err != nil {
			fctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = flush(fctx)
			cancel()
			stats.OutOfDate = totalTodo - stats.Indexed
			return stats, err
		}
		if len(vecs) != len(item.chunks) {
			return stats, fmt.Errorf("kb sync: embedding count mismatch (%d != %d)", len(vecs), len(item.chunks))
		}
		metaBytes, _ := json.Marshal(kbVecMeta{Store: storeKey, Slug: item.slug, Hash: item.hash})
		rawVec, err := encodeVecTagged(vecs[0])
		if err != nil {
			return stats, err
		}
		op := dbvec.BatchOp{
			Op:       "put",
			ID:       storeKey + ":" + item.slug,
			Vector:   rawVec,
			Model:    emb.ModelID(),
			Metadata: metaBytes,
		}
		if cur := existing[item.slug]; cur != nil {
			r := cur.rev
			op.IfRevision = &r
		} else {
			op.IfAbsent = true
		}
		pendingOps = append(pendingOps, op)
		pendingPages++
		if pendingPages >= flushBatchPages || (!deadline.IsZero() && pendingPages >= 4) {
			if err := flush(ctx); err != nil {
				return stats, err
			}
		}
	}
	if err := flush(ctx); err != nil {
		return stats, err
	}
	return stats, nil
}

// removePageVectors physically deletes the stored vector for slug in store
// from $BASHY_HOME/index/documents.db without loading any embedding model.
func removePageVectors(ctx context.Context, home string, store *Store, slug string) error {
	t := kbDocTarget(home)
	if _, err := os.Stat(t.Path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	lockPath := filepath.Join(kbIndexDir(home), "kb.lock")
	lock, err := lockfile.AcquireWithin(lockPath, DefaultPrepareLockWait, lockfile.Holder{Name: "kb-forget", PID: os.Getpid(), Intent: "remove forgotten kb vectors"})
	if err != nil {
		return err
	}
	defer lock.Release()

	_, exists, err := findKBCollection(ctx, t, 2*time.Second)
	if err != nil || !exists {
		return err
	}
	_, err = kbCatOp(ctx, t, dbvec.OpRm, dbvec.Input{
		Collection: KBVectorCollection,
		ID:         storeVectorKey(store) + ":" + slug,
	}, false, 2*time.Second)
	if errors.Is(err, dbstore.ErrNotFound) {
		return nil
	}
	return err
}

// SearchResult carries ranked hits plus mode/fallback/staleness metadata.
type SearchResult struct {
	Hits       []Hit
	Mode       string
	Fallback   bool
	Notice     string
	StalePages int
}

// SemanticSearchOptions controls hybrid/semantic kb search.
type SemanticSearchOptions struct {
	Mode       string       // auto|lexical|semantic|hybrid
	RawQuery   string       // original natural-language query text
	Home       string       // BASHY_HOME (defaults to bashyIndexHome())
	Embedder   PageEmbedder // optional injected embedder (tests); nil uses verified on-disk BGE model
	SyncPages  []*Page      // full store pages for vector sync (defaults to pages when empty)
	MinSim     float64      // cosine similarity cutoff (0 = DefaultMinSim)
	LexWeight  float64      // RRF weight for lexical rank (0 = DefaultLexWeight)
	SemWeight  float64      // RRF weight for semantic rank (0 = DefaultSemWeight)
	RRFK       float64      // RRF constant (0 = DefaultRRFK)
	SyncBudget time.Duration
	LockWait   time.Duration
}

func resolveActiveEmbedder(home string, injected PageEmbedder) (PageEmbedder, string, error) {
	if injected != nil {
		return injected, "", nil
	}
	if testPageEmbedder != nil {
		return testPageEmbedder, "", nil
	}
	dir := ModelDir(home)
	enc, err := loadVerifiedEncoder(dir)
	if err != nil {
		reason := "model not prepared"
		if strings.Contains(err.Error(), "broken") || strings.Contains(err.Error(), "SHA-256") {
			reason = "model failed SHA-256 check"
		}
		notice := fmt.Sprintf("kb search: words only (%s) — prepare once with: bashy kb prepare", reason)
		return nil, notice, err
	}
	return &bgePageEmbedder{enc: enc}, "", nil
}

// SearchWithMode runs kb search in auto, lexical, semantic, or hybrid mode.
func SearchWithMode(ctx context.Context, store *Store, pages []*Page, q Query, opts SemanticSearchOptions) (SearchResult, error) {
	mode := strings.TrimSpace(opts.Mode)
	if mode == "" {
		mode = ModeAuto
	}
	if !validSearchMode(mode) {
		return SearchResult{}, fmt.Errorf("kb: invalid mode %q (auto|lexical|semantic|hybrid)", mode)
	}
	if mode == ModeLexical || strings.TrimSpace(opts.RawQuery) == "" {
		return SearchResult{Hits: Search(pages, q), Mode: ModeLexical}, nil
	}

	home := opts.Home
	if home == "" {
		home = bashyIndexHome()
	}
	minSim := opts.MinSim
	if minSim <= 0 {
		minSim = DefaultMinSim
	}
	wLex := opts.LexWeight
	if wLex <= 0 {
		wLex = DefaultLexWeight
	}
	wSem := opts.SemWeight
	if wSem <= 0 {
		wSem = DefaultSemWeight
	}
	rrfK := opts.RRFK
	if rrfK <= 0 {
		rrfK = DefaultRRFK
	}
	syncBudget := opts.SyncBudget
	if syncBudget <= 0 {
		syncBudget = DefaultSearchSyncBudget
	}
	lockWait := opts.LockWait
	if lockWait <= 0 {
		lockWait = DefaultSearchLockWait
	}

	fallbackToLexical := func(notice string, err error) (SearchResult, error) {
		if mode == ModeAuto {
			return SearchResult{
				Hits:     Search(pages, q),
				Mode:     ModeLexical,
				Fallback: true,
				Notice:   notice,
			}, nil
		}
		return SearchResult{}, err
	}

	emb, notice, err := resolveActiveEmbedder(home, opts.Embedder)
	if err != nil {
		return fallbackToLexical(notice, fmt.Errorf("kb search --mode %s: %w (run: bashy kb prepare)", mode, err))
	}

	t := kbDocTarget(home)
	if _, err := os.Stat(t.Path); errors.Is(err, os.ErrNotExist) {
		return fallbackToLexical(
			"kb search: words only (vector index not prepared) — prepare once with: bashy kb prepare",
			fmt.Errorf("kb search --mode %s: vector index not prepared (run: bashy kb prepare)", mode),
		)
	}

	qVec, err := emb.EmbedQuery(ctx, opts.RawQuery)
	if err != nil {
		return fallbackToLexical("kb search: words only (embedding failed) — run: bashy kb prepare",
			fmt.Errorf("kb search --mode %s: embed query: %w", mode, err))
	}

	storeKey := storeVectorKey(store)
	rawHits, err := searchStoreVectors(ctx, t, emb.ModelID(), qVec, storeKey, 2*time.Second)
	if err != nil {
		switch {
		case errors.Is(err, dbstore.ErrNotFound):
			return fallbackToLexical(
				"kb search: words only (vector index not prepared) — prepare once with: bashy kb prepare",
				fmt.Errorf("kb search --mode %s: vector index not prepared (run: bashy kb prepare)", mode),
			)
		case errors.Is(err, dbstore.ErrInvalidInput) && (strings.Contains(err.Error(), "vector model") || strings.Contains(err.Error(), "vector has dimension")):
			return fallbackToLexical(
				"kb search: words only (vector index model mismatch) — prepare once with: bashy kb prepare",
				fmt.Errorf("kb search --mode %s: vector index model mismatch (run: bashy kb prepare)", mode),
			)
		default:
			return fallbackToLexical("kb search: words only (vector search unavailable)",
				fmt.Errorf("kb search --mode %s: vector search: %w", mode, err))
		}
	}

	syncPages := opts.SyncPages
	if len(syncPages) == 0 {
		syncPages = pages
	}

	// Fast-path freshness check in memory: skip lock acquisition and sync when
	// every live page already matches its indexed hash and no stale slugs remain.
	var stalePages int
	if storeNeedsVectorSync(storeKey, syncPages, rawHits) {
		syncCtx, cancel := context.WithTimeout(ctx, syncBudget+500*time.Millisecond)
		stats, syncErr := SyncKBVectors(syncCtx, home, store, syncPages, emb, syncBudget, lockWait, false, nil)
		cancel()
		if syncErr != nil {
			stalePages = stats.OutOfDate
			if stalePages == 0 {
				for _, p := range syncPages {
					if p.Status != StatusSuperseded && !IsApprovalRule(p) && len(pageEmbedChunks(p)) > 0 {
						stalePages++
					}
				}
			}
		} else {
			stalePages = stats.OutOfDate
		}
		if stats.Indexed > 0 || stats.Removed > 0 {
			if refreshed, rerr := searchStoreVectors(ctx, t, emb.ModelID(), qVec, storeKey, 2*time.Second); rerr == nil {
				rawHits = refreshed
			}
		}
	}

	elig := eligible(pages, q)
	eligBySlug := make(map[string]*Page, len(elig))
	for _, p := range elig {
		eligBySlug[p.Slug] = p
	}

	// Collapse chunk hits to best cosine similarity per eligible slug.
	bestSim := map[string]float64{}
	for _, h := range rawHits {
		var meta kbVecMeta
		if json.Unmarshal(h.Metadata, &meta) != nil || meta.Store != storeKey {
			continue
		}
		if _, ok := eligBySlug[meta.Slug]; !ok {
			continue
		}
		sim := 1.0 - h.Distance
		if cur, seen := bestSim[meta.Slug]; !seen || sim > cur {
			bestSim[meta.Slug] = sim
		}
	}

	type semEntry struct {
		page *Page
		sim  float64
	}
	var topSim float64
	for _, sim := range bestSim {
		if sim > topSim {
			topSim = sim
		}
	}
	var semRanked []semEntry
	if topSim >= minSim {
		// Query cleared the semantic closeness floor; keep candidates within a
		// small margin below minSim so rank 2-3 semantic evidence still joins RRF.
		candFloor := minSim - 0.05
		for slug, sim := range bestSim {
			if sim < candFloor {
				continue
			}
			semRanked = append(semRanked, semEntry{page: eligBySlug[slug], sim: sim})
		}
	}
	slices.SortFunc(semRanked, func(a, b semEntry) int {
		if a.sim != b.sim {
			if a.sim > b.sim {
				return -1
			}
			return 1
		}
		return strings.Compare(a.page.Slug, b.page.Slug)
	})
	if len(semRanked) > 20 {
		semRanked = semRanked[:20]
	}

	k := q.K
	if k <= 0 {
		k = DefaultK
	}

	if mode == ModeSemantic {
		hits := make([]Hit, 0, min(k, len(semRanked)))
		for _, s := range semRanked {
			if s.sim < minSim {
				continue
			}
			score := s.sim * semanticStatusWeight(s.page.Status)
			hits = append(hits, Hit{Page: s.page, Score: score})
		}
		sort.SliceStable(hits, func(i, j int) bool {
			if hits[i].Score != hits[j].Score {
				return hits[i].Score > hits[j].Score
			}
			return hits[i].Page.Slug < hits[j].Page.Slug
		})
		if len(hits) > k {
			hits = hits[:k]
		}
		return SearchResult{Hits: hits, Mode: ModeSemantic, StalePages: stalePages}, nil
	}

	// Hybrid (also served by auto when ready): weighted RRF of bounded lexical + semantic.
	// Cap lexical candidates to a small top window (matching kb search's precision-over-recall
	// contract) so deep tail single-word matches never outscore rank-1 semantic hits in RRF.
	lexQ := q
	lexQ.K = max(5, k*2)
	lexHits := Search(pages, lexQ)

	// Nonsense abstention: when semantic finds nothing above minSim, require
	// either strong lexical coverage (>= 0.5) or a high-IDF exact lexical hit
	// (BM25 >= 10.0) so off-topic queries return empty while exact error codes
	// still match.
	terms := queryTerms(q.Terms)
	if len(semRanked) == 0 && len(terms) > 0 {
		var bestCov, topBM25 float64
		for _, h := range lexHits {
			if cov := float64(h.Matched) / float64(len(terms)); cov > bestCov {
				bestCov = cov
			}
			if h.Score > topBM25 {
				topBM25 = h.Score
			}
		}
		fbMinCov := q.MinCoverage
		if fbMinCov <= 0 {
			fbMinCov = DefaultHybridFallbackMinCoverage
		}
		if bestCov < fbMinCov && topBM25 < defaultStrongLexBM25 {
			return SearchResult{Hits: nil, Mode: ModeHybrid, StalePages: stalePages}, nil
		}
	}

	fused := map[string]float64{}
	matchedBySlug := map[string]int{}
	for i, h := range lexHits {
		fused[h.Page.Slug] += wLex / (rrfK + float64(i+1))
		matchedBySlug[h.Page.Slug] = h.Matched
	}
	for i, s := range semRanked {
		fused[s.page.Slug] += wSem / (rrfK + float64(i+1))
	}

	hits := make([]Hit, 0, len(fused))
	for slug, score := range fused {
		p := eligBySlug[slug]
		if p == nil {
			continue
		}
		score *= semanticStatusWeight(p.Status)
		if q.UseWeight != 0 && q.Use != nil {
			if u := q.Use[p.Slug]; u != nil {
				now := q.Now
				if now.IsZero() {
					now = time.Now()
				}
				score += q.UseWeight * u.BaseLevel(now, DefaultDecay)
			}
		}
		hits = append(hits, Hit{Page: p, Score: score, Matched: matchedBySlug[slug]})
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].Page.Slug < hits[j].Page.Slug
	})
	if len(hits) > k {
		hits = hits[:k]
	}
	return SearchResult{Hits: hits, Mode: ModeHybrid, StalePages: stalePages}, nil
}

// --- prepare subcommand --------------------------------------------------

type prepareResultJSON struct {
	Model      string `json:"model"`
	Revision   string `json:"revision"`
	License    string `json:"license"`
	SizeBytes  int64  `json:"size_bytes"`
	Dimension  int    `json:"dimension"`
	ModelDir   string `json:"model_dir"`
	IndexDB    string `json:"index_db"`
	Downloaded int    `json:"downloaded_files"`
	Indexed    int    `json:"indexed"`
	Skipped    int    `json:"skipped"`
	Removed    int    `json:"removed"`
}

func newPrepareCmd(dir, ring *string) *cobra.Command {
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   "prepare",
		Short: "Download the small local embedding model once and index kb pages",
		Long: fmt.Sprintf(`Prepare local semantic and hybrid kb search once:
  Model:   %s (%s licence, %.1f MB, revision %s)
  Storage: $BASHY_HOME/models/%s/ (verified by SHA-256 before use)
  Vectors: $BASHY_HOME/index/documents.db (collection %q)

No external model service is required and nothing is sent off this computer.
Interrupting and re-running resumes where it stopped.`,
			EmbedModelName, EmbedModelLicense, float64(EmbedModelTotalBytes())/1e6, EmbedModelRevision[:12], EmbedModelSlug, KBVectorCollection),
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			ctx := c.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			home := bashyIndexHome()
			modelDir := ModelDir(home)
			var (
				emb        PageEmbedder
				downloaded int
				err        error
			)
			if testPageEmbedder != nil {
				emb = testPageEmbedder
			} else {
				if !jsonOut {
					fmt.Fprintf(c.ErrOrStderr(), "kb prepare: %s (%s licence, %.1f MB, rev %s)\n",
						EmbedModelName, EmbedModelLicense, float64(EmbedModelTotalBytes())/1e6, EmbedModelRevision[:12])
				}
				downloaded, err = DownloadModelFiles(ctx, modelDir, modelDownloadBaseURL, nil)
				if err != nil {
					return err
				}
				enc, err := loadVerifiedEncoder(modelDir)
				if err != nil {
					return err
				}
				emb = &bgePageEmbedder{enc: enc}
			}

			store := openRing(*dir, *ring)
			pages, err := store.List()
			if err != nil {
				return err
			}
			pages = WithDefaults(pages)
			tombs, err := store.Tombstones()
			if err != nil {
				return err
			}
			pages = ExcludeApprovalRules(HideForgotten(pages, tombs, time.Now()))

			var prog io.Writer
			if !jsonOut {
				prog = c.ErrOrStderr()
			}
			stats, err := SyncKBVectors(ctx, home, store, pages, emb, 0, DefaultPrepareLockWait, true, prog)
			if err != nil {
				return err
			}
			res := prepareResultJSON{
				Model:      EmbedModelName,
				Revision:   EmbedModelRevision,
				License:    EmbedModelLicense,
				SizeBytes:  EmbedModelTotalBytes(),
				Dimension:  emb.Dim(),
				ModelDir:   modelDir,
				IndexDB:    kbDocTarget(home).Path,
				Downloaded: downloaded,
				Indexed:    stats.Indexed,
				Skipped:    stats.Skipped,
				Removed:    stats.Removed,
			}
			if jsonOut {
				enc := json.NewEncoder(c.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(res)
			}
			fmt.Fprintf(c.OutOrStdout(), "kb prepared: %s (%s, %.1f MB) — %d indexed, %d unchanged, %d removed\n",
				res.Model, res.License, float64(res.SizeBytes)/1e6, res.Indexed, res.Skipped, res.Removed)
			return nil
		},
	}
	cmd.Flags().BoolVar(&jsonOut, "json", false, "JSON output")
	return cmd
}
