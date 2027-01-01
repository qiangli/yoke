package agentpty

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strings"
)

// ErrEnterUnverified refuses a system Enter when positive composer evidence,
// form/question safety, typing hold, or screen stability is not satisfied.
var ErrEnterUnverified = errors.New("composer does not hold the verified unsent delivery")

// LooksLikeQuestionForm reports whether the bottom of the screen shows an open
// menu or selection form where pressing Enter could choose an option.
func LooksLikeQuestionForm(tail string) bool {
	return looksLikeQuestionForm(tail)
}

var (
	composerPromptLine = regexp.MustCompile(`^([❯›>])(?:\s*(.*))?$`)
	composerFooterLine = regexp.MustCompile(`(?i)(?:\?\s+for\s+shortcuts|tab\s+to\s+queue\s+message|←\s+for\s+agents|shift\+tab\s+to|bypass\s+permissions|context\s+left|\bctrl\+[a-z]\s+to\b)`)
	activeTurnLine     = regexp.MustCompile(`(?i)\besc\s+to\s+(?:interrupt|cancel)\b`)
	turnDoneFooterLine = regexp.MustCompile(`(?i)^[[:space:]─✻]*(?:worked|churned|cooked|baked|brewed|simmered)\s+for\s+[0-9]+(?:\.[0-9]+)?[hms]\b`)
)

func isComposerFooter(row string) bool {
	low := strings.ToLower(strings.TrimSpace(row))
	return isComposerReadyRow(low) && !composerPromptLine.MatchString(strings.TrimSpace(row)) ||
		composerFooterLine.MatchString(low)
}

// ComposerInputText inspects a rendered bottom screen and extracts the text
// currently sitting in the bottom composer input line, if a composer is visible.
// It returns ("", true) for an empty or placeholder composer prompt, and
// ("", false) when no composer is at the bottom or when any gate, wait prompt,
// menu form, or active-turn banner stands below it.
func ComposerInputText(screen string) (text string, hasComposer bool) {
	if VisibleDialogGate(screen).Kind != GateNone || looksLikeQuestionForm(screen) {
		return "", false
	}
	if _, waiting := ParseWait(screen); waiting {
		return "", false
	}
	raw := strings.Split(screenEnd(screen, trustDialogLines), "\n")
	rows := make([]string, 0, len(raw))
	for _, r := range raw {
		if clean := cleanWaitRow(r); clean != "" {
			rows = append(rows, clean)
		}
	}
	if len(rows) == 0 {
		return "", false
	}
	for _, r := range rows[max(0, len(rows)-4):] {
		if activeTurnLine.MatchString(r) {
			return "", false
		}
	}
	promptIdx := -1
	for i := len(rows) - 1; i >= max(0, len(rows)-8); i-- {
		if composerPromptLine.MatchString(rows[i]) {
			promptIdx = i
			break
		}
	}
	if promptIdx < 0 {
		if IsComposerScreen(screen) {
			return "", true
		}
		return "", false
	}
	// Rows below the prompt may only be wrapped continuation lines of the input
	// or up to two composer footer lines — never agent output, turn footers, or options.
	m := composerPromptLine.FindStringSubmatch(rows[promptIdx])
	first := strings.TrimSpace(m[2])
	if dialogPrompt.MatchString(strings.ToLower(rows[promptIdx])) {
		first = ""
	}
	var parts []string
	if first != "" {
		parts = append(parts, first)
	}
	seenFooter := false
	footerCount := 0
	for _, below := range rows[promptIdx+1:] {
		if activeTurnLine.MatchString(below) || turnDoneFooterLine.MatchString(below) ||
			agentWordsRow.MatchString(below) || formOptionRow.MatchString(below) {
			return "", false
		}
		if isComposerFooter(below) {
			seenFooter = true
			footerCount++
			if footerCount > 3 {
				return "", false
			}
			continue
		}
		if seenFooter || first == "" {
			// Non-footer prose below an empty prompt or below the footer means the screen moved on.
			return "", false
		}
		parts = append(parts, strings.TrimSpace(below))
	}
	return normalizeComposerWords(strings.Join(parts, " ")), true
}

