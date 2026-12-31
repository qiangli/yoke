// Package secrets includes best-effort output masking for values registered
// with Redactor. Value masking stops accidental direct emission; it is not a
// secrecy guarantee. Transforming a value (for example with base64, reversal,
// or separately printed pieces) defeats exact-value masking. GitHub Actions
// uses the same general scheme and documents comparable evasions.
package secrets

import (
	"bytes"
	"errors"
	"io"
	"math"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	// MinRedactedValueLen is the shortest value Redactor accepts. Shorter
	// strings occur too often in ordinary output to mask safely.
	MinRedactedValueLen = 8

	maxShapeMatchLen = 256
)

var (
	// ErrSecretTooShort is returned when a value is too short to redact safely.
	// Its text deliberately does not contain the rejected value.
	ErrSecretTooShort = errors.New("secret value is shorter than the redaction minimum")

	errInvalidSecretName = errors.New("secret name is empty or contains unsupported characters")
	errInvalidShapeMode  = errors.New("invalid credential shape mode")
	errRedactorClosed    = errors.New("redacting writer is closed")
)

// ShapeMode controls what Redactor does with credential-shaped text that was
// not registered as a known value.
type ShapeMode uint8

const (
	// ShapeReportOnly is the default. Matches are reported to the configured
	// ShapeReporter but output is not changed, because shape matching can have
	// false positives.
	ShapeReportOnly ShapeMode = iota
	// ShapeMask replaces credential-shaped text as well as registered values.
	ShapeMask
)

// ShapeMatch describes a credential-shaped substring without retaining or
// exposing the substring itself.
type ShapeMatch struct {
	Kind         string
	Offset       int
	Length       int
	contextStart int
	contextual   bool
	block        bool // key material, which may go on past the text at hand
}

// Redactor masks registered secret values in byte streams. Register all known
// values before creating a Writer; each Writer uses an immutable snapshot of
// the registry and shape settings from the time it is created.
type Redactor struct {
	mu       sync.RWMutex
	secrets  []registeredSecret
	matcher  *valueMatcher
	shape    ShapeMode
	local    bool
	reporter func(ShapeMatch)
	host     *Redactor
}

type registeredSecret struct {
	value       []byte
	replacement []byte
}

// NewRedactor returns an empty Redactor. Credential-shape detection defaults
// to report-only; install a reporter with SetShapeReporter to receive warnings.
func NewRedactor() *Redactor {
	return &Redactor{shape: ShapeReportOnly}
}

// Register adds a named secret value. Values shorter than
// MinRedactedValueLen are refused to avoid corrupting ordinary output.
// Returned errors never include value.
func (r *Redactor) Register(name, value string) error {
	if utf8.RuneCountInString(value) < MinRedactedValueLen {
		return ErrSecretTooShort
	}
	if !validSecretName(name) {
		return errInvalidSecretName
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	for _, secret := range r.secrets {
		if bytes.Equal(secret.value, []byte(value)) {
			return nil
		}
	}
	r.secrets = append(r.secrets, registeredSecret{
		value:       []byte(value),
		replacement: []byte("[redacted:" + name + "]"),
	})
	r.matcher = newValueMatcher(r.secrets)
	return nil
}

// SetShapeMode selects report-only or masking behavior for credential-shaped
// text which was not registered as a known value.
func (r *Redactor) SetShapeMode(mode ShapeMode) error {
	if mode != ShapeReportOnly && mode != ShapeMask {
		return errInvalidShapeMode
	}
	r.mu.Lock()
	r.shape = mode
	r.mu.Unlock()
	return nil
}

// SetLocal says that the masked text stays at the machine: shell output, a
// log, a note. Key material that stands without a header (two or more lines
// in a row of base64, named key-or-encoded-block) is then left as it is,
// because the body of a certificate and a picture or archive written out in
// base64 have the same form, and a reader at the machine wants to see them.
// A Redactor that is not told is the strict one: its text may go to somebody
// away from the machine, and such lines are masked. A private key under its
// header is masked either way.
func (r *Redactor) SetLocal(on bool) {
	r.mu.Lock()
	r.local = on
	r.mu.Unlock()
}

// SetShapeReporter installs a callback for credential-shape warnings. A
// ShapeMatch contains only a kind and byte location, never the matched text.
// Passing nil disables callbacks while leaving shape detection report-only.
func (r *Redactor) SetShapeReporter(reporter func(ShapeMatch)) {
	r.mu.Lock()
	r.reporter = reporter
	r.mu.Unlock()
}

// Redact returns a copy of b with registered values masked. Credential-shaped
// text is reported but, by default, is not changed.
func (r *Redactor) Redact(b []byte) []byte {
	cfg := r.snapshot()
	out, _, findings, _ := cfg.transformPrefix(b, len(b), false, true)
	cfg.report(findings)
	return out
}

// Writer returns a streaming redactor. It retains enough unprocessed input to
// recognize a secret split across Write calls and flushes that tail on Close.
// Closing it does not close the underlying writer.
func (r *Redactor) Writer(w io.Writer) io.WriteCloser {
	return &redactingWriter{dst: w, cfg: r.snapshot()}
}

// DetectCredentialShapes finds common credential shapes without returning the
// matching text. Shape detection is intentionally a warning signal: callers
// should expect false positives and should not silently alter output from this
// function alone. It reads by the strict rule, as a Redactor does that was
// not told where its text goes; see SetLocal.
func DetectCredentialShapes(b []byte) []ShapeMatch {
	return detectCredentialShapes(b, true)
}

// DetectLocalCredentialShapes is DetectCredentialShapes for text that stays
// at the machine: key material without a header is not looked for.
func DetectLocalCredentialShapes(b []byte) []ShapeMatch {
	return detectCredentialShapes(b, false)
}

func validSecretName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !asciiAlphaNum(c) && c != '_' && c != '-' && c != '.' {
			return false
		}
	}
	return true
}

