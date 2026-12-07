package bus

import (
	"regexp"
	"sort"
)

// LeakReport says that a post carried a known secret value. It names the
// secrets by their registered names and never carries a value.
type LeakReport struct {
	Surface string   // where it was caught, e.g. "board"
	From    string   // the sender
	To      string   // the addressee, empty for a post to everyone
	PostID  string   // the stored board post, if available
	Names   []string // registered names of the masked values, sorted
}

// LeakReporter, when set, receives one report per body that carried a known
// secret value. The host wires it to the sender's chain of command. Board
// reports run after storage, outside the board lock. Cross-host reports run
// in line before the send returns; sends may be concurrent, so the reporter
// must support concurrent calls.
var LeakReporter func(LeakReport)

var redactedMarker = regexp.MustCompile(`\[redacted:([^\]\s]+)\]`)

// maskKnownSecrets masks vault-known and host-registered secret VALUES in a
// post body and returns the names of what it masked. Values, not shapes, for
// the reason RedactCrossHostBody gives: a credential-shaped word in a
// member's own text must not be rewritten, and must not raise an alert.
//
// The board is the single place every local post is written, and every agent
// on the host can read its file directly, so a value that reaches it has left
// its holder even though bashy masks it again on display.
func maskKnownSecrets(body string) (string, []string) {
	masked := RedactCrossHostBody(body)
	if masked == body {
		return body, nil
	}
	had := map[string]int{}
	for _, m := range redactedMarker.FindAllStringSubmatch(body, -1) {
		had[m[1]]++
	}
	seen := map[string]int{}
	for _, m := range redactedMarker.FindAllStringSubmatch(masked, -1) {
		seen[m[1]]++
	}
	var names []string
	for name, n := range seen {
		if n > had[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		// Masked, but no marker says by which name: still a leak.
		names = []string{"a registered secret"}
	}
	return masked, names
}
