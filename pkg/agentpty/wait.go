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

// WaitChoice is one answer the prompt offers. Keys is the exact byte
// sequence that chooses it on this screen, decided at parse time so the
// answering side never has to know how this TUI takes input.
type WaitChoice struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Keys  string `json:"-"`
}

// WaitPrompt is one recognised prompt at the bottom of a screen.
type WaitPrompt struct {
	Kind       WaitKind
	Gate       GateKind
	Question   string // empty for a sign-in: credential text is never carried
	Choices    []WaitChoice
	Sensitive  bool // sign-in material: never shown, never typed from chat
	Permission bool // a permission question: shown, never answered from chat
	Selected   int  // index of the choice under the cursor, -1 when none
}

// Fingerprint identifies exactly this prompt — its kind, question and
// choices — so an answer can be checked against the screen that is
// actually showing just before anything is typed.
func (p WaitPrompt) Fingerprint() string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s", p.Kind, p.Question, p.Gate)
	for _, c := range p.Choices {
		fmt.Fprintf(h, "\x00%s\x00%s", c.ID, c.Label)
	}
	return fmt.Sprintf("%x", h.Sum(nil))[:16]
}

// Keys returns the bytes that give this answer on this prompt. A
// sensitive or permission prompt has no keys: the caller must open the
// terminal instead, so there is no path that types a credential or
// grants a permission from the chat.
func (p WaitPrompt) Keys(choiceID, text string) ([]byte, error) {
	if p.Sensitive || p.Kind == WaitKindSignIn {
		return nil, fmt.Errorf("a sign-in is needed; answer it at the terminal")
	}
	if p.Permission || p.Kind == WaitKindPermission {
		return nil, fmt.Errorf("a permission question is answered at the terminal")
	}
	switch p.Kind {
	case WaitKindChoice, WaitKindYesNo:
		for _, c := range p.Choices {
			if c.ID == choiceID {
				return []byte(c.Keys), nil
			}
		}
		return nil, fmt.Errorf("that choice is no longer offered")
	case WaitKindFree:
		text = strings.TrimSpace(text)
		if text == "" || len(text) > 1024 || strings.ContainsRune(text, 0) {
			return nil, fmt.Errorf("enter an answer of up to 1024 bytes")
		}
		return []byte(TextFrame(text)), nil
	}
	return nil, fmt.Errorf("nothing to answer")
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
// screen itself.
func WaitScreenKey(tail string) string {
	sum := sha256.Sum256([]byte(ScreenText(screenEnd(tail, trustDialogLines))))
	return fmt.Sprintf("%x", sum)[:16]
}

var (
	waitNumbered = regexp.MustCompile(`^(\d+)[.)]\s+(.+)$`)
	waitBullet   = regexp.MustCompile(`^[-•]\s+(.+)$`)
	waitYesNoTag = regexp.MustCompile(`(?i)[\(\[]\s*y(?:es)?\s*/\s*n(?:o)?\s*[\)\]]`)
	waitCursor   = regexp.MustCompile(`^[❯›>➤●]\s*`)
	waitFooter   = regexp.MustCompile(`(?i)^(enter to confirm|esc to cancel|use enter to select|press enter to continue|\(use enter)`)
	waitInputRow = regexp.MustCompile(`^[❯›>➤]\s*\S{0,3}$`)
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

func sensitiveWaitRow(row string) bool {
	low := strings.ToLower(row)
	for _, w := range []string{"password:", "api key:", "enter your api key", "enter the code", "enter code:", "one-time code", "verification code", "paste code"} {
		if strings.Contains(low, w) {
			return true
		}
	}
	return false
}

// ParseWait recognises a prompt at the bottom of a screen. The caller
// owns stillness (a few seconds unchanged, via WaitScreenKey): parsing
// a moving screen would answer half-drawn questions. Trust and nag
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
		return WaitPrompt{Kind: WaitKindSignIn, Gate: gate.Kind, Sensitive: true, Selected: -1}, true
	}
	// A credential field at the bottom is a sign-in even when no gate
	// signature matched it ("Password:" alone classifies as no gate).
	for _, row := range rows[max(0, len(rows)-3):] {
		if sensitiveWaitRow(row) {
			return WaitPrompt{Kind: WaitKindSignIn, Gate: gate.Kind, Sensitive: true, Selected: -1}, true
		}
	}
	// Claude Code's Bash dialog uses the same words as a normal yes/no
	// menu. Never turn its numbered options into chat keystrokes.
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i] != "Do you want to proceed?" {
			continue
		}
		menu := rows[i+1:]
		last := rows[len(rows)-1]
		hasFooter := strings.HasPrefix(last, "Esc to cancel")
		if !hasFooter && !strings.Contains(strings.Join(rows[:i], "\n"), "Bash command") &&
			!strings.Contains(strings.Join(menu, " "), "ask again") {
			break
		}
		if len(menu) == 0 || !formOptionRow.MatchString(menu[0]) ||
			(!hasFooter && !formOptionRow.MatchString(last)) {
			return WaitPrompt{}, false
		}
		return WaitPrompt{Kind: WaitKindPermission, Gate: GateApproval, Permission: true, Question: rows[i], Selected: -1}, true
	}
	if gate.Kind == GateApproval {
		p := WaitPrompt{Kind: WaitKindPermission, Gate: gate.Kind, Permission: true, Selected: -1}
		p.Question, p.Choices, p.Selected = parseWaitChoices(rows)
		if p.Question == "" {
			p.Question = "A permission question is waiting"
		}
		return p, true
	}
	if looksLikeQuestionForm(tail) {
		question, choices, selected := parseWaitChoices(rows)
		if len(choices) >= 2 {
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
			return WaitPrompt{Kind: kind, Question: question, Choices: choices, Selected: selected}, true
		}
	}
	// An inline (y/n) tag on the last rows.
	for i := max(0, len(rows)-2); i < len(rows); i++ {
		if loc := waitYesNoTag.FindStringIndex(rows[i]); loc != nil {
			q := strings.TrimSpace(rows[i][:loc[0]])
			if q == "" && i > 0 {
				q = rows[i-1]
			}
			return WaitPrompt{Kind: WaitKindYesNo, Question: q, Selected: -1, Choices: []WaitChoice{
				{ID: "yes", Label: "Yes", Keys: "y"},
				{ID: "no", Label: "No", Keys: "n"},
			}}, true
		}
	}
	if p, ok := parseWaitFree(rows); ok {
		return p, true
	}
	return WaitPrompt{}, false
}

