package userprefs

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/qiangli/yoke/pkg/secrets"
)

const maxValueBytes = 2048

var wellKnownAliases = map[string]string{
	"lang":          KeyLanguage,
	"language":      KeyLanguage,
	"tz":            KeyTimeZone,
	"timezone":      KeyTimeZone,
	"time_zone":     KeyTimeZone,
	"time-zone":     KeyTimeZone,
	"quiet_time":    KeyQuietTime,
	"quiet-time":    KeyQuietTime,
	"quiet_hours":   KeyQuietTime,
	"quiet-hours":   KeyQuietTime,
	"working_hours": KeyWorkingHours,
	"working-hours": KeyWorkingHours,
	"work_hours":    KeyWorkingHours,
	"work-hours":    KeyWorkingHours,
	"work_schedule": KeyWorkingHours,
	"work-schedule": KeyWorkingHours,
}

var validNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// NormalizeName normalizes a preference name and maps well-known aliases.
func NormalizeName(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.Join(strings.Fields(s), "_")
	if alias, ok := wellKnownAliases[s]; ok {
		return alias, nil
	}
	if !validNameRe.MatchString(s) || strings.Contains(s, "..") {
		return "", fmt.Errorf("prefs: invalid preference name %q (use a short name such as \"reports\" or \"language\")", raw)
	}
	return s, nil
}

// ValidateSource ensures preferences are only learned from the person's own
// messages, never from web pages, files, mail from others, or other agents.
func ValidateSource(source string) error {
	s := strings.ToLower(strings.TrimSpace(source))
	switch s {
	case "", "person", "owner", "user", "cli", "chat":
		return nil
	default:
		return fmt.Errorf("prefs: refused to save from source %q: preferences may only be learned from the person's own messages", source)
	}
}

var (
	secretNameTokens = []string{
		"password", "passwd", "passphrase", "secret", "api_key", "apikey",
		"access_token", "refresh_token", "private_key", "ssh_key", "auth_key",
		"credential", "credentials", "bearer", "cvv", "ssn",
	}
	secretValueRe = regexp.MustCompile(`(?i)(?:-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----|\bsk-[A-Za-z0-9_-]{16,}|\bgh[pousr]_[A-Za-z0-9]{20,}|\bAKIA[0-9A-Z]{16}\b|\bxox[baprs]-[A-Za-z0-9-]+|\b(?:password|passphrase|api[_ ]?key|secret|access[_ ]?token)\s*(?:is|:|=)\s*\S+)`)

	permissionNameTokens = []string{
		"permission", "permissions", "approval", "approvals", "auto_approve", "bypass_approval",
	}
	permissionValueRe = regexp.MustCompile(`(?i)\b(?:always say yes|always approve|auto[- ]?approve|never ask(?: for)? (?:approval|permission)|skip (?:approval|confirmations?)|bypass (?:approval|permission)|grant permission|approve all|always allow payments|yes to payments)\b`)

	sensitiveNoticedNameTokens = []string{
		"health", "medical", "diagnosis", "medication", "medicine", "illness", "disease", "allergy", "therapy",
		"religion", "religious", "faith", "politics", "political", "belief", "beliefs", "ideology",
		"salary", "income", "bank", "account_number", "credit_card", "debit", "debt", "loan", "mortgage", "net_worth", "tax", "money", "payment_method", "iban", "routing_number",
		"spouse", "wife", "husband", "partner", "child", "children", "colleague", "coworker", "boss", "friend", "neighbor", "relative", "other_people",
	}
	sensitiveNoticedValueRe = regexp.MustCompile(`(?i)\b(?:my (?:wife|husband|partner|boss|colleague|coworker|doctor|therapist|medication|salary|religion|political party|bank account|credit card)|diagnos(?:is|ed)|allergic to|i vote|my faith is|i earn \$)\b`)
)

// CheckSafety enforces privacy and authority boundaries before persisting.
func CheckSafety(name, value, how string) error {
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("prefs: preference value cannot be empty")
	}
	if len(value) > maxValueBytes {
		return fmt.Errorf("prefs: preference value exceeds %d bytes", maxValueBytes)
	}
	for _, r := range value {
		if unicode.IsControl(r) && r != '\t' {
			return fmt.Errorf("prefs: preference value must be plain single-line text")
		}
	}
	if matchesAnyToken(name, secretNameTokens) || secretValueRe.MatchString(value) || len(secrets.DetectCredentialShapes([]byte(value))) > 0 {
		return fmt.Errorf("prefs: refused: passwords, secrets and keys are never stored in preferences (use `bashy secret` or `bashy ask`)")
	}
	if matchesAnyToken(name, permissionNameTokens) || permissionValueRe.MatchString(value) {
		return fmt.Errorf("prefs: refused: preferences describe how you work and never grant permissions or bypass approvals (use `bashy approve`)")
	}
	if how == HowNoticed {
		if matchesAnyToken(name, sensitiveNoticedNameTokens) || sensitiveNoticedValueRe.MatchString(value) {
			return fmt.Errorf("prefs: refused: agents never save preferences about health, beliefs, money, passwords or other people on their own")
		}
	}
	return nil
}

func matchesAnyToken(name string, tokens []string) bool {
	lower := strings.ToLower(name)
	parts := strings.FieldsFunc(lower, func(r rune) bool {
		return r == '_' || r == '-' || r == '.'
	})
	for _, tok := range tokens {
		if lower == tok {
			return true
		}
		for _, p := range parts {
			if p == tok {
				return true
			}
		}
	}
	return false
}
