package userprefs

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/qiangli/yoke/pkg/secrets"
	"golang.org/x/text/language"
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

// Custom entry names: short, letters, digits, "_" and "-".
var validNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,47}$`)

// NormalizeName normalizes a preference name and maps well-known aliases.
func NormalizeName(raw string) (string, error) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	aliased := strings.Join(strings.Fields(trimmed), "_")
	if alias, ok := wellKnownAliases[aliased]; ok {
		return alias, nil
	}
	if !validNameRe.MatchString(trimmed) {
		return "", fmt.Errorf("prefs: invalid preference name %q (use a short name of letters, digits, '_' and '-', such as \"reports\" or \"commit_style\")", raw)
	}
	return trimmed, nil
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

var (
	languageTagRe = regexp.MustCompile(`^[A-Za-z]{2,3}(?:-[A-Za-z0-9]{2,8}){0,3}$`)
	timeZoneRe    = regexp.MustCompile(`^[A-Za-z0-9_+-]+(?:/[A-Za-z0-9_+-]+)*$`)
	timeRangeRe   = regexp.MustCompile(`(?:^|[\s,])(([01]?\d|2[0-3]):([0-5]\d)\s*(?:-|to)\s*([01]?\d|2[0-3]):([0-5]\d))(?:$|[\s,])`)
)

var knownLanguageNames = map[string]string{
	"arabic":     "Arabic",
	"bengali":    "Bengali",
	"cantonese":  "Cantonese",
	"chinese":    "Chinese",
	"czech":      "Czech",
	"danish":     "Danish",
	"dutch":      "Dutch",
	"english":    "English",
	"filipino":   "Filipino",
	"finnish":    "Finnish",
	"french":     "French",
	"german":     "German",
	"greek":      "Greek",
	"hebrew":     "Hebrew",
	"hindi":      "Hindi",
	"hungarian":  "Hungarian",
	"indonesian": "Indonesian",
	"italian":    "Italian",
	"japanese":   "Japanese",
	"korean":     "Korean",
	"malay":      "Malay",
	"mandarin":   "Mandarin",
	"norwegian":  "Norwegian",
	"persian":    "Persian",
	"polish":     "Polish",
	"portuguese": "Portuguese",
	"romanian":   "Romanian",
	"russian":    "Russian",
	"spanish":    "Spanish",
	"swahili":    "Swahili",
	"swedish":    "Swedish",
	"tagalog":    "Tagalog",
	"tamil":      "Tamil",
	"telugu":     "Telugu",
	"thai":       "Thai",
	"turkish":    "Turkish",
	"ukrainian":  "Ukrainian",
	"urdu":       "Urdu",
	"vietnamese": "Vietnamese",
}

func validateLanguage(val string) (string, error) {
	trimmed := strings.TrimSpace(val)
	if canon, ok := knownLanguageNames[strings.ToLower(trimmed)]; ok {
		return canon, nil
	}
	if languageTagRe.MatchString(trimmed) {
		tag, err := language.Parse(trimmed)
		if err == nil && tag != language.Und {
			return tag.String(), nil
		}
	}
	return "", fmt.Errorf("prefs: invalid language %q (expected a language tag such as \"en\" or \"en-US\", or a known language name such as \"English\")", val)
}

func validateTimeZone(val string) (string, error) {
	trimmed := strings.TrimSpace(val)
	if strings.EqualFold(trimmed, "auto") || strings.EqualFold(trimmed, "local") {
		return "", fmt.Errorf("prefs: invalid time_zone %q (expected an IANA time zone such as \"America/New_York\" or \"UTC\"; use `bashy prefs forget time_zone` to follow the computer)", val)
	}
	if !timeZoneRe.MatchString(trimmed) {
		return "", fmt.Errorf("prefs: invalid time_zone %q (expected an IANA time zone such as \"America/New_York\" or \"UTC\")", val)
	}
	loc, err := time.LoadLocation(trimmed)
	if err != nil || loc == nil || strings.EqualFold(loc.String(), "Local") {
		return "", fmt.Errorf("prefs: invalid time_zone %q (expected an IANA time zone such as \"America/New_York\" or \"UTC\")", val)
	}
	return loc.String(), nil
}

var weekdayLookup = map[string]time.Weekday{
	"sun": time.Sunday, "sunday": time.Sunday,
	"mon": time.Monday, "monday": time.Monday,
	"tue": time.Tuesday, "tues": time.Tuesday, "tuesday": time.Tuesday,
	"wed": time.Wednesday, "wednesday": time.Wednesday,
	"thu": time.Thursday, "thur": time.Thursday, "thurs": time.Thursday, "thursday": time.Thursday,
	"fri": time.Friday, "friday": time.Friday,
	"sat": time.Saturday, "saturday": time.Saturday,
}

var weekdayOrder = []time.Weekday{
	time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday, time.Saturday, time.Sunday,
}

var weekdayShort = map[time.Weekday]string{
	time.Sunday:    "Sun",
	time.Monday:    "Mon",
	time.Tuesday:   "Tue",
	time.Wednesday: "Wed",
	time.Thursday:  "Thu",
	time.Friday:    "Fri",
	time.Saturday:  "Sat",
}

func parseSchedule(val string) (start, end string, startMin, endMin int, days [7]bool, hasDays bool, canonical string, err error) {
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return "", "", 0, 0, days, false, "", fmt.Errorf("empty schedule")
	}
	locs := timeRangeRe.FindAllStringSubmatchIndex(trimmed, -1)
	if len(locs) != 1 {
		return "", "", 0, 0, days, false, "", fmt.Errorf("expected one HH:MM-HH:MM range")
	}
	m := locs[0]
	// Group 1 is the HH:MM-HH:MM substring without surrounding boundary whitespace/comma.
	rangeStart, rangeEnd := m[2], m[3]
	sH, _ := strconv.Atoi(trimmed[m[4]:m[5]])
	sM, _ := strconv.Atoi(trimmed[m[6]:m[7]])
	eH, _ := strconv.Atoi(trimmed[m[8]:m[9]])
	eM, _ := strconv.Atoi(trimmed[m[10]:m[11]])
	startMin = sH*60 + sM
	endMin = eH*60 + eM
	if startMin == endMin {
		return "", "", 0, 0, days, false, "", fmt.Errorf("start and end times must differ")
	}
	start = fmt.Sprintf("%02d:%02d", sH, sM)
	end = fmt.Sprintf("%02d:%02d", eH, eM)

	rest := strings.TrimSpace(trimmed[:rangeStart] + " " + trimmed[rangeEnd:])
	rest = strings.Trim(rest, ", ")
	days, hasDays, dayLabel, err := parseWeekdays(rest)
	if err != nil {
		return "", "", 0, 0, days, false, "", err
	}
	canonical = start + "-" + end
	if dayLabel != "" {
		canonical = dayLabel + " " + canonical
	}
	return start, end, startMin, endMin, days, hasDays, canonical, nil
}

func parseWeekdays(raw string) (days [7]bool, hasDays bool, canonical string, err error) {
	s := strings.TrimSpace(strings.Trim(raw, ", "))
	if s == "" {
		return days, false, "", nil
	}
	lower := strings.ToLower(strings.Join(strings.Fields(s), " "))
	switch lower {
	case "every day", "everyday", "daily", "all", "all days":
		return days, false, "", nil
	case "weekdays":
		for _, d := range []time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday} {
			days[d] = true
		}
		return days, true, "Mon-Fri", nil
	case "weekends":
		days[time.Saturday] = true
		days[time.Sunday] = true
		return days, true, "Sat,Sun", nil
	}

	parts := strings.Split(s, ",")
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			return days, false, "", fmt.Errorf("empty weekday token")
		}
		if err := parseWeekdayPart(&days, p); err != nil {
			return days, false, "", err
		}
	}
	return formatWeekdays(days)
}

func parseWeekdayPart(days *[7]bool, part string) error {
	norm := strings.ToLower(strings.Join(strings.Fields(part), " "))
	if d, ok := weekdayLookup[norm]; ok {
		days[d] = true
		return nil
	}
	var lhs, rhs string
	var isRange bool
	if a, b, ok := strings.Cut(norm, "-"); ok {
		lhs, rhs, isRange = strings.TrimSpace(a), strings.TrimSpace(b), true
	} else if a, b, ok := strings.Cut(norm, " to "); ok {
		lhs, rhs, isRange = strings.TrimSpace(a), strings.TrimSpace(b), true
	}
	if isRange {
		startD, ok1 := weekdayLookup[lhs]
		endD, ok2 := weekdayLookup[rhs]
		if !ok1 || !ok2 {
			return fmt.Errorf("invalid weekday range %q", part)
		}
		for cur := startD; ; cur = (cur + 1) % 7 {
			days[cur] = true
			if cur == endD {
				break
			}
		}
		return nil
	}
	return fmt.Errorf("invalid weekday %q", part)
}

func formatWeekdays(days [7]bool) ([7]bool, bool, string, error) {
	count := 0
	for _, b := range days {
		if b {
			count++
		}
	}
	if count == 0 {
		return days, false, "", fmt.Errorf("no weekdays selected")
	}
	if count == 7 {
		return [7]bool{}, false, "", nil
	}
	if days[time.Monday] && days[time.Tuesday] && days[time.Wednesday] && days[time.Thursday] && days[time.Friday] && !days[time.Saturday] && !days[time.Sunday] {
		return days, true, "Mon-Fri", nil
	}
	var names []string
	for _, d := range weekdayOrder {
		if days[d] {
			names = append(names, weekdayShort[d])
		}
	}
	return days, true, strings.Join(names, ","), nil
}
