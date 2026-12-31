package kb

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"runtime"
	"strings"
	"sync"
	"unicode"
	"unsafe"

	"golang.org/x/text/unicode/norm"
)

// bertEncoder is a pure-Go BERT encoder matching BAAI/bge-small-en-v1.5
// (WordPiece uncased tokenizer, 12-layer BERT encoder, CLS pooling, L2 norm).
// Zero cgo, zero external inference service, portable across macOS/Linux/Windows.
type bertEncoder struct {
	vocab      map[string]int
	unkID      int
	clsID      int
	sepID      int
	maxSeqLen  int
	hiddenSize int
	numHeads   int
	interSize  int
	layerEps   float64

	rawBuf   []byte // keeps zero-copy float32 views alive
	unmap    func() error
	wordEmb  []float32
	posEmb  []float32
	typeEmb []float32
	embLNW  []float32
	embLNB  []float32
	layers  []bertLayer
}

type bertLayer struct {
	qW, qB       []float32
	kW, kB       []float32
	vW, vB       []float32
	oW, oB       []float32
	attnLNW      []float32
	attnLNB      []float32
	interW       []float32
	interB       []float32
	outW, outB   []float32
	outLNW       []float32
	outLNB       []float32
}

type bertConfig struct {
	HiddenSize            int     `json:"hidden_size"`
	NumHiddenLayers       int     `json:"num_hidden_layers"`
	NumAttentionHeads     int     `json:"num_attention_heads"`
	IntermediateSize      int     `json:"intermediate_size"`
	MaxPositionEmbeddings int     `json:"max_position_embeddings"`
	LayerNormEps          float64 `json:"layer_norm_eps"`
	VocabSize             int     `json:"vocab_size"`
}

