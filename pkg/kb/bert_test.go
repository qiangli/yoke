package kb

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

type bertRefEntry struct {
	Text string    `json:"text"`
	IDs  []int     `json:"ids"`
	Vec  []float32 `json:"vec"`
}

func cosineSim32(a, b []float32) float64 {
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

func TestBERTWordPieceEdgeCases(t *testing.T) {
	enc := &bertEncoder{
		vocab: map[string]int{
			"[PAD]": 0, "[UNK]": 100, "[CLS]": 101, "[SEP]": 102,
			"cafe": 10, "naive": 11, "uber": 12, "hello": 13, "##world": 14,
			"中": 15, "文": 16, "-": 17, "!": 18,
		},
		unkID: 100, clsID: 101, sepID: 102, maxSeqLen: 8,
	}
	if got := enc.Tokenize(""); len(got) != 2 || got[0] != 101 || got[1] != 102 {
		t.Fatalf("empty tokenize = %v, want [101 102]", got)
	}
	if got := enc.Tokenize("CAFÉ naïve über"); len(got) != 5 || got[1] != 10 || got[2] != 11 || got[3] != 12 {
		t.Fatalf("accent tokenize = %v, want [101 10 11 12 102]", got)
	}
	if got := enc.Tokenize("中文"); len(got) != 4 || got[1] != 15 || got[2] != 16 {
		t.Fatalf("CJK tokenize = %v, want [101 15 16 102]", got)
	}
	if got := enc.Tokenize("helloworld!"); len(got) != 5 || got[1] != 13 || got[2] != 14 || got[3] != 18 {
		t.Fatalf("wordpiece+punct = %v, want [101 13 14 18 102]", got)
	}
	if got := enc.Tokenize("cafe cafe cafe cafe cafe cafe cafe cafe"); len(got) != 8 || got[0] != 101 || got[7] != 102 {
		t.Fatalf("truncation len=%d got=%v, want len 8 wrapped with CLS/SEP", len(got), got)
	}
}

func TestBERTEncoderMatchesReference20(t *testing.T) {
	modelDir := os.Getenv("KB_TEST_MODEL_DIR")
	if modelDir == "" {
		t.Skip("set KB_TEST_MODEL_DIR to a verified bge-small-en-v1.5 directory to run real-weight parity check")
	}
	refPath := os.Getenv("KB_TEST_REF20")
	if refPath == "" {
		refPath = filepath.Join("testdata", "bert_ref20.json")
	}
	raw, err := os.ReadFile(refPath)
	if err != nil {
		t.Fatalf("read ref20: %v", err)
	}
	var refs []bertRefEntry
	if err := json.Unmarshal(raw, &refs); err != nil {
		t.Fatalf("parse ref20: %v", err)
	}
	if len(refs) < 20 {
		t.Fatalf("expected >= 20 ref entries, got %d", len(refs))
	}

	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	tLoad := time.Now()
	enc, err := loadVerifiedEncoder(modelDir)
	if err != nil {
		t.Fatalf("loadVerifiedEncoder: %v", err)
	}
	loadDur := time.Since(tLoad)
	runtime.ReadMemStats(&m1)

	minCos := 1.0
	var totalDur time.Duration
	var queryDur time.Duration
	idMismatches := 0
	for i, r := range refs {
		gotIDs := enc.Tokenize(r.Text)
		sameIDs := len(gotIDs) == len(r.IDs)
		if sameIDs {
			for j := range gotIDs {
				if gotIDs[j] != r.IDs[j] {
					sameIDs = false
					break
				}
			}
		}
		if !sameIDs {
			idMismatches++
			t.Logf("[%d] token ID diff: got len=%d (%v...), want len=%d (%v...)", i, len(gotIDs), gotIDs[:min(12, len(gotIDs))], len(r.IDs), r.IDs[:min(12, len(r.IDs))])
		}
		t0 := time.Now()
		vecs, err := enc.Embed(context.Background(), []string{r.Text})
		dur := time.Since(t0)
		if err != nil {
			t.Fatalf("[%d] Embed: %v", i, err)
		}
		totalDur += dur
		if i == 3 {
			queryDur = dur
		}
		cos := cosineSim32(vecs[0], r.Vec)
		if cos < minCos {
			minCos = cos
		}
		t.Logf("[%02d] tokens=%3d dur=%8s cos=%.6f text=%q", i, len(gotIDs), dur.Round(time.Microsecond), cos, truncateText(r.Text, 45))
		if cos < 0.999 {
			t.Errorf("[%02d] cosine %.6f < 0.999 for text %q", i, cos, truncateText(r.Text, 60))
		}
	}
	var m2 runtime.MemStats
	runtime.ReadMemStats(&m2)
	t.Logf("SUMMARY: entries=%d idMismatches=%d minCos=%.6f load=%s avg=%s sampleQuery=%s allocAfterLoad=%.1fMB peakSys=%.1fMB",
		len(refs), idMismatches, minCos, loadDur.Round(time.Millisecond), (totalDur / time.Duration(len(refs))).Round(time.Microsecond),
		queryDur.Round(time.Microsecond), float64(m1.Alloc)/(1<<20), float64(m2.Sys)/(1<<20))
}

func truncateText(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}
