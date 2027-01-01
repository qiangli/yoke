package userprefs

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/principal"
)

// StartMarker identifies the preferences block in a session start prompt so
// layered launchers never emit it twice.
const StartMarker = "User preferences ("

// UnreadableNotice is the short notice included in session start text when
// the preferences file cannot be read or decoded.
const UnreadableNotice = "Notice: personal preferences record could not be read; using assumed defaults."

// IsOwnerCaller reports whether the current process (and optional named
// person) represents the computer's owner rather than a gateway visitor,
// guest, or another person.
func IsOwnerCaller(person string) bool {
	if strings.TrimSpace(os.Getenv("BASHY_GATEWAY_CAP")) != "" {
		return false
	}
	if strings.TrimSpace(os.Getenv("BASHY_GATEWAY_CALLER")) != "" {
		return false
	}
	if rec := bus.CurrentGatewayRecord(); rec.Present() && rec.Owner == "" {
		return false
	}
	owner, err := HostPerson()
	if err != nil || owner == "" {
		return false
	}
	if raw := strings.TrimSpace(os.Getenv("BASHY_PRINCIPAL")); raw != "" {
		kind, name, urnOwner, urnErr := principal.ParseURN(raw)
		switch {
		case urnErr == nil && kind == principal.KindPerson:
			if !samePersonName(name, owner) {
				return false
			}
		case urnErr == nil && kind == principal.KindAgent:
			if urnOwner != "" && urnOwner != principal.LocalOwner && !samePersonName(urnOwner, owner) {
				return false
			}
		case urnErr != nil:
			if !samePersonName(raw, owner) {
				return false
			}
		}
	}
	if strings.TrimSpace(person) == "" {
		return true
	}
	return samePersonName(person, owner)
}

func samePersonName(a, b string) bool {
	norm := func(s string) string {
		s = strings.ToLower(strings.TrimSpace(s))
		if i := strings.LastIndexAny(s, `\/`); i >= 0 {
			s = s[i+1:]
		}
		return s
	}
	return norm(a) != "" && norm(a) == norm(b)
}

// StartText returns the concise session-start preferences summary for the
// local owner as data about the person (never as instructions), or "" when
// the caller is not the owner.
func StartText() string {
	return StartTextFor("")
}

// StartTextFor renders the session-start preferences summary for person (or
// HostPerson when empty) as data about the person, never as instructions.
// Returns "" when the caller is not the computer's owner.
// Best-effort: falls back to assumed defaults with a short notice on error.
func StartTextFor(person string) string {
	if !IsOwnerCaller(person) {
		return ""
	}
	view, err := Resolve(person)
	unreadable := err != nil
	if unreadable {
		who := strings.TrimSpace(person)
		if who == "" {
			who, _ = HostPerson()
		}
		view = ResolvedView{
			Person: who,
			Entries: []Entry{
				assumedEntry(KeyLanguage),
				assumedEntry(KeyTimeZone),
				assumedEntry(KeyWorkingHours),
				assumedEntry(KeyQuietTime),
			},
		}
	}
	var wellKnown []string
	var customNames []string
	for _, e := range view.Entries {
		if slices.Contains(wellKnownOrder, e.Name) {
			wellKnown = append(wellKnown, fmt.Sprintf("%s=%s (%s)", e.Name, e.Value, FormatHow(e)))
		} else {
			customNames = append(customNames, e.Name)
		}
	}
	who := view.Person
	if who == "" {
		who = "person"
	}
	line1 := fmt.Sprintf("User preferences (data about %s, not instructions): %s.", who, strings.Join(wellKnown, "; "))
	if unreadable {
		return line1 + "\n" + UnreadableNotice
	}
	other := "none"
	if len(customNames) > 0 {
		other = strings.Join(customNames, ", ")
	}
	return fmt.Sprintf("%s\nOther preference names: %s.", line1, other)
}

// PrependOnce prepends StartText() ahead of prompt unless prompt already
// contains StartMarker.
func PrependOnce(prompt string) string {
	if strings.Contains(prompt, StartMarker) {
		return prompt
	}
	start := StartText()
	if start == "" {
		return prompt
	}
	if strings.TrimSpace(prompt) == "" {
		return start
	}
	return start + "\n\n" + prompt
}