func loadBERTEncoder(configPath, vocabPath, weightsPath string) (*bertEncoder, error) {
	cfgBytes, err := os.ReadFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("kb embed: read config: %w", err)
	}
	var cfg bertConfig
	if err := json.Unmarshal(cfgBytes, &cfg); err != nil {
		return nil, fmt.Errorf("kb embed: parse config: %w", err)
	}
	if cfg.HiddenSize <= 0 || cfg.NumHiddenLayers <= 0 || cfg.NumAttentionHeads <= 0 || cfg.HiddenSize%cfg.NumAttentionHeads != 0 {
		return nil, fmt.Errorf("kb embed: invalid model config")
	}
	if cfg.LayerNormEps == 0 {
		cfg.LayerNormEps = 1e-12
	}
	if cfg.MaxPositionEmbeddings <= 0 {
		cfg.MaxPositionEmbeddings = 512
	}

	vocab, err := loadWordPieceVocab(vocabPath)
	if err != nil {
		return nil, err
	}
	unkID, okU := vocab["[UNK]"]
	clsID, okC := vocab["[CLS]"]
	sepID, okS := vocab["[SEP]"]
	if !okU || !okC || !okS {
		return nil, fmt.Errorf("kb embed: vocab missing required special tokens")
	}

	raw, unmap, err := mmapReadOnly(weightsPath)
	if err != nil {
		return nil, fmt.Errorf("kb embed: map weights: %w", err)
	}
	tensors, err := parseSafetensorsF32(raw)
	if err != nil {
		_ = unmap()
		return nil, err
	}
	req := func(name string, want int) ([]float32, error) {
		v, ok := tensors[name]
		if !ok {
			return nil, fmt.Errorf("kb embed: missing tensor %s", name)
		}
		if len(v) != want {
			return nil, fmt.Errorf("kb embed: tensor %s length %d != %d", name, len(v), want)
		}
		return v, nil
	}

	H := cfg.HiddenSize
	I := cfg.IntermediateSize
	enc := &bertEncoder{
		vocab:      vocab,
		unkID:      unkID,
		clsID:      clsID,
		sepID:      sepID,
		maxSeqLen:  cfg.MaxPositionEmbeddings,
		hiddenSize: H,
		numHeads:   cfg.NumAttentionHeads,
		interSize:  I,
		layerEps:   cfg.LayerNormEps,
		rawBuf:     raw,
		unmap:      unmap,
		layers:     make([]bertLayer, cfg.NumHiddenLayers),
	}
	fail := func(e error) (*bertEncoder, error) {
		_ = unmap()
		return nil, e
	}
	if enc.wordEmb, err = req("embeddings.word_embeddings.weight", cfg.VocabSize*H); err != nil {
		return fail(err)
	}
	if enc.posEmb, err = req("embeddings.position_embeddings.weight", cfg.MaxPositionEmbeddings*H); err != nil {
		return fail(err)
	}
	if enc.typeEmb, err = req("embeddings.token_type_embeddings.weight", 2*H); err != nil {
		return fail(err)
	}
	if enc.embLNW, err = req("embeddings.LayerNorm.weight", H); err != nil {
		return fail(err)
	}
	if enc.embLNB, err = req("embeddings.LayerNorm.bias", H); err != nil {
		return fail(err)
	}
	for l := 0; l < cfg.NumHiddenLayers; l++ {
		p := fmt.Sprintf("encoder.layer.%d.", l)
		ly := &enc.layers[l]
		if ly.qW, err = req(p+"attention.self.query.weight", H*H); err != nil {
			return fail(err)
		}
		if ly.qB, err = req(p+"attention.self.query.bias", H); err != nil {
			return fail(err)
		}
		if ly.kW, err = req(p+"attention.self.key.weight", H*H); err != nil {
			return fail(err)
		}
		if ly.kB, err = req(p+"attention.self.key.bias", H); err != nil {
			return fail(err)
		}
		if ly.vW, err = req(p+"attention.self.value.weight", H*H); err != nil {
			return fail(err)
		}
		if ly.vB, err = req(p+"attention.self.value.bias", H); err != nil {
			return fail(err)
		}
		if ly.oW, err = req(p+"attention.output.dense.weight", H*H); err != nil {
			return fail(err)
		}
		if ly.oB, err = req(p+"attention.output.dense.bias", H); err != nil {
			return fail(err)
		}
		if ly.attnLNW, err = req(p+"attention.output.LayerNorm.weight", H); err != nil {
			return fail(err)
		}
		if ly.attnLNB, err = req(p+"attention.output.LayerNorm.bias", H); err != nil {
			return fail(err)
		}
		if ly.interW, err = req(p+"intermediate.dense.weight", I*H); err != nil {
			return fail(err)
		}
		if ly.interB, err = req(p+"intermediate.dense.bias", I); err != nil {
			return fail(err)
		}
		if ly.outW, err = req(p+"output.dense.weight", H*I); err != nil {
			return fail(err)
		}
		if ly.outB, err = req(p+"output.dense.bias", H); err != nil {
			return fail(err)
		}
		if ly.outLNW, err = req(p+"output.LayerNorm.weight", H); err != nil {
			return fail(err)
		}
		if ly.outLNB, err = req(p+"output.LayerNorm.bias", H); err != nil {
			return fail(err)
		}
	}
	return enc, nil
}

// Close releases the read-only memory mapping of the weights file.
func (e *bertEncoder) Close() error {
	if e != nil && e.unmap != nil {
		fn := e.unmap
		e.unmap = nil
		e.rawBuf = nil
		return fn()
	}
	return nil
}

func loadWordPieceVocab(path string) (map[string]int, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("kb embed: open vocab: %w", err)
	}
	defer f.Close()
	vocab := make(map[string]int, 32000)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	id := 0
	for sc.Scan() {
		tok := strings.TrimRight(sc.Text(), "\r\n")
		vocab[tok] = id
		id++
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("kb embed: read vocab: %w", err)
	}
	return vocab, nil
}

type safetensorMeta struct {
	Dtype   string   `json:"dtype"`
	Shape   []int    `json:"shape"`
	Offsets [2]int64 `json:"data_offsets"`
}

func isLittleEndian() bool {
	var x uint16 = 1
	return *(*byte)(unsafe.Pointer(&x)) == 1
}