func normalizeComposerWords(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\r' || r == '\n' || r == '\t':
			return ' '
		case r < 0x20 || r == 0x7f:
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// ComposerHoldsUnsent checks positive evidence that the bottom composer input
// line visibly holds the exact unsent text bashy typed itself (one of the
// candidate deliveries or consecutive concatenated deliveries), with no gate,
// no wait prompt, and looksLikeQuestionForm == false.
func ComposerHoldsUnsent(screen string, deliveries []string) (matched string, ok bool) {
	if len(deliveries) == 0 {
		return "", false
	}
	if VisibleDialogGate(screen).Kind != GateNone || looksLikeQuestionForm(screen) {
		return "", false
	}
	if _, waiting := ParseWait(screen); waiting {
		return "", false
	}
	got, hasComposer := ComposerInputText(screen)
	if !hasComposer || got == "" {
		return "", false
	}
	norm := make([]string, 0, len(deliveries))
	for _, d := range deliveries {
		if n := normalizeComposerWords(d); n != "" {
			norm = append(norm, n)
		}
	}
	for i := range norm {
		if got == norm[i] {
			return got, true
		}
		combinedSpace := norm[i]
		combinedTight := norm[i]
		for j := i + 1; j < len(norm); j++ {
			combinedSpace = normalizeComposerWords(combinedSpace + " " + norm[j])
			combinedTight = normalizeComposerWords(combinedTight + norm[j])
			if got == combinedSpace || got == combinedTight {
				return got, true
			}
		}
	}
	return "", false
}

type verifiedEnterPayload struct {
	ScreenKey string   `json:"k,omitempty"`
	Expected  []string `json:"e"`
}

// VerifiedEnterFrame encodes a system Enter that DialogGuard executes ONLY if,
// at the exact moment of writing under the input lock, nobody is typing, no
// dialog/form/wait prompt is on screen, the screen key matches (when non-empty),
// and the composer input line visibly holds one of expected.
func VerifiedEnterFrame(screenKey string, expected ...string) string {
	b, _ := json.Marshal(verifiedEnterPayload{ScreenKey: screenKey, Expected: expected})
	return "\x00E" + base64.StdEncoding.EncodeToString(b) + "\n"
}

func isVerifiedEnterFrame(line string) bool {
	return strings.HasPrefix(line, "\x00E")
}

func parseVerifiedEnterFrame(line string) (verifiedEnterPayload, bool) {
	if !isVerifiedEnterFrame(line) {
		return verifiedEnterPayload{}, false
	}
	raw, err := base64.StdEncoding.DecodeString(line[2:])
	if err != nil {
		return verifiedEnterPayload{}, false
	}
	var p verifiedEnterPayload
	if json.Unmarshal(raw, &p) != nil || len(p.Expected) == 0 {
		return verifiedEnterPayload{}, false
	}
	return p, true
}

// SendVerifiedEnter checks typing hold, gate/form/wait absence, screen stability,
// and positive composer evidence atomically under the input and screen locks
// right before writing '\r'. It never queues an Enter behind human typing.
func (g *DialogGuard) SendVerifiedEnter(pty io.Writer, p verifiedEnterPayload) error {
	if g.typing != nil && g.typing.blocked() {
		return ErrHeldTyping
	}
	release, ok := g.typing.beginText()
	if !ok {
		return ErrHeldTyping
	}
	defer release()

	g.inputMu.Lock()
	defer g.inputMu.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.typing != nil && g.typing.unfinished() {
		return ErrHeldTyping
	}
	screen := g.screenViewLocked()
	if strings.TrimSpace(ScreenText(screen)) == "" {
		return fmt.Errorf("%w: no screen observed", ErrEnterUnverified)
	}
	if g.dialog || VisibleDialogGate(g.tail).Kind != GateNone || VisibleDialogGate(screen).Kind != GateNone ||
		looksLikeQuestionForm(g.tail) || looksLikeQuestionForm(screen) {
		return fmt.Errorf("%w: dialog or menu visible on screen", ErrEnterUnverified)
	}
	if _, waiting := ParseWait(screen); waiting {
		return fmt.Errorf("%w: question waiting on screen", ErrEnterUnverified)
	}
	got, has := ComposerInputText(screen)
	if !has {
		return fmt.Errorf("%w: composer state unknown", ErrEnterUnverified)
	}
	if got == "" {
		return fmt.Errorf("%w: composer is empty", ErrEnterUnverified)
	}
	if _, ok := ComposerHoldsUnsent(screen, p.Expected); !ok {
		return fmt.Errorf("%w: composer holds other text", ErrEnterUnverified)
	}
	if strings.TrimSpace(p.ScreenKey) == "" || WaitScreenKey(screen) != p.ScreenKey {
		return fmt.Errorf("%w: screen key mismatch", ErrEnterUnverified)
	}
	dst := pty
	if dst == nil {
		dst = g.pty
	}
	if dst == nil {
		return io.ErrClosedPipe
	}
	g.dialog = false
	g.done = true
	_, err := dst.Write([]byte{'\r'})
	return err
}

// ServeControlListener accepts control connections on ln and processes each
// line through DialogGuard and its typing hold until ln closes.
func (g *DialogGuard) ServeControlListener(ln net.Listener, pty io.Writer) {
	srv := newControlServer(g.typing, pty, func(line string) error {
		if isKeyboardFrame(line) {
			return nil
		}
		return g.controlLineHeld(pty, line, g.typing)
	})
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go srv.serveConn(c)
	}
}

// ObserveScreen queues screen bytes into DialogGuard for control-frame tests.
func (g *DialogGuard) ObserveScreen(chunk string) {
	g.observe(chunk)
}

// FeedPersonKeys records simulated local keyboard bytes for typing-hold tests.
func (g *DialogGuard) FeedPersonKeys(keys []byte) {
	g.mu.Lock()
	if g.typing == nil {
		g.typing = newTypingState()
	}
	ts := g.typing
	g.mu.Unlock()
	ts.feed(keys)
}

// HandleControlFrame processes one control-socket line through DialogGuard and its typing hold.
func (g *DialogGuard) HandleControlFrame(pty io.Writer, frame string) error {
	line := strings.TrimSuffix(strings.TrimSuffix(frame, "\n"), "\r")
	return g.controlLineHeld(pty, line, g.typing)
}
