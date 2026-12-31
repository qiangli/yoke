package kb

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func slugMatchesExpected(slug string, expected []string) bool {
	for _, e := range expected {
		if slug == e || strings.HasPrefix(slug, e) {
			return true
		}
	}
	return false
}

type recordedFixture struct {
	Model    string `json:"model"`
	Revision string `json:"revision"`
	Pages    []struct {
		Slug        string    `json:"slug"`
		Type        string    `json:"type"`
		Title       string    `json:"title"`
		Description string    `json:"description"`
		Tags        []string  `json:"tags,omitempty"`
		Status      string    `json:"status,omitempty"`
		Body        string    `json:"body"`
		Vec         []float32 `json:"vec"`
	} `json:"pages"`
	Questions []struct {
		Question string    `json:"question"`
		Expected []string  `json:"expected,omitempty"`
		Vec      []float32 `json:"vec"`
	} `json:"questions"`
}

type recordedEmbedder struct {
	modelID  string
	dim      int
	passages map[string][]float32
	queries  map[string][]float32
}

func (r *recordedEmbedder) ModelID() string { return r.modelID }
func (r *recordedEmbedder) Dim() int        { return r.dim }
func (r *recordedEmbedder) EmbedPassages(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, txt := range texts {
		v, ok := r.passages[txt]
		if !ok {
			return nil, os.ErrNotExist
		}
		out[i] = v
	}
	return out, nil
}
func (r *recordedEmbedder) EmbedQuery(_ context.Context, query string) ([]float32, error) {
	v, ok := r.queries[query]
	if !ok {
		return nil, os.ErrNotExist
	}
	return v, nil
}

// TestKBSearch28RecordedQuestions replays the 28 recorded questions (24
// in-domain + 4 nonsense) over the 95 live public kb pages using fixed vectors
// recorded from the pure-Go BAAI/bge-small-en-v1.5 encoder — no model file and
// no network required. Enforces >=22/24 hit@3 and >=3/4 nonsense returning
// empty in hybrid mode.
func TestKBSearch28RecordedQuestions(t *testing.T) {
	f, err := os.Open(filepath.Join("testdata", "recorded_28_eval.json.gz"))
	if err != nil {
		t.Fatalf("open recorded fixture: %v", err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("gzip reader for recorded fixture: %v", err)
	}
	defer gz.Close()
	var fix recordedFixture
	if err := json.NewDecoder(gz).Decode(&fix); err != nil {
		t.Fatalf("parse recorded fixture: %v", err)
	}
	if len(fix.Questions) != 28 {
		t.Fatalf("expected 28 recorded questions, got %d", len(fix.Questions))
	}

	home, kbDir := isolateKBEnv(t)
	s := Open(kbDir)
	emb := &recordedEmbedder{
		modelID:  fix.Model + "@" + fix.Revision + "#recorded",
		dim:      len(fix.Pages[0].Vec),
		passages: make(map[string][]float32, len(fix.Pages)),
		queries:  make(map[string][]float32, len(fix.Questions)),
	}
	pages := make([]*Page, 0, len(fix.Pages))
	if err := os.MkdirAll(s.pagesDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, fp := range fix.Pages {
		p := &Page{
			Slug:        fp.Slug,
			Type:        fp.Type,
			Title:       fp.Title,
			Description: fp.Description,
			Tags:        fp.Tags,
			Status:      fp.Status,
			Body:        fp.Body,
		}
		rawPage, err := p.Marshal()
		if err != nil {
			t.Fatalf("marshal %s: %v", fp.Slug, err)
		}
		if err := os.WriteFile(s.PagePath(fp.Slug), rawPage, 0o644); err != nil {
			t.Fatalf("write %s: %v", fp.Slug, err)
		}
		chunks := pageEmbedChunks(p)
		if len(chunks) != 1 {
			t.Fatalf("page %s produced %d chunks, want 1", fp.Slug, len(chunks))
		}
		emb.passages[chunks[0]] = fp.Vec
		pages = append(pages, p)
	}
	for _, q := range fix.Questions {
		emb.queries[q.Question] = q.Vec
	}

	ctx := context.Background()
	if _, err := SyncKBVectors(ctx, home, s, pages, emb, 0, DefaultPrepareLockWait, true, nil); err != nil {
		t.Fatalf("SyncKBVectors: %v", err)
	}

	for _, mode := range []string{ModeLexical, ModeSemantic, ModeHybrid} {
		var pos, neg, h1, h3, abst int
		var hybridPosDur time.Duration
		for _, q := range fix.Questions {
			t0 := time.Now()
			res, err := SearchWithMode(ctx, s, pages, Query{Terms: Terms(q.Question), K: 3}, SemanticSearchOptions{
				Mode:     mode,
				RawQuery: q.Question,
				Home:     home,
				Embedder: emb,
			})
			elapsed := time.Since(t0)
			if err != nil {
				t.Fatalf("mode=%s q=%q: %v", mode, q.Question, err)
			}
			if len(q.Expected) == 0 {
				neg++
				if len(res.Hits) == 0 {
					abst++
				}
				continue
			}
			pos++
			if mode == ModeHybrid {
				hybridPosDur += elapsed
			}
			if len(res.Hits) > 0 && slugMatchesExpected(res.Hits[0].Page.Slug, q.Expected) {
				h1++
			}
			found := false
			for _, h := range res.Hits {
				if slugMatchesExpected(h.Page.Slug, q.Expected) {
					found = true
					break
				}
			}
			if found {
				h3++
			} else if mode == ModeHybrid {
				got := make([]string, len(res.Hits))
				for i, h := range res.Hits {
					got[i] = h.Page.Slug
				}
				t.Logf("[hybrid] MISS q=%q want=%v got=%v", q.Question, q.Expected, got)
			}
		}
		t.Logf("RECORDED 28 [%s]: hit@1=%d/%d  hit@3=%d/%d  nonsense_empty=%d/%d", mode, h1, pos, h3, pos, abst, neg)
		if mode == ModeHybrid {
			t.Logf("RECORDED 28 [hybrid]: 24 searches total=%s mean=%s",
				hybridPosDur.Round(time.Millisecond), (hybridPosDur / time.Duration(pos)).Round(time.Microsecond))
			if h3 < 22 {
				t.Errorf("hybrid hit@3 = %d/%d, want >= 22/24", h3, pos)
			}
			if abst < 3 {
				t.Errorf("hybrid nonsense_empty = %d/%d, want >= 3/4", abst, neg)
			}
		}
	}
}