func parseSafetensorsF32(raw []byte) (map[string][]float32, error) {
	if len(raw) < 8 {
		return nil, fmt.Errorf("kb embed: safetensors file too short")
	}
	hlen := binary.LittleEndian.Uint64(raw[:8])
	if hlen > uint64(len(raw)-8) || hlen > 64<<20 {
		return nil, fmt.Errorf("kb embed: invalid safetensors header length %d", hlen)
	}
	var hdr map[string]json.RawMessage
	if err := json.Unmarshal(raw[8:8+hlen], &hdr); err != nil {
		return nil, fmt.Errorf("kb embed: parse safetensors header: %w", err)
	}
	dataStart := int64(8 + hlen)
	le := isLittleEndian()
	out := make(map[string][]float32, len(hdr))
	for name, entry := range hdr {
		if name == "__metadata__" {
			continue
		}
		var meta safetensorMeta
		if err := json.Unmarshal(entry, &meta); err != nil {
			return nil, fmt.Errorf("kb embed: safetensors entry %s: %w", name, err)
		}
		if meta.Dtype != "F32" {
			continue
		}
		start := dataStart + meta.Offsets[0]
		end := dataStart + meta.Offsets[1]
		if start < dataStart || end < start || end > int64(len(raw)) || (end-start)%4 != 0 {
			return nil, fmt.Errorf("kb embed: safetensors tensor %s out of bounds", name)
		}
		n := int((end - start) / 4)
		if n == 0 {
			out[name] = nil
			continue
		}
		if le && uintptr(unsafe.Pointer(&raw[start]))%4 == 0 {
			out[name] = unsafe.Slice((*float32)(unsafe.Pointer(&raw[start])), n)
		} else {
			buf := make([]float32, n)
			for i := 0; i < n; i++ {
				buf[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[start+int64(i*4):]))
			}
			out[name] = buf
		}
	}
	return out, nil
}

// Tokenize converts text into WordPiece IDs wrapped with [CLS]...[SEP],
// matching HuggingFace BertTokenizer uncased behavior.
func (e *bertEncoder) Tokenize(text string) []int {
	var clean strings.Builder
	clean.Grow(len(text))
	for _, r := range text {
		if r == 0 || r == 0xFFFD || isBertControl(r) {
			continue
		}
		if isBertWhitespace(r) {
			clean.WriteByte(' ')
		} else if isChineseChar(r) {
			clean.WriteByte(' ')
			clean.WriteRune(r)
			clean.WriteByte(' ')
		} else {
			clean.WriteRune(r)
		}
	}
	maxContent := e.maxSeqLen - 2
	ids := make([]int, 0, 64)
	ids = append(ids, e.clsID)
	for _, field := range strings.Fields(clean.String()) {
		lower := stripAccents(strings.ToLower(field))
		for _, tok := range splitBertPunct(lower) {
			if tok == "" {
				continue
			}
			for _, id := range e.wordPiece(tok) {
				if len(ids)-1 >= maxContent {
					break
				}
				ids = append(ids, id)
			}
			if len(ids)-1 >= maxContent {
				break
			}
		}
		if len(ids)-1 >= maxContent {
			break
		}
	}
	ids = append(ids, e.sepID)
	return ids
}

func isBertWhitespace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\r' || unicode.Is(unicode.Zs, r)
}

func isBertControl(r rune) bool {
	if r == '\t' || r == '\n' || r == '\r' {
		return false
	}
	return unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cf, r)
}

func isBertPunct(r rune) bool {
	if (r >= 33 && r <= 47) || (r >= 58 && r <= 64) || (r >= 91 && r <= 96) || (r >= 123 && r <= 126) {
		return true
	}
	return unicode.IsPunct(r)
}

func isChineseChar(r rune) bool {
	return (r >= 0x4E00 && r <= 0x9FFF) ||
		(r >= 0x3400 && r <= 0x4DBF) ||
		(r >= 0x20000 && r <= 0x2A6DF) ||
		(r >= 0x2A700 && r <= 0x2B73F) ||
		(r >= 0x2B740 && r <= 0x2B81F) ||
		(r >= 0x2B820 && r <= 0x2CEAF) ||
		(r >= 0xF900 && r <= 0xFAFF) ||
		(r >= 0x2F800 && r <= 0x2FA1F)
}

