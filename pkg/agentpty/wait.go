package agentpty

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"strings"
)

// A waiting prompt is what a person sees when an agent CLI stops mid-turn
// and asks them something on its own screen: a choice list, a yes/no
// question, or a free-text question. Gate classification (gate.go) knows
// the startup gates a fleet must clear or escalate; it deliberately does
// not know these ordinary questions, so an attended session sitting at
// one looked exactly like a stalled one. ParseWait is the missing half:
// a pure read of the bottom of a still screen, shared by the Today
// surface so there is no second prompt mechanism to drift from the gate
// classifier. It never answers anything; it only says what is on screen.

// WaitKind is the shape of a recognised waiting prompt.
type WaitKind string

const (
	WaitKindChoice     WaitKind = "choice"
	WaitKindYesNo      WaitKind = "yesno"
	WaitKindFree       WaitKind = "free"
	WaitKindSignIn     WaitKind = "signin"
	WaitKindPermission WaitKind = "permission"
)

// WaitChoice describes a displayed option.
type WaitChoice struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// WaitPrompt is one recognised prompt at the bottom of a screen.
type WaitPrompt struct {
	Kind       WaitKind
	Gate       GateKind
	Question   string // empty for a sign-in: credential text is never carried
	Choices    []WaitChoice
	Sensitive  bool // sign-in material: never shown, never typed from chat
	Permission bool // a permission question: shown, never answered from chat
}

// Fingerprint distinguishes prompts with different questions or options.
func (p WaitPrompt) Fingerprint() string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s", p.Kind, p.Question, p.Gate)
	for _, c := range p.Choices {
		fmt.Fprintf(h, "\x00%s\x00%s", c.ID, c.Label)
	}
	return fmt.Sprintf("%x", h.Sum(nil))[:16]
}

// IsComposerScreen reports whether the bottom of the screen is an idle
// composer — the agent finished its turn and waits for the next
// instruction. It is how a watcher tells "quiet at a prompt" and "quiet
// while working" apart from "done": neither wait nor quiet applies.
func IsComposerScreen(tail string) bool {
	rows := waitRows(tail)
	for i := max(0, len(rows)-3); i < len(rows); i++ {
		if isComposerReadyRow(strings.ToLower(rows[i])) {
			return true
		}
	}
	return false
}

// WaitScreenKey hashes the bottom of a raw tail the way ParseWait reads
// it, so a watcher can tell "the screen stood still" without keeping the
// screen itself. "In 1:59" counting down does not make it move: the
// question beside it is the same one.
func WaitScreenKey(tail string) string {
	text := waitClock.ReplaceAllString(ScreenText(screenEnd(tail, trustDialogLines)), "in 0:00$1")
	sum := sha256.Sum256([]byte(text))
	return fmt.Sprintf("%x", sum)[:16]
}

var (
	waitClock   = regexp.MustCompile(`\bin \d{1,2}:\d{2}([, ]|$)`)
	waitKeyHint = regexp.MustCompile(`(?i)\b(tab|enter) to\b|\besc\b`)
	waitAsks    = regexp.MustCompile(`^(Do you want to|Would you like to) .*\?$`)
	// A key pasted into a command is one long word; paths and names are not.
	waitLongToken       = regexp.MustCompile(`[A-Za-z0-9_+=-]{24,}`)
	waitNumbered        = regexp.MustCompile(`^(\d+)[.)]\s+(.+)$`)
	waitBullet          = regexp.MustCompile(`^[-•]\s+(.+)$`)
	waitYesNoTag        = regexp.MustCompile(`(?i)[\(\[]\s*y(?:es)?\s*/\s*n(?:o)?\s*[\)\]]`)
	waitCursor          = regexp.MustCompile(`^[❯›>➤●]\s*`)
	waitFooter          = regexp.MustCompile(`(?i)^(enter to confirm|esc to cancel|use enter to select|press enter to continue|\(use enter)`)
	waitInputRow        = regexp.MustCompile(`^[❯›>➤]\s*\S{0,3}$`)
	waitInterruptFooter = regexp.MustCompile(`(?i)\besc\s+to\s+interrupt\b`)
)

