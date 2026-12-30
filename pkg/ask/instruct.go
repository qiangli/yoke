package ask

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/qiangli/yoke/pkg/secrets"
)

// InstructionError reports that the operator said how to get the value instead
// of giving it. It is an error so that no caller can mistake the text for the
// value: `bashy ask --stdout | bashy secret set NAME` then stores nothing.
type InstructionError struct{ Text string }

func (e *InstructionError) Error() string {
	return "ask: instruction from the operator (guidance, not a value and not an approval): " + e.Text
}

var errInstructionHasKey = errors.New("ask: the instruction looks like it contains a key, so it was withheld — a key belongs in the value field")

// maxInstructionRunes is a few sentences; the text enters a transcript.
const maxInstructionRunes = 2000

// keyLikeRun finds the unbroken runs that keys are made of, including the
// separators inside base64 and segmented tokens. The shared redactor knows
// only some vendors' prefixes.
var keyLikeRun = regexp.MustCompile(`[A-Za-z0-9_+/=.~-]{16,}`)

// looksLikeKey errs on the side of withholding: the person is told and can
// write the sentence again, while a key that slips through is in a transcript.
// Page addresses, file paths and ordinary hyphenated words pass.
func looksLikeKey(text string) bool {
	for _, run := range keyLikeRun.FindAllString(text, -1) {
		if randomLooking(run) {
			return true
		}
	}
	return string(secrets.EnvValueRedactor(os.Environ()).Redact([]byte(text))) != text
}

func randomLooking(run string) bool {
	// One piece between separators that no word looks like: digits in several
	// places (a name has one group, such as a year), or capitals scattered
	// every few letters (CamelCase words are longer).
	long := 0
	for _, part := range strings.FieldsFunc(run, func(r rune) bool { return strings.ContainsRune("+/=.~-_", r) }) {
		groups, turns := 0, 0
		var last rune
		for _, r := range part {
			switch {
			case unicode.IsDigit(r):
				if !unicode.IsDigit(last) {
					groups++
				}
			case unicode.IsUpper(r) && (unicode.IsLower(last) || unicode.IsDigit(last)):
				turns++
			}
			last = r
		}
		n := len(part)
		if groups >= 2 && n >= 16 || turns >= 3 && n >= 10 && n < 5*turns {
			return true
		}
		if groups > 0 && n >= 8 && strings.Trim(part, "0123456789") != "" {
			long++
		}
	}
	return long >= 3 // a token cut into pieces
}

// checkInstruction makes the text safe to show and refuses a pasted credential.
// The instruction reaches the requesting program's transcript, which is exactly
// where a key typed into the wrong field must not go. The error never quotes it.
func checkInstruction(text string) (string, error) {
	text = strings.TrimSpace(sanitizeText(text))
	if text == "" {
		return "", fmt.Errorf("ask: refusing to deliver an empty instruction")
	}
	if n := len([]rune(text)); n > maxInstructionRunes {
		return "", fmt.Errorf("ask: the instruction has %d characters; keep it under %d", n, maxInstructionRunes)
	}
	if looksLikeKey(text) {
		return "", errInstructionHasKey
	}
	return text, nil
}

// instructed turns the operator's text into the error the requester gets.
func instructed(text string) error {
	text, err := checkInstruction(text)
	if err != nil {
		return err
	}
	return &InstructionError{Text: text}
}

// Instruct answers a pending request with an instruction instead of a value.
func Instruct(r Request, text string) error {
	if !r.Instruction {
		return fmt.Errorf("ask: request %s takes only a value", shortID(r.ID))
	}
	if hasValue(r.ID) {
		return fmt.Errorf("ask: request %s has already been answered", shortID(r.ID))
	}
	if !r.Pending(time.Now()) {
		return fmt.Errorf("ask: request %s has expired", shortID(r.ID))
	}
	text, err := checkInstruction(text)
	if err != nil {
		return err
	}
	return send(requestDir(r.ID), answerEnvelope{SchemaVersion: SchemaVersion, ID: r.ID, Instruction: text})
}
