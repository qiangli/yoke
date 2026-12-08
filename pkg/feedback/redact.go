package feedback

import (
	"net/netip"
	"regexp"
	"strings"

	"github.com/qiangli/yoke/pkg/feedback/feedbackwire"
)

var (
	verbWord  = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{0,31}$`)
	flagName  = regexp.MustCompile(`^(?:--[a-zA-Z][a-zA-Z0-9_.-]{0,47}|-[a-zA-Z0-9])$`)
	longHex   = regexp.MustCompile(`(?i)[a-f0-9]{16,}`)
	longToken = regexp.MustCompile(`[A-Za-z0-9_+/=-]{20,}`)
)

// Redact takes a verb path supplied separately from its arguments. It keeps
// flag names and reduces diagnostics to common error words and redaction tags.
func Redact(verb string, argv []string, cause string) (string, []string, string) {
	words := strings.Fields(verb)
	if len(words) > feedbackwire.MaxVerbWords {
		words = words[:feedbackwire.MaxVerbWords]
	}
	for i, word := range words {
		if !verbWord.MatchString(word) || longHex.MatchString(word) || opaqueName(word) {
			words[i] = "<redacted>"
		}
	}
	flags := make([]string, 0)
	values := make(map[string]bool)
	seen := make(map[string]bool)
	operandsOnly := false
	for _, arg := range argv {
		if arg == "--" && !operandsOnly {
			operandsOnly = true
			continue
		}
		name, value, _ := strings.Cut(arg, "=")
		if !operandsOnly && flagName.MatchString(name) && !longHex.MatchString(name) && !opaqueName(name) {
			if !seen[name] && len(flags) < feedbackwire.MaxFlags {
				flags = append(flags, name)
				seen[name] = true
			}
			arg = value
		}
		for _, word := range strings.Fields(arg) {
			values[diagnosticWord(word)] = true
		}
	}
	return strings.Join(words, " "), flags, redactCause(cause, values)
}

func opaqueName(name string) bool {
	for _, part := range strings.FieldsFunc(name, func(r rune) bool { return r == '-' || r == '.' }) {
		if longToken.MatchString(part) {
			return true
		}
	}
	return false
}

// Arbitrary words can be single-label hosts, operands or opaque credentials.
// Retain only a small diagnostic vocabulary and normalize whitespace.
const diagnosticWords = " access already argument authentication bad broken cannot command connection denied directory error exists failed failure file flag found initialized internal invalid is missing network no not permission refused required requires reset status timed timeout unknown unrecoverable unsupported usage workspace "

func diagnosticWord(field string) string {
	return strings.ToLower(strings.Trim(field, "'\"`(),;<>:.!?"))
}

func redactCause(cause string, values map[string]bool) string {
	if len(cause) > feedbackwire.MaxCauseInput {
		cause = cause[:feedbackwire.MaxCauseInput]
	}
	var out []string
	credential := false
	for _, field := range strings.Fields(cause) {
		token := strings.Trim(field, "'\"`(),;<>")
		word := diagnosticWord(field)
		if credential {
			out = append(out, "<secret>")
			credential = false
			continue
		}
		switch {
		case word == "bearer" || word == "password" || word == "secret" || word == "token" || word == "authorization":
			out = append(out, "<secret>")
			credential = true
		case strings.Contains(token, "://"):
			out = append(out, "<url>")
		case strings.Contains(token, "@"):
			out = append(out, "<email>")
		case strings.ContainsAny(token, `/\`):
			out = append(out, "<path>")
		case longHex.MatchString(token) || longToken.MatchString(token):
			out = append(out, "<secret>")
		case isIP(token):
			out = append(out, "<ip>")
		case strings.Contains(word, "."):
			out = append(out, "<host>")
		case word != "" && !values[word] && strings.Contains(diagnosticWords, " "+word+" "):
			out = append(out, word)
		default:
			out = append(out, "<redacted>")
		}
	}
	return strings.Join(out, " ")
}

func isIP(token string) bool {
	token = strings.TrimSuffix(token, ".")
	if _, err := netip.ParseAddr(strings.Trim(token, "[]")); err == nil {
		return true
	}
	_, err := netip.ParseAddrPort(token)
	return err == nil
}