// cleanWaitRow reduces one raw screen row to the words a person reads:
// escapes gone, box edges gone.
func cleanWaitRow(raw string) string {
	s := ScreenText(raw)
	return strings.Trim(s, " \t│┃║╭╮╰╯─━┌┐└┘├┤┬┴┼")
}

// waitRows is the bottom of the screen as clean rows, cut at the last
// quoted block: text a tool printed (a file, a log) is above that line,
// and only what follows it can be the live prompt. This is the same
// boundary promptRows draws for gates.
func waitRows(tail string) []string {
	raw := strings.Split(screenEnd(tail, trustDialogLines), "\n")
	rows := make([]string, 0, len(raw))
	for _, r := range raw {
		if s := cleanWaitRow(r); s != "" {
			rows = append(rows, s)
		}
	}
	start := 0
	for i, row := range rows {
		if strings.HasPrefix(row, "```") || strings.HasPrefix(row, "~~~") ||
			strings.EqualFold(row, "tool output:") || strings.EqualFold(row, "tool result:") {
			start = i + 1
		}
	}
	return rows[start:]
}

var secretWait = regexp.MustCompile(`(?i)\b(password|passphrase|token|pin|otp|2fa|authentication code|secret key|paste your key|api[ _-]?key)\b`)

func sensitiveWaitRow(row string) bool {
	if secretWait.MatchString(row) {
		return true
	}
	low := strings.ToLower(row)
	for _, w := range []string{"enter the code", "enter code:", "one-time code", "verification code", "paste code"} {
		if strings.Contains(low, w) {
			return true
		}
	}
	return false
}

// HasSensitiveWaitLine reports whether any non-blank cleaned line in text
// matches the conservative sensitive-credential detector.
func HasSensitiveWaitLine(text string) bool {
	for _, line := range strings.Split(text, "\n") {
		if s := cleanWaitRow(line); s != "" && sensitiveWaitRow(s) {
			return true
		}
	}
	return false
}

func isAgentComposerFooter(row string) bool {
	low := strings.ToLower(strings.TrimSpace(row))
	if low == "" || waitFooter.MatchString(row) || strings.Contains(low, "esc to cancel") {
		return false
	}
	if strings.Contains(low, "ctrl+") && (strings.Contains(low, "to cancel") || strings.Contains(low, "to abort") || strings.Contains(low, "to exit") || strings.Contains(low, "to quit")) {
		return false
	}
	return isComposerFooter(row) || waitInterruptFooter.MatchString(row)
}

func hasEmptyComposerAfter(rows []string, after int) bool {
	p := after + 1
	if p >= len(rows)-1 {
		return false
	}
	if !dialogPrompt.MatchString(strings.ToLower(strings.TrimSpace(rows[p]))) {
		return false
	}
	below := rows[p+1:]
	if len(below) == 0 || len(below) > 3 {
		return false
	}
	for _, row := range below {
		if !isAgentComposerFooter(row) {
			return false
		}
	}
	return true
}

func choicesContainSensitive(choices []WaitChoice) bool {
	for _, c := range choices {
		if sensitiveWaitRow(c.Label) {
			return true
		}
	}
	return false
}