type redactorConfig struct {
	matcher  *valueMatcher
	shape    ShapeMode
	blocks   bool
	reporter func(ShapeMatch)
	tailLen  int
}

// LiveWriter includes credentials registered after its creation. Register a
// credential before emitting any of its bytes; Close flushes the held tail.
func (r *Redactor) LiveWriter(w io.Writer) io.WriteCloser {
	return &redactingWriter{dst: w, cfg: r.snapshot(), live: r}
}

func (r *Redactor) snapshot() redactorConfig {
	r.mu.RLock()
	defer r.mu.RUnlock()

	matcher := r.matcher
	if r.host != nil {
		r.host.mu.RLock()
		values := append([]registeredSecret(nil), r.host.secrets...)
		r.host.mu.RUnlock()
		values = append(values, r.secrets...)
		matcher = newValueMatcher(values)
	}
	maxLen := 0
	if matcher != nil {
		maxLen = matcher.maxLen
	}
	if (r.shape == ShapeMask || r.reporter != nil) && maxShapeMatchLen > maxLen {
		maxLen = maxShapeMatchLen
	}
	tailLen := 0
	if maxLen > 0 {
		tailLen = maxLen - 1
	}
	return redactorConfig{
		matcher:  matcher,
		shape:    r.shape,
		blocks:   !r.local,
		reporter: r.reporter,
		tailLen:  tailLen,
	}
}

type redactingWriter struct {
	mu      sync.Mutex
	dst     io.Writer
	live    *Redactor
	cfg     redactorConfig
	pending []byte
	closed  bool
	err     error
	offset  int
	idle    *time.Timer
	// inKey: the output so far ends inside a masked key, whose remaining
	// lines arrive with a later write.
	inKey bool
	// inToken: the output so far ends inside a masked one-line value that
	// goes on with the next write; it names the bytes such a value is made of.
	inToken func(byte) bool
}

// openToken tells how a masked value goes on that reaches the end of the text
// at hand, or an escape cut there; nil when there is none.
func (cfg redactorConfig) openToken(findings []ShapeMatch, consumed int, b []byte) func(byte) bool {
	if cfg.shape != ShapeMask || !cutEscape(b[consumed:]) {
		return nil
	}
	for _, m := range findings {
		if m.block || len(b)-m.Offset < maxShapeMatchLen || m.Offset+m.Length != consumed {
			continue
		}
		if m.contextual {
			return contextualValueByte
		}
		return credentialTokenByte
	}
	return nil
}

// cutEscape reports the start of a percent escape, or nothing at all.
func cutEscape(b []byte) bool {
	return len(b) == 0 || b[0] == '%' && (len(b) == 1 || len(b) == 2 && hexDigits(b[1:]))
}

// valueEnd returns where a value made of the given bytes ends. A percent
// escape of such a byte belongs to it.
func valueEnd(b []byte, start int, member func(byte) bool) int {
	end := start
	for end < len(b) {
		if member(b[end]) {
			end++
			continue
		}
		if b[end] != '%' || end+3 > len(b) || !hexDigits(b[end+1:end+3]) {
			break
		}
		c, err := strconv.ParseUint(string(b[end+1:end+3]), 16, 8)
		if err != nil || c != '%' && !member(byte(c)) { // %25: escaped twice
			break
		}
		end += 3
	}
	return end
}

