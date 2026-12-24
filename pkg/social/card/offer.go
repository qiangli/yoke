package card

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/qiangli/bash/syntax"
)

// Skill is a request to send as text. A benchmark is a task identifier
// the reader can look up independently. Neither is evaluated on card read.
type Skill struct {
	Sentence  string `json:"sentence"`
	Benchmark string `json:"benchmark,omitempty"`
}

// Terms describe the owner's policy. They never confer authority.
type Terms struct {
	Autonomous string `json:"autonomous"`
	Approval   string `json:"approval"`
	Response   string `json:"response"`
}

// Reject unknown fields even in nested skills, including author-supplied
// scripts or checks which encoding/json would otherwise silently discard.
func (c *Card) UnmarshalJSON(raw []byte) error {
	type wire Card
	var w wire
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&w); err != nil {
		return fmt.Errorf("card: %w; use only supported data fields and remove executable checks", err)
	}
	if err := Card(w).validateData(true); err != nil {
		return err
	}
	w.LinkProofs = nil // Recompute locally. Wire claims never confer verification.
	*c = Card(w)
	return nil
}

func DecodeSkills(input string, skills *[]Skill) error {
	d := json.NewDecoder(strings.NewReader(input))
	d.DisallowUnknownFields()
	if d.Decode(skills) != nil || d.Decode(new(any)) != io.EOF {
		return fmt.Errorf("invalid --skills; supply a JSON array with only sentence and optional benchmark, no executable checks")
	}
	return nil
}

var active = regexp.MustCompile(`(?i)<\s*(script|iframe|object|embed|svg)\b|<[^>]+\son\w+\s*=|\b(?:javascript|vbscript)\s*:|^\s*data:`)
var taskID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9][A-Za-z0-9._-]*)?$`)

// IsPlain reports whether text is free of control characters and active content.
func IsPlain(text string) bool { return plain(text) }

func plain(text string) bool {
	return !strings.ContainsAny(text, "\r\n\x00\x1b") && !active.MatchString(text)
}

func (c Card) validateData(allowActiveLinks bool) error {
	for _, fields := range [][]string{{c.DisplayName, c.Bio, c.Embed}, c.Tags, c.Emails, c.Phones} {
		for _, value := range fields {
			if !plain(value) {
				return fmt.Errorf("card: active content or control character; use plain text and remove scripts or executable URLs")
			}
		}
	}
	for _, value := range c.Links {
		// Decode relaxes only the active-scheme check so legacy bad-link
		// cards stay readable for Verify; control characters stay refused.
		if strings.ContainsAny(value, "\r\n\x00\x1b") || (!allowActiveLinks && !plain(value)) {
			return fmt.Errorf("card: active content or control character; use plain text and remove scripts or executable URLs")
		}
	}
	for _, a := range c.Agents {
		if !plain(a.Name) || !plain(a.MCPEndpoint) || !plain(a.A2ACardURL) {
			return fmt.Errorf("agent: active content or control character; use a plain role and safe URLs")
		}
		// Cards predating offers remain readable and editable.
		if a.Skills != nil || a.Terms != nil {
			if err := a.ValidateOffer(); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a AgentEntry) ValidateOffer() error {
	if len(a.Skills) == 0 || len(a.Skills) > MaxListItems {
		return fmt.Errorf("agent requires skills; supply --skills with 1 to %d request sentences", MaxListItems)
	}
	for _, s := range a.Skills {
		if !validSentence(s.Sentence) {
			return fmt.Errorf("invalid skill; supply a single literal bashy request sentence without scripts or expansions")
		}
		if s.Benchmark != "" && (len(s.Benchmark) > MaxAgentName || !taskID.MatchString(s.Benchmark)) {
			return fmt.Errorf("invalid benchmark; supply a task ID such as floor/inbox-find")
		}
	}
	validTerm := func(s string) bool { return strings.TrimSpace(s) != "" && len(s) <= MaxItemLen && plain(s) }
	t := a.Terms
	if t == nil || !validTerm(t.Autonomous) || !validTerm(t.Approval) || !validTerm(t.Response) {
		return fmt.Errorf("agent requires terms; supply --autonomous, --approval and --response as plain text (max %d each)", MaxItemLen)
	}
	return nil
}

// Parse literal words only. No expansion, interpreter or subprocess.
func validSentence(s string) bool {
	if len(s) > MaxItemLen || !plain(s) {
		return false
	}
	n := 0
	for word, err := range syntax.NewParser().WordsSeq(strings.NewReader(s)) {
		if err != nil {
			return false
		}
		n++
		if n == 1 && word.Lit() != "bashy" {
			return false
		}
		if n == 2 && (word.Lit() == "" || strings.HasPrefix(word.Lit(), "-")) {
			return false
		}
		for _, part := range word.Parts {
			switch q := part.(type) {
			case *syntax.Lit, *syntax.SglQuoted:
			case *syntax.DblQuoted:
				for _, inner := range q.Parts {
					if _, ok := inner.(*syntax.Lit); !ok {
						return false
					}
				}
			default:
				return false
			}
		}
	}
	return n >= 2
}