// ParseWait recognises a prompt at the bottom of a screen. The caller
// owns stillness (a few seconds unchanged, via WaitScreenKey): parsing
// a moving screen would surface half-drawn questions. Trust and nag
// gates are not waits — the trust tap and the gate broker already clear
// them, and surfacing them again would offer a second answer to a
// question that is already handled.
func ParseWait(tail string) (WaitPrompt, bool) {
	rows := waitRows(tail)
	if len(rows) == 0 {
		return WaitPrompt{}, false
	}
	gate := VisibleDialogGate(tail)
	switch gate.Kind {
	case GateTrust, GateNag:
		return WaitPrompt{}, false
	case GateDeviceCode, GateAPIKey, GateBrowserOAuth, GateHuman:
		return WaitPrompt{Kind: WaitKindSignIn, Gate: gate.Kind, Sensitive: true}, true
	}
	// A credential field at the bottom is a sign-in even when no gate
	// signature matched it ("Password:" alone classifies as no gate).
	// Only suppress when the agent's own empty composer (empty input row
	// plus recognized agent status footer) stands below the sensitive row,
	// and keep Sensitive=true so callers never display the terminal text.
	lastSensitive := -1
	for i := max(0, len(rows)-3); i < len(rows); i++ {
		if sensitiveWaitRow(rows[i]) {
			lastSensitive = i
		}
	}
	if lastSensitive >= 0 {
		if hasEmptyComposerAfter(rows, lastSensitive) {
			return WaitPrompt{Sensitive: true}, false
		}
		return WaitPrompt{Kind: WaitKindSignIn, Gate: gate.Kind, Sensitive: true}, true
	}
	// Claude Code's permission dialogs use the same words as a normal yes/no
	// menu. Never turn their numbered options into chat keystrokes. With a
	// footer under its menu any such question is one; without, only Bash's.
	for i := len(rows) - 1; i >= 0; i-- {
		menu := rows[i+1:]
		last := rows[len(rows)-1]
		hasFooter := strings.Contains(strings.ToLower(last), "esc to cancel") || openMenu(menu)
		if rows[i] != "Do you want to proceed?" && !(hasFooter && waitAsks.MatchString(rows[i])) {
			continue
		}
		if !hasFooter && !strings.Contains(strings.Join(rows[:i], "\n"), "Bash command") &&
			!strings.Contains(strings.Join(menu, " "), "ask again") {
			break
		}
		if len(menu) == 0 || !formOptionRow.MatchString(menu[0]) ||
			(!hasFooter && !formOptionRow.MatchString(last)) {
			return WaitPrompt{}, false
		}
		return WaitPrompt{Kind: WaitKindPermission, Gate: GateApproval, Permission: true, Question: permissionQuestion(rows[i])}, true
	}
	if gate.Kind == GateApproval {
		p := WaitPrompt{Kind: WaitKindPermission, Gate: gate.Kind, Permission: true}
		p.Question, p.Choices = parseWaitChoices(rows)
		p.Question = permissionQuestion(p.Question)
		return p, true
	}
	if looksLikeQuestionForm(tail) {
		question, choices := parseWaitChoices(rows)
		if len(choices) >= 2 {
			if sensitiveWaitRow(question) || choicesContainSensitive(choices) {
				return WaitPrompt{Kind: WaitKindSignIn, Gate: gate.Kind, Sensitive: true}, true
			}
			kind := WaitKindChoice
			yesNo := true
			for _, c := range choices {
				l := strings.ToLower(c.Label)
				if !strings.HasPrefix(l, "yes") && !strings.HasPrefix(l, "no") {
					yesNo = false
				}
			}
			if yesNo {
				kind = WaitKindYesNo
			}
			if question == "" {
				question = "Choose an option"
			}
			return WaitPrompt{Kind: kind, Question: question, Choices: choices}, true
		}
	}
	// An inline (y/n) tag on the last rows.
	for i := max(0, len(rows)-2); i < len(rows); i++ {
		if loc := waitYesNoTag.FindStringIndex(rows[i]); loc != nil {
			q := strings.TrimSpace(rows[i][:loc[0]])
			if q == "" && i > 0 {
				q = rows[i-1]
			}
			if sensitiveWaitRow(q) || sensitiveWaitRow(rows[i]) {
				if hasEmptyComposerAfter(rows, i) {
					return WaitPrompt{Sensitive: true}, false
				}
				return WaitPrompt{Kind: WaitKindSignIn, Gate: gate.Kind, Sensitive: true}, true
			}
			return WaitPrompt{Kind: WaitKindYesNo, Question: q}, true
		}
	}
	if p, ok := parseWaitFree(rows); ok {
		if sensitiveWaitRow(p.Question) {
			return WaitPrompt{Kind: WaitKindSignIn, Gate: gate.Kind, Sensitive: true}, true
		}
		return p, true
	}
	return WaitPrompt{}, false
}