// liveIdleFlush is how long a LiveWriter holds a tail with no further output
// before emitting it. A tail is held only so a secret split across writes can
// still be masked; a child that printed a short line and went quiet must not
// have that line withheld indefinitely.
const liveIdleFlush = 50 * time.Millisecond

func (w *redactingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.closed {
		return 0, errRedactorClosed
	}
	if w.err != nil {
		return 0, w.err
	}
	if len(p) == 0 {
		return 0, nil
	}

	if w.live != nil {
		w.cfg = w.live.snapshot()
	}
	combined := make([]byte, 0, len(w.pending)+len(p))
	combined = append(combined, w.pending...)
	combined = append(combined, p...)
	if w.inToken != nil {
		n := valueEnd(combined, 0, w.inToken)
		w.offset += n
		combined = combined[n:]
		if cutEscape(combined) {
			w.pending = append(w.pending[:0], combined...)
			return len(p), nil
		}
		w.inToken = nil
	}
	boundary := len(combined) - w.cfg.tailLen
	if boundary < 0 {
		boundary = 0
	}

	out, consumed, findings, inKey := w.cfg.transformPrefix(combined, boundary, w.inKey, false)
	w.inKey = inKey
	if err := writeAll(w.dst, out); err != nil {
		w.err = err
		return 0, err
	}
	w.report(findings)
	w.inToken = w.cfg.openToken(findings, consumed, combined)
	w.pending = append(w.pending[:0], combined[consumed:]...)
	w.offset += consumed
	if w.live != nil && len(w.pending) > 0 {
		if w.idle == nil {
			w.idle = time.AfterFunc(liveIdleFlush, w.flushIdle)
		} else {
			w.idle.Reset(liveIdleFlush)
		}
	}
	return len(p), nil
}

// flushIdle emits the held tail after a quiet period.
func (w *redactingWriter) flushIdle() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || w.err != nil || len(w.pending) == 0 {
		return
	}
	w.cfg = w.live.snapshot()
	out, consumed, findings, inKey := w.cfg.transformPrefix(w.pending, len(w.pending), w.inKey, false)
	w.inKey = inKey
	if err := writeAll(w.dst, out); err != nil {
		w.err = err
		return
	}
	w.report(findings)
	w.pending = w.pending[:0]
	w.offset += consumed
}

func (w *redactingWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.closed {
		return w.err
	}
	w.closed = true
	if w.idle != nil {
		w.idle.Stop()
	}
	if w.err != nil {
		return w.err
	}

	if w.live != nil {
		w.cfg = w.live.snapshot()
	}
	out, _, findings, _ := w.cfg.transformPrefix(w.pending, len(w.pending), w.inKey, true)
	if err := writeAll(w.dst, out); err != nil {
		w.err = err
		return err
	}
	w.report(findings)
	w.pending = nil
	return nil
}

func (w *redactingWriter) report(findings []ShapeMatch) {
	if w.cfg.reporter == nil {
		return
	}
	for _, finding := range findings {
		finding.Offset += w.offset
		w.cfg.reporter(finding)
	}
}

