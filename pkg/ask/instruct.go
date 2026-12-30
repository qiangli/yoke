package ask

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"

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

// keyLikeRun finds the long unbroken runs that keys are made of. The shared
// redactor knows only some vendors' prefixes. Hyphens end a run, so page
// addresses and UUIDs pass.
var keyLikeRun = regexp.MustCompile(`[A-Za-z0-9_]{24,}`)

func looksLikeKey(text string) bool {
	for _, run := range keyLikeRun.FindAllString(text, -1) {
		if strings.ContainsAny(run, "0123456789") {
			return true
		}
	}
	return string(secrets.EnvValueRedactor(os.Environ()).Redact([]byte(text))) != text
}

// checkInstruction makes the text safe to show and refuses a pasted credential.
// The instruction reaches the requesting program's transcript, which is exactly
// where a key typed into the wrong field must not go. The error never quotes it.
func checkInstruction(text string) (string, error) {
	text = strings.TrimSpace(sanitizeText(text))
	if text == "" {
		return "", fmt.Errorf("ask: refusing to deliver an empty instruction")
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
	text, err := checkInstruction(text)
	if err != nil {
		return err
	}
	return send(requestDir(r.ID), answerEnvelope{SchemaVersion: SchemaVersion, ID: r.ID, Instruction: text})
}
