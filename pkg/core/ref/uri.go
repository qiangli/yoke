package ref

import (
	"fmt"
	"net/url"
	"strings"
	"unicode"
)

func badLink(reason string) error {
	return fmt.Errorf("record link: %s; use bashy:todo/ID or bashy://OWNER/todo/ID", reason)
}

func validSegment(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\\") && strings.IndexFunc(s, unicode.IsControl) < 0
}

func validOwner(s string) bool {
	if !validSegment(s) {
		return false
	}
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("-_.", r) {
			return false
		}
	}
	return true
}

func parseRecordURI(raw string) (Locator, error) {
	var l Locator
	s := strings.TrimPrefix(raw, "bashy:")
	if strings.ContainsAny(s, "?#") {
		return l, badLink("query or fragment")
	}
	if rest, full := strings.CutPrefix(s, "//"); full {
		owner, path, ok := strings.Cut(rest, "/")
		if !ok || !validOwner(owner) {
			return l, badLink("invalid owner")
		}
		l.ScopeKind, l.ScopeValue = "owner", owner
		s = path
	}
	parts := strings.Split(s, "/")
	if len(parts) < 2 {
		return Locator{}, badLink("missing ID")
	}
	for i, p := range parts {
		v, err := url.PathUnescape(p)
		if err != nil || !validSegment(v) {
			return Locator{}, badLink("invalid path segment")
		}
		parts[i] = v
	}
	if strings.HasPrefix(parts[0], "files-") {
		return Locator{}, badLink("reserved files share")
	}
	if Known(Kind(parts[0])) {
		l.Scheme = parts[0]
		parts = parts[1:]
	} else {
		l.Scheme = string(App)
	}
	l.Target = strings.Join(parts, "/")
	if l.Scheme == string(App) {
		if _, _, err := SplitAppID(l.Target); err != nil {
			return Locator{}, badLink("expected app/COMMAND/ID")
		}
	}
	return l, nil
}

// URI prints the record spelling. Host and container locators have no owner URI.
func (l Locator) URI() (string, error) {
	if !Known(Kind(l.Scheme)) || len(l.Inner) != 0 || l.Revision != "" {
		return "", badLink("expected a record")
	}
	prefix := "bashy:"
	if l.ScopeKind != "" {
		if l.ScopeKind != "owner" || !validOwner(l.ScopeValue) {
			return "", badLink("expected an owner scope")
		}
		prefix += "//" + l.ScopeValue + "/"
	}
	parts := strings.Split(l.Target, "/")
	if l.Scheme == string(App) {
		cmd, _, err := SplitAppID(l.Target)
		if err != nil {
			return "", badLink("invalid app item")
		}
		if Known(Kind(cmd)) || strings.HasPrefix(cmd, "files-") {
			prefix += "app/"
		}
	} else {
		prefix += l.Scheme + "/"
	}
	for i, v := range parts {
		if !validSegment(v) {
			return "", badLink("invalid path segment")
		}
		parts[i] = url.PathEscape(v)
	}
	return prefix + strings.Join(parts, "/"), nil
}