// parseWaitChoices extracts the question and the numbered or bulleted
// choices from clean bottom rows. Choices count only at the bottom:
// an option block with a composer or fresh prose below it is quoted
// text, not a live prompt, and gets no keys.
func parseWaitChoices(rows []string) (question string, choices []WaitChoice, selected int) {
	selected = -1
	first := -1
	type opt struct {
		id, label, keys string
	}
	var opts []opt
	numbered := true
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
			opts = append(opts, opt{id: m[1], label: strings.TrimSpace(m[2]), keys: m[1] + "\r"})
		} else if m := waitBullet.FindStringSubmatch(body); m != nil {
			numbered = false
			if first < 0 {
				first = i
			}
			opts = append(opts, opt{label: strings.TrimSpace(m[1])})
		} else {
			continue
		}
		if formCursorRow.MatchString(text) {
			selected = len(opts) - 1
		}
	}
	if len(opts) < 2 || first < 0 {
		return "", nil, -1
	}
	// The block must touch the bottom: at most a short footer below it,
	// and never a composer — a composer below means the agent moved on.
	below := rows[first+len(opts):]
	if len(below) > 2 {
		return "", nil, -1
	}
	for _, row := range below {
		if isComposerReadyRow(strings.ToLower(row)) || !waitFooter.MatchString(row) {
			return "", nil, -1
		}
	}
	if !numbered {
		// Bullets are chosen by moving from the cursor, not by number.
		sel := selected
		if sel < 0 {
			sel = 0
		}
		for i := range opts {
			opts[i].id = fmt.Sprint(i + 1)
			switch {
			case i == sel:
				opts[i].keys = "\r"
			case i > sel:
				opts[i].keys = strings.Repeat("\x1b[B", i-sel) + "\r"
			default:
				opts[i].keys = strings.Repeat("\x1b[A", sel-i) + "\r"
			}
		}
	}
	choices = make([]WaitChoice, len(opts))
	for i, o := range opts {
		choices[i] = WaitChoice{ID: o.id, Label: o.label, Keys: o.keys}
	}
	qrows := rows[:first]
	if len(qrows) > 3 {
		qrows = qrows[len(qrows)-3:]
	}
	return strings.Join(qrows, " "), choices, selected
}

// parseWaitFree recognises a free-text question: a question at the
// bottom with an input row under it, or a field ending in ':' or '?'.
// An idle composer (no question above it) is not a prompt.
func parseWaitFree(rows []string) (WaitPrompt, bool) {
	last := rows[len(rows)-1]
	// A credential field was already handled as a sign-in above.
	if strings.HasSuffix(last, "?") && len(last) >= 4 {
		return WaitPrompt{Kind: WaitKindFree, Question: last, Selected: -1}, true
	}
	if strings.HasSuffix(last, ":") && len(last) >= 4 && len(last) <= 120 {
		return WaitPrompt{Kind: WaitKindFree, Question: last, Selected: -1}, true
	}
	if waitInputRow.MatchString(last) {
		for i := len(rows) - 2; i >= 0 && i >= len(rows)-4; i-- {
			if strings.HasSuffix(rows[i], "?") || strings.HasSuffix(rows[i], ":") {
				return WaitPrompt{Kind: WaitKindFree, Question: rows[i], Selected: -1}, true
			}
		}
	}
	return WaitPrompt{}, false
}