// permissionQuestion is the question as Needs you may show it: one that is
// missing or may hold a secret is only named.
func permissionQuestion(q string) string {
	if q == "" || sensitiveWaitRow(q) || waitLongToken.MatchString(q) {
		return "A permission question is waiting"
	}
	return q
}

// openMenu reports whether rows are a menu with the cursor on one of its
// options and a short key hint below. The hint is matched loosely: a redrawn
// one can miss characters that were painted long before the tail.
func openMenu(rows []string) bool {
	options, cursor := 0, false
	for options < len(rows) && formOptionRow.MatchString(rows[options]) {
		cursor = cursor || waitCursor.MatchString(rows[options])
		options++
	}
	footer := rows[options:]
	if options < 2 || !cursor || len(footer) == 0 || len(footer) > 2 || !waitKeyHint.MatchString(footer[len(footer)-1]) {
		return false
	}
	for _, row := range footer {
		if isComposerReadyRow(strings.ToLower(row)) || waitInputRow.MatchString(row) {
			return false
		}
	}
	return true
}

// parseWaitChoices extracts the question and the numbered or bulleted
// choices from clean bottom rows. Choices count only at the bottom:
// an option block with a composer or fresh prose below it is quoted
// text, not a live prompt, and is ignored.
func parseWaitChoices(rows []string) (question string, choices []WaitChoice) {
	first := -1
	for i, row := range rows {
		text := ScreenText(row)
		if !formOptionRow.MatchString(text) {
			continue
		}
		body := waitCursor.ReplaceAllString(strings.TrimSpace(row), "")
		body = strings.TrimSpace(strings.TrimPrefix(body, "●"))
		if m := waitNumbered.FindStringSubmatch(body); m != nil {
			if first < 0 {
				first = i
			}
			choices = append(choices, WaitChoice{ID: m[1], Label: strings.TrimSpace(m[2])})
		} else if m := waitBullet.FindStringSubmatch(body); m != nil {

			if first < 0 {
				first = i
			}
			choices = append(choices, WaitChoice{ID: fmt.Sprint(len(choices) + 1), Label: strings.TrimSpace(m[1])})
		}
	}
	if len(choices) < 2 || first < 0 {
		return "", nil
	}
	// The block must touch the bottom: at most a short footer below it,
	// and never a composer — a composer below means the agent moved on.
	below := rows[first+len(choices):]
	if len(below) > 2 {
		return "", nil
	}
	for _, row := range below {
		if isComposerReadyRow(strings.ToLower(row)) || !waitFooter.MatchString(row) {
			return "", nil
		}
	}
	qrows := rows[:first]
	if len(qrows) > 3 {
		qrows = qrows[len(qrows)-3:]
	}
	return strings.Join(qrows, " "), choices
}

// parseWaitFree recognises a free-text question: a question at the
// bottom with an input row under it, or a line ending in '?'. A colon
// alone is also an ordinary progress heading, even above an empty input.
// Credential fields and structured choice menus are handled before this.
func parseWaitFree(rows []string) (WaitPrompt, bool) {
	last := rows[len(rows)-1]
	// A credential field was already handled as a sign-in above.
	if strings.HasSuffix(last, "?") && len(last) >= 4 {
		return WaitPrompt{Kind: WaitKindFree, Question: last}, true
	}
	if waitInputRow.MatchString(last) {
		for i := len(rows) - 2; i >= 0 && i >= len(rows)-4; i-- {
			if strings.HasSuffix(rows[i], "?") {
				return WaitPrompt{Kind: WaitKindFree, Question: rows[i]}, true
			}
		}
	}
	return WaitPrompt{}, false
}