func writeAll(w io.Writer, p []byte) error {
	for len(p) > 0 {
		n, err := w.Write(p)
		if n > 0 {
			p = p[n:]
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}

type matchCandidate struct {
	end         int
	replacement []byte
	exact       bool
}

func (cfg redactorConfig) transformPrefix(b []byte, boundary int, inKey, final bool) ([]byte, int, []ShapeMatch, bool) {
	if boundary < 0 {
		boundary = 0
	}
	if boundary > len(b) {
		boundary = len(b)
	}

	// Matches are normally sparse. A dense []matchCandidate costs roughly
	// 40 bytes for every input byte even when the chunk contains no secret,
	// turning a 1 MiB capture write into a ~40 MiB allocation. Keep only match
	// starts instead; the output buffer is then the only input-sized allocation
	// on the common path.
	best := make(map[int]matchCandidate)
	if cfg.matcher != nil {
		cfg.matcher.addCandidates(b, best)
	}
	// Control text does not hide a value: what is found in a plain form of
	// the text is masked in the text itself.
	all := readings(b)
	plain, cuts := all[0].plain, all[0].cuts
	var shapes []ShapeMatch
	for i, r := range all {
		if cfg.matcher != nil && (i > 0 || len(r.cuts) > 0) {
			seen := make(map[int]matchCandidate)
			cfg.matcher.addCandidates(r.plain, seen)
			for start, candidate := range seen {
				start, candidate.end = wholeLineUnlessPlaced(b, r, start, candidate.end)
				setCandidate(best, start, candidate)
			}
		}
		if cfg.shape == ShapeMask || cfg.reporter != nil {
			shapes = addShapes(shapes, r.shapes(b, cfg.blocks))
		}
	}
	// blockEnd holds where key material ends; a writer reads it to know that
	// its output stopped inside a key.
	blockEnd := map[int]bool{}
	held := -1
	if cfg.shape == ShapeMask {
		if inKey {
			end, wait := keyContinuation(plain, final)
			if end > 0 {
				_, end = seenThrough(cuts, 0, end)
			}
			if wait {
				held = end // the rest waits for its line
			}
			if end > 0 {
				setCandidate(best, 0, matchCandidate{end: end, replacement: []byte{}, exact: true})
			}
		}
		for _, finding := range shapes {
			if finding.block {
				blockEnd[finding.Offset+finding.Length] = true
			}
		}
		for _, finding := range shapes {
			// Keep the identifying key/header with a value held for the next write.
			if finding.contextual && finding.Offset >= boundary && finding.contextStart < boundary {
				boundary = finding.contextStart
			}
		}
		for _, finding := range shapes {
			candidate := matchCandidate{
				end:         finding.Offset + finding.Length,
				replacement: []byte("[redacted:" + finding.Kind + "]"),
			}
			setCandidate(best, finding.Offset, candidate)
		}
	}

	out := make([]byte, 0, boundary)
	pos := 0
	if held >= 0 && boundary > held {
		boundary = held
	}
	if held == 0 {
		return out, 0, nil, true
	}
	stillInKey := inKey && boundary == 0
	// Matches are few and the text is long: walk the match starts in order
	// and copy the text between them whole.
	starts := make([]int, 0, len(best))
	for start := range best {
		starts = append(starts, start)
	}
	slices.Sort(starts)
	for next := 0; pos < boundary; {
		for next < len(starts) && starts[next] < pos {
			next++
		}
		if next == len(starts) || starts[next] >= boundary {
			out = append(out, b[pos:boundary]...)
			pos = boundary
			stillInKey = false
			break
		}
		if starts[next] > pos {
			out = append(out, b[pos:starts[next]]...)
			pos = starts[next]
		}
		candidate := best[pos]
		if candidate.end <= pos {
			next++
			continue
		}
		// MERGE OVERLAPPING MATCHES. Taking this match and jumping straight to
		// its end leaks the TAIL of any registered value that starts inside it
		// and reaches further: with secrets "AAAAbbbb…" at 0 and "bbbb…CCCC" at
		// 4, consuming 0..15 emits "CCCC" — real secret material — in plaintext.
		// So extend the redacted span across every match that begins within it.
		// `end` grows as we scan, and the loop condition re-reads it, so a chain
		// of overlaps collapses into one span.
		end := candidate.end
		for next++; next < len(starts) && starts[next] < end; next++ {
			if e := best[starts[next]].end; e > end {
				end = e
			}
		}
		// One placeholder names the value that STARTS the span. A merged span can
		// involve several secrets; naming the first keeps the output stable, and
		// an operator who sees it should treat every overlapping value as exposed.
		out = append(out, candidate.replacement...)
		pos = end
		stillInKey = pos == held || pos == len(b) && blockEnd[pos]
		if !final && !stillInKey && blockEnd[pos] && pos >= boundary {
			// The key ends where the text at hand ends, but for a line end
			// or the marks of a next line: that line may be more of it.
			rest := b[pos:]
			if firstControl(rest) >= 0 {
				rest, _ = stripControl(rest)
			}
			_, stillInKey = keyContinuation(rest, false)
		}
	}

	reported := shapes[:0]
	for _, finding := range shapes {
		if finding.Offset < pos {
			reported = append(reported, finding)
		}
	}
	return out, pos, reported, stillInKey
}

func (cfg redactorConfig) report(findings []ShapeMatch) {
	if cfg.reporter == nil {
		return
	}
	for _, finding := range findings {
		cfg.reporter(finding)
	}
}

func setCandidate(best map[int]matchCandidate, start int, candidate matchCandidate) {
	if start < 0 {
		return
	}
	current := best[start]
	if current.end == 0 ||
		(candidate.exact && !current.exact) ||
		(candidate.exact == current.exact && candidate.end > current.end) {
		best[start] = candidate
	}
}

type valueMatcher struct {
	nodes  []matcherNode
	values []registeredSecret
	maxLen int
}

type matcherNode struct {
	next map[byte]int
	fail int
	out  []int
}

func newValueMatcher(values []registeredSecret) *valueMatcher {
	m := &valueMatcher{
		nodes:  []matcherNode{{next: make(map[byte]int)}},
		values: append([]registeredSecret(nil), values...),
	}
	for index, secret := range m.values {
		state := 0
		for _, c := range secret.value {
			next, ok := m.nodes[state].next[c]
			if !ok {
				next = len(m.nodes)
				m.nodes[state].next[c] = next
				m.nodes = append(m.nodes, matcherNode{next: make(map[byte]int)})
			}
			state = next
		}
		m.nodes[state].out = append(m.nodes[state].out, index)
		if len(secret.value) > m.maxLen {
			m.maxLen = len(secret.value)
		}
	}

	queue := make([]int, 0, len(m.nodes))
	for _, child := range m.nodes[0].next {
		queue = append(queue, child)
	}
	for head := 0; head < len(queue); head++ {
		state := queue[head]
		for c, child := range m.nodes[state].next {
			queue = append(queue, child)
			failure := m.nodes[state].fail
			for failure != 0 {
				if _, ok := m.nodes[failure].next[c]; ok {
					break
				}
				failure = m.nodes[failure].fail
			}
			if next, ok := m.nodes[failure].next[c]; ok && next != child {
				m.nodes[child].fail = next
			}
			failedOutputs := m.nodes[m.nodes[child].fail].out
			m.nodes[child].out = append(m.nodes[child].out, failedOutputs...)
		}
	}
	return m
}

func (m *valueMatcher) addCandidates(b []byte, best map[int]matchCandidate) {
	state := 0
	for offset, c := range b {
		for state != 0 {
			if _, ok := m.nodes[state].next[c]; ok {
				break
			}
			state = m.nodes[state].fail
		}
		if next, ok := m.nodes[state].next[c]; ok {
			state = next
		}
		for _, index := range m.nodes[state].out {
			secret := m.values[index]
			start := offset + 1 - len(secret.value)
			setCandidate(best, start, matchCandidate{
				end:         offset + 1,
				replacement: secret.replacement,
				exact:       true,
			})
		}
	}
}

func detectCredentialShapes(b []byte, blocks bool) []ShapeMatch {
	var shapes []ShapeMatch
	for _, r := range readings(b) {
		shapes = addShapes(shapes, r.shapes(b, blocks))
	}
	return shapes
}

// shapes returns the shapes of the plain form, placed in the text.
func (r reading) shapes(text []byte, blocks bool) []ShapeMatch {
	shapes := plainCredentialShapes(r.plain, blocks)
	if len(r.cuts) == 0 && r.from == nil {
		return shapes
	}
	for i, m := range shapes {
		start, end := wholeLineUnlessPlaced(text, r, m.Offset, m.Offset+m.Length)
		shapes[i].Offset, shapes[i].Length = start, end-start
		if shapes[i].contextStart, _ = r.place(m.contextStart, m.contextStart); shapes[i].contextStart > start {
			shapes[i].contextStart = start
		}
	}
	return shapes
}

// wholeLineUnlessPlaced places a span of a plain form in the text. A span
// that does not come out as a span of the text is not guessed at: the
// lines it would lie in are taken whole.
func wholeLineUnlessPlaced(text []byte, r reading, start, end int) (int, int) {
	from, to := r.place(start, end)
	if 0 <= from && from < to && to <= len(text) {
		return from, to
	}
	from, to = max(0, min(from, to, len(text))), min(len(text), max(from, to, 0))
	if i := bytes.LastIndexByte(text[:from], '\n'); i >= 0 {
		from = i + 1
	} else {
		from = 0
	}
	if i := bytes.IndexByte(text[to:], '\n'); i >= 0 {
		to += i
	} else {
		to = len(text)
	}
	return from, to
}

// addShapes adds what another reading found, without what is known already.
func addShapes(shapes, more []ShapeMatch) []ShapeMatch {
	if len(shapes) == 0 || len(more) == 0 {
		return append(shapes, more...)
	}
	known := make(map[[2]int]bool, len(shapes))
	for _, m := range shapes {
		known[[2]int{m.Offset, m.Length}] = true
	}
	for _, m := range more {
		if !known[[2]int{m.Offset, m.Length}] {
			shapes = append(shapes, m)
		}
	}
	return shapes
}

// plainCredentialShapes reads text that holds no control text. With blocks
// it also takes key material that stands without a header.
func plainCredentialShapes(b []byte, blocks bool) []ShapeMatch {
	var matches []ShapeMatch
	for i := 0; i < len(b); {
		var kind string
		var end int
		switch {
		// In desk- and task- identifiers the prefix is part of a word.
		case bytes.HasPrefix(b[i:], []byte("sk-")) && skBoundary(b[:i]):
			end = valueEnd(b, i+3, credentialTokenByte)
			if end-(i+3) >= 16 && !skInName(b, i, end) {
				kind = "openai-key"
			}
		case bytes.HasPrefix(b[i:], []byte("ghp_")):
			end = valueEnd(b, i+4, credentialTokenByte)
			if end-(i+4) >= 36 {
				kind = "github-token"
			}
		case bytes.HasPrefix(b[i:], []byte("AKIA")):
			end = i + 20
			if end <= len(b) && allAWSKeyChars(b[i+4:end]) {
				kind = "aws-access-key"
			}
		case bytes.HasPrefix(b[i:], []byte("-----BEGIN ")):
			end = privateKeyHeaderEnd(b, i)
			if end > i {
				kind = "private-key"
				end = keyBodyEnd(b, end)
			}
		}
		if kind == "" {
			i++
			continue
		}
		matches = append(matches, ShapeMatch{Kind: kind, Offset: i, Length: end - i, block: kind == "private-key"})
		i = end
	}
	known := len(matches)
	var headerless []ShapeMatch
	if blocks {
		headerless = keyBlockShapes(b)
	}
	for _, block := range headerless {
		inside := false
		for _, m := range matches[:known] {
			if inside = m.block && block.Offset >= m.Offset && block.Offset < m.Offset+m.Length; inside {
				break
			}
		}
		if !inside {
			matches = append(matches, block)
		}
	}
	// A value named in the text gives way to a shape found without its
	// name, and to a named value before it. Named values come in the order
	// of the text, so the end of the furthest one says the second.
	shaped, namedEnd := matches, 0
	for _, contextual := range contextualCredentialShapes(b) {
		overlap := contextual.Offset < namedEnd
		for _, known := range shaped {
			if contextual.Offset < known.Offset+known.Length && known.Offset < contextual.Offset+contextual.Length {
				overlap = true
				break
			}
		}
		if !overlap {
			matches = append(matches, contextual)
			namedEnd = max(namedEnd, contextual.Offset+contextual.Length)
		}
	}
	return matches
}

func privateKeyHeaderEnd(b []byte, start int) int {
	const prefix = "-----BEGIN "
	const suffix = "PRIVATE KEY-----"

	labelStart := start + len(prefix)
	limit := start + maxShapeMatchLen
	if limit > len(b) {
		limit = len(b)
	}
	for i := labelStart; i+len(suffix) <= limit; i++ {
		if b[i] == '\n' || b[i] == '\r' {
			return 0
		}
		if bytes.HasPrefix(b[i:limit], []byte(suffix)) {
			label := b[labelStart:i]
			if len(label) > 0 && label[len(label)-1] != ' ' {
				return 0
			}
			if !validPrivateKeyLabel(label) {
				return 0
			}
			return i + len(suffix)
		}
	}
	return 0
}

func validPrivateKeyLabel(label []byte) bool {
	for _, c := range label {
		if (c < 'A' || c > 'Z') && c != ' ' {
			return false
		}
	}
	return true
}

func allAWSKeyChars(b []byte) bool {
	for _, c := range b {
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

func credentialTokenByte(c byte) bool {
	return asciiAlphaNum(c) || c == '_' || c == '-'
}

// The last letter or digit of a JSON or URL escape belongs to the
// escape, even when the surrounding text is a single encoded line.
func skBoundary(before []byte) bool {
	n := len(before)
	if n == 0 || !asciiAlphaNum(before[n-1]) {
		return true
	}
	if n >= 2 && before[n-2] == '\\' && bytes.IndexByte([]byte("bfnrt"), before[n-1]) >= 0 {
		return true
	}
	return n >= 3 && before[n-3] == '%' && hexDigits(before[n-2:]) ||
		n >= 6 && before[n-6] == '\\' && before[n-5] == 'u' && hexDigits(before[n-4:])
}

// skInName reports "sk-" at b[i:end] that is part of a name and no key: after
// a word and a dash (team-sk-0123…), or as the name of a file made of
// short words and dates (docs/sk-2026-12-30-notes.md). A key has capital
// letters or one long run; text that has neither of the two forms of a
// name stays a key.
func skInName(b []byte, i, end int) bool {
	value := b[i+3 : end]
	for _, c := range value {
		if c >= 'A' && c <= 'Z' {
			return false
		}
	}
	if i >= 3 && b[i-1] == '-' && lowerLetter(b[i-2]) && lowerLetter(b[i-3]) {
		return true
	}
	if i < 2 || b[i-1] != '/' || !asciiAlphaNum(b[i-2]) {
		return false
	}
	parts := bytes.Split(value, []byte("-"))
	for _, part := range parts {
		if len(part) == 0 || len(part) > 10 {
			return false
		}
	}
	return len(parts) >= 2
}

func lowerLetter(c byte) bool { return c >= 'a' && c <= 'z' }

// A name may say what its value is, after the word that makes it a name of
// credentialContext: a label or a version (token_name, secret_commit,
// client_secret_rev), a place (secret_file, token_path, secret_dir), or a
// hash. The first part is the word itself when it stands right before.
var valueKindName = regexp.MustCompile(`(?i)(token|secret|password|key|credential)?s?[_.-](name|commit|rev|hash|file|path|dir)["']?[ \t]*[:=][ \t]*(?:[>|][+-]?)?["']?[ \t\r]*$`)

// pathValue reports a value that is a path: from the root with another
// slash in it, or from here, above or home (./ ../ ~/), and with none of
// the signs that encoded bytes have and a path has not.
func pathValue(value []byte) bool {
	if bytes.IndexAny(value, "+=") >= 0 {
		return false
	}
	for _, from := range []string{"./", "../", "~/"} {
		if bytes.HasPrefix(value, []byte(from)) {
			return true
		}
	}
	return len(value) > 1 && value[0] == '/' && bytes.IndexByte(value[1:], '/') >= 0
}

// namedCredential reports whether a value, named by the text before it, is
// to be taken for a credential. The name already says secret; the value is
// left readable only where the end of the name says it is something else:
// a label or a version, or a place when the value is a path. A hash is
// something else when it is the hash of a file or of content, not the hash
// of the secret itself (password_hash, token_hash); and a value that looks
// like a path under a name that does not say place is encoded bytes.
func namedCredential(name, value []byte) bool {
	if !credentialEntropy(value) {
		return false
	}
	kind := valueKindName.FindSubmatch(name)
	if kind == nil {
		return true
	}
	switch c := kind[2][0] | 0x20; c {
	case 'f', 'p', 'd':
		return !pathValue(value)
	case 'h':
		return len(kind[1]) > 0
	}
	return false
}

func hexDigits(b []byte) bool {
	for _, c := range b {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

func asciiAlphaNum(c byte) bool {
	return (c >= 'a' && c <= 'z') ||
		(c >= 'A' && c <= 'Z') ||
		(c >= '0' && c <= '9')
}

// Credential context avoids masking ordinary identifiers or hashes in prose.
// A name may go on after "secret" (aws_secret_access_key, client_secret_v2)
// when a separator or "key" follows; a word such as secretary is no name.
// After the other words it may go on only to say what the value is of the
// secret (password_hash, token_file); namedCredential then decides.
var credentialContext = regexp.MustCompile(`(?i)(?:\bbearer[ \t]+|[a-z0-9_.-]*(?:secret(?:[_.-][a-z0-9_.-]*|(?:access)?key)?|(?:token|password|api[_-]?key|credential)(?:s?[_.-](?:hash|file|path|dir))?)["']?[ \t]*[:=][ \t]*["']?)((?:[a-z0-9_~+/=.-]|%(?:2[5bdef]|3[0-9d]|[46][1-9a-f]|[57][0-9a]|5f|7e)){16,})`)

// credentialName is the name of credentialContext at the end of its line,
// with the mark of a folded or a literal block when there is one.
var credentialName = regexp.MustCompile(`(?i)(?:\bbearer|[a-z0-9_.-]*(?:secret(?:[_.-][a-z0-9_.-]*|(?:access)?key)?|(?:token|password|api[_-]?key|credential)(?:s?[_.-](?:hash|file|path|dir))?)["']?[ \t]*[:=][ \t]*(?:[>|][+-]?)?)[ \t\r]*$`)

// nameEnd reports a line that ends as credentialName ends: in a separator,
// the mark of a block, or the word bearer.
func nameEnd(line []byte) bool {
	line = bytes.TrimRight(line, " \t\r\n\"'")
	if len(line) == 0 {
		return false
	}
	return bytes.IndexByte([]byte(":=>|+-"), line[len(line)-1]) >= 0 || len(line) >= 6 && bytes.EqualFold(line[len(line)-6:], []byte("bearer"))
}

// valueLine reads an indented line that holds one value of credentialContext
// and nothing else but a comma or a comment, quoted or not. It returns the value, or an empty span.
func valueLine(b []byte, pos int) (start, end int) {
	if pos >= len(b) {
		return 0, 0
	}
	start = pos
	for start < len(b) && (b[start] == ' ' || b[start] == '\t') {
		start++
	}
	if start == pos {
		return 0, 0
	}
	if start < len(b) && (b[start] == '"' || b[start] == '\'') {
		start++
	}
	end = valueEnd(b, start, contextualValueByte)
	rest := end
	if rest < len(b) && (b[rest] == '"' || b[rest] == '\'') {
		rest++
	}
	if rest < len(b) && b[rest] == ',' { // the next member of a JSON object follows
		rest++
	}
	for rest < len(b) && (b[rest] == ' ' || b[rest] == '\t' || b[rest] == '\r') {
		rest++
	}
	if rest < len(b) && b[rest] == '#' && (b[rest-1] == ' ' || b[rest-1] == '\t') { // a comment
		if i := bytes.IndexByte(b[rest:], '\n'); i >= 0 {
			rest += i
		} else {
			rest = len(b)
		}
	}
	if end-start < 16 || rest < len(b) && b[rest] != '\n' {
		return 0, 0
	}
	return start, end
}

// contextualValueByte is a byte of the value in credentialContext.
func contextualValueByte(c byte) bool {
	return credentialTokenByte(c) || bytes.IndexByte([]byte("~+/=."), c) >= 0
}

func contextualCredentialShapes(b []byte) []ShapeMatch {
	var found []ShapeMatch
	// The expression is slow on long text and a match lies in one line: only
	// a line that holds one of its words is given to it.
	for line := 0; line < len(b); {
		end := len(b)
		if i := bytes.IndexByte(b[line:], '\n'); i >= 0 {
			end = line + i
		}
		if credentialWord(b[line:end]) {
			for _, match := range credentialContext.FindAllSubmatchIndex(b[line:end], -1) {
				start, end := line+match[2], line+match[3]
				if namedCredential(b[line+match[0]:start], b[start:end]) {
					found = append(found, ShapeMatch{Kind: "credential", Offset: start, Length: end - start, contextStart: line + match[0], contextual: true})
				}
			}
			// The name at the end of its line, the value alone on the next.
			// The expression is asked last: few lines get that far.
			if start, stop := valueLine(b, end+1); stop > start && nameEnd(b[line:end]) && namedCredential(b[line:end], b[start:stop]) {
				if name := credentialName.FindIndex(b[line:end]); name != nil {
					found = append(found, ShapeMatch{Kind: "credential", Offset: start, Length: stop - start, contextStart: line + name[0], contextual: true})
				}
			}
		}
		line = end + 1
	}
	return found
}

// credentialWord reports a line that holds a word credentialContext needs,
// in either case of letters.
func credentialWord(line []byte) bool {
	for i, c := range line {
		var word string
		switch c | 0x20 {
		case 'b':
			word = "bearer"
		case 't':
			word = "token"
		case 's':
			word = "secret"
		case 'p':
			word = "password"
		case 'k':
			word = "key"
		case 'c':
			word = "credential"
		default:
			continue
		}
		if len(line)-i >= len(word) && bytes.EqualFold(line[i:i+len(word)], []byte(word)) {
			return true
		}
	}
	return false
}

func credentialEntropy(value []byte) bool {
	var counts [256]int
	for _, c := range value {
		counts[c]++
	}
	entropy := 0.0
	for _, n := range counts {
		if n > 0 {
			p := float64(n) / float64(len(value))
			entropy -= p * math.Log2(p)
		}
	}
	classes := 0
	lower, upper, digit := false, false, false
	for _, c := range value {
		lower = lower || c >= 'a' && c <= 'z'
		upper = upper || c >= 'A' && c <= 'Z'
		digit = digit || c >= '0' && c <= '9'
	}
	for _, present := range []bool{lower, upper, digit} {
		if present {
			classes++
		}
	}
	return entropy >= 3 && (classes >= 2 || digit || entropy >= 4.5)
}