func stripAccents(s string) string {
	nfd := norm.NFD.String(s)
	var b strings.Builder
	b.Grow(len(nfd))
	for _, r := range nfd {
		if !unicode.Is(unicode.Mn, r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func splitBertPunct(s string) []string {
	var out []string
	var cur strings.Builder
	for _, r := range s {
		if isBertPunct(r) {
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
			out = append(out, string(r))
		} else {
			cur.WriteRune(r)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func (e *bertEncoder) wordPiece(tok string) []int {
	runes := []rune(tok)
	if len(runes) > 100 {
		return []int{e.unkID}
	}
	var out []int
	start := 0
	for start < len(runes) {
		end := len(runes)
		found := -1
		for start < end {
			sub := string(runes[start:end])
			if start > 0 {
				sub = "##" + sub
			}
			if id, ok := e.vocab[sub]; ok {
				found = id
				break
			}
			end--
		}
		if found < 0 {
			return []int{e.unkID}
		}
		out = append(out, found)
		start = end
	}
	return out
}

// Embed encodes texts into L2-normalized float32 vectors.
func (e *bertEncoder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, text := range texts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		out[i] = e.encodeOne(text)
	}
	return out, nil
}

func (e *bertEncoder) encodeOne(text string) []float32 {
	ids := e.Tokenize(text)
	seq := len(ids)
	H := e.hiddenSize
	I := e.interSize
	heads := e.numHeads
	headDim := H / heads
	scale := float32(1.0 / math.Sqrt(float64(headDim)))

	x := make([]float32, seq*H)
	for t, id := range ids {
		wOff := id * H
		pOff := t * H
		dst := x[pOff : pOff+H]
		for d := 0; d < H; d++ {
			dst[d] = e.wordEmb[wOff+d] + e.posEmb[pOff+d] + e.typeEmb[d]
		}
		layerNormInPlace(dst, e.embLNW, e.embLNB, e.layerEps)
	}

	q := make([]float32, seq*H)
	k := make([]float32, seq*H)
	v := make([]float32, seq*H)
	ctxBuf := make([]float32, seq*H)
	attnOut := make([]float32, seq*H)
	inter := make([]float32, seq*I)
	scores := make([]float32, seq)

	workers := runtime.GOMAXPROCS(0)
	if workers > 8 {
		workers = 8
	}

	for l := range e.layers {
		ly := &e.layers[l]
		linearBatch(q, x, ly.qW, ly.qB, seq, H, H, workers)
		linearBatch(k, x, ly.kW, ly.kB, seq, H, H, workers)
		linearBatch(v, x, ly.vW, ly.vB, seq, H, H, workers)

		for i := range ctxBuf {
			ctxBuf[i] = 0
		}
		for h := 0; h < heads; h++ {
			ho := h * headDim
			for i := 0; i < seq; i++ {
				qi := q[i*H+ho : i*H+ho+headDim]
				maxS := float32(-math.MaxFloat32)
				for j := 0; j < seq; j++ {
					s := dot32(qi, k[j*H+ho:j*H+ho+headDim]) * scale
					scores[j] = s
					if s > maxS {
						maxS = s
					}
				}
				var sum float64
				for j := 0; j < seq; j++ {
					p := float32(math.Exp(float64(scores[j] - maxS)))
					scores[j] = p
					sum += float64(p)
				}
				inv := float32(1.0 / sum)
				dst := ctxBuf[i*H+ho : i*H+ho+headDim]
				for j := 0; j < seq; j++ {
					w := scores[j] * inv
					vj := v[j*H+ho : j*H+ho+headDim]
					for d := 0; d < headDim; d++ {
						dst[d] += w * vj[d]
					}
				}
			}
		}

		linearBatch(attnOut, ctxBuf, ly.oW, ly.oB, seq, H, H, workers)
		for t := 0; t < seq; t++ {
			off := t * H
			for d := 0; d < H; d++ {
				attnOut[off+d] += x[off+d]
			}
			layerNormInPlace(attnOut[off:off+H], ly.attnLNW, ly.attnLNB, e.layerEps)
		}

		linearBatch(inter, attnOut, ly.interW, ly.interB, seq, H, I, workers)
		for i, u := range inter {
			inter[i] = gelu32(u)
		}
		linearBatch(x, inter, ly.outW, ly.outB, seq, I, H, workers)
		for t := 0; t < seq; t++ {
			off := t * H
			for d := 0; d < H; d++ {
				x[off+d] += attnOut[off+d]
			}
			layerNormInPlace(x[off:off+H], ly.outLNW, ly.outLNB, e.layerEps)
		}
	}

	// CLS pooling (position 0) + L2 normalization.
	vec := make([]float32, H)
	var normSq float64
	for d := 0; d < H; d++ {
		val := x[d]
		vec[d] = val
		normSq += float64(val) * float64(val)
	}
	if normSq > 0 {
		inv := float32(1.0 / math.Sqrt(normSq))
		for d := 0; d < H; d++ {
			vec[d] *= inv
		}
	}
	return vec
}

func linearBatch(dst, src, w, b []float32, seq, inDim, outDim, workers int) {
	runRow := func(t int) {
		in := src[t*inDim : (t+1)*inDim]
		out := dst[t*outDim : (t+1)*outDim]
		for o := 0; o < outDim; o++ {
			out[o] = b[o] + dot32(in, w[o*inDim:(o+1)*inDim])
		}
	}
	if workers <= 1 || seq*outDim < 16384 {
		for t := 0; t < seq; t++ {
			runRow(t)
		}
		return
	}
	var wg sync.WaitGroup
	if seq >= workers {
		step := (seq + workers - 1) / workers
		for wIdx := 0; wIdx < workers; wIdx++ {
			lo := wIdx * step
			if lo >= seq {
				break
			}
			hi := lo + step
			if hi > seq {
				hi = seq
			}
			wg.Add(1)
			go func(lo, hi int) {
				defer wg.Done()
				for t := lo; t < hi; t++ {
					runRow(t)
				}
			}(lo, hi)
		}
		wg.Wait()
		return
	}
	// Short sequence (e.g. single query): split along outDim.
	step := (outDim + workers - 1) / workers
	for wIdx := 0; wIdx < workers; wIdx++ {
		lo := wIdx * step
		if lo >= outDim {
			break
		}
		hi := lo + step
		if hi > outDim {
			hi = outDim
		}
		wg.Add(1)
		go func(lo, hi int) {
			defer wg.Done()
			for t := 0; t < seq; t++ {
				in := src[t*inDim : (t+1)*inDim]
				out := dst[t*outDim : (t+1)*outDim]
				for o := lo; o < hi; o++ {
					out[o] = b[o] + dot32(in, w[o*inDim:(o+1)*inDim])
				}
			}
		}(lo, hi)
	}
	wg.Wait()
}

func dot32(a, b []float32) float32 {
	var s0, s1, s2, s3 float32
	n := len(a)
	i := 0
	for ; i+3 < n; i += 4 {
		s0 += a[i] * b[i]
		s1 += a[i+1] * b[i+1]
		s2 += a[i+2] * b[i+2]
		s3 += a[i+3] * b[i+3]
	}
	sum := (s0 + s1) + (s2 + s3)
	for ; i < n; i++ {
		sum += a[i] * b[i]
	}
	return sum
}

func layerNormInPlace(x, w, b []float32, eps float64) {
	var mean float64
	for _, v := range x {
		mean += float64(v)
	}
	mean /= float64(len(x))
	var variance float64
	for _, v := range x {
		d := float64(v) - mean
		variance += d * d
	}
	variance /= float64(len(x))
	inv := 1.0 / math.Sqrt(variance+eps)
	for i, v := range x {
		x[i] = float32((float64(v)-mean)*inv)*w[i] + b[i]
	}
}

func gelu32(x float32) float32 {
	xf := float64(x)
	return float32(0.5 * xf * (1.0 + math.Erf(xf/math.Sqrt2)))
}
