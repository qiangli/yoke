package secrets

import "bytes"

// Key material and terminal control text, for the credential shapes.
//
// A private key is more than its first line. The shape "private-key" covers
// the header and the body below it; "key-or-encoded-block" covers two or more
// lines in a row that look like the body of a key when no header came with
// them: a key cut by a limit, or a few lines from its middle shown as the
// context of a change. A line may carry the marks a patch or an indented
// message puts in front of it.
//
// What else has that form is masked too, and named honestly: the body of a
// public certificate, and a picture or archive written out in base64. For
// that reason a place whose text stays at the machine (shell output, a log,
// a note) says so with SetLocal and keeps lines without a header; every
// other caller, and so every answer that leaves the machine, masks them.
// What stays readable under the rule: one long line (a checksum in a lock file, a key in
// authorized_keys form), lines of digits and one case of letters (a list of
// hashes in hex), and lines that each end in "=" (a list of digests).

const (
	// keyLineMin is the shortest line taken for key material without a
	// header above it. PEM lines are 64 or 76 characters, OpenSSH 70.
	keyLineMin = 40
	// keyHeaderFields bounds the "Name: value" lines an encrypted or armored
	// key puts between its header and its body.
	keyHeaderFields = 6
)

var base64Byte = func() (t [256]bool) {
	for c := 'a'; c <= 'z'; c++ {
		t[c], t[c-'a'+'A'] = true, true
	}
	for c := '0'; c <= '9'; c++ {
		t[c] = true
	}
	t['+'], t['/'], t['='] = true, true, true
	return
}()

// keyLine is one line read as possible key material.
type keyLine struct {
	start, end int  // the text after the marks in front, without trailing blanks
	next       int  // start of the following line, len(b) at the end
	encoded    bool // one character or more, base64 only
	full       bool // encoded, keyLineMin or longer, both cases of letters
	padded     bool // ends in "=": only the last line of a block does
	// what tells encoded bytes from a list of long names or folders
	slashes int
	mixed   bool // a digit or a plus sign
}

func readKeyLine(b []byte, pos int) keyLine {
	l := keyLine{next: len(b)}
	end := len(b)
	if i := bytes.IndexByte(b[pos:], '\n'); i >= 0 {
		end, l.next = pos+i, pos+i+1
	}
	for pos < end && (b[pos] == ' ' || b[pos] == '\t' || b[pos] == '+' || b[pos] == '-') {
		pos++
	}
	for end > pos && (b[end-1] == ' ' || b[end-1] == '\t') {
		end--
	}
	l.start, l.end = pos, end
	if pos == end {
		return l
	}
	upper, lower := false, false
	for _, c := range b[pos:end] {
		if !base64Byte[c] {
			return l
		}
		upper = upper || c >= 'A' && c <= 'Z'
		lower = lower || c >= 'a' && c <= 'z'
		l.mixed = l.mixed || c >= '0' && c <= '9' || c == '+'
		if c == '/' {
			l.slashes++
		}
	}
	l.encoded = true
	l.padded = b[end-1] == '='
	l.full = end-pos >= keyLineMin && upper && lower
	return l
}

// keyBlockShapes finds key material that stands without a header.
func keyBlockShapes(b []byte) []ShapeMatch {
	var found []ShapeMatch
	for pos := 0; pos < len(b); {
		first := readKeyLine(b, pos)
		if !first.full {
			pos = first.next
			continue
		}
		last, lines := first, 1
		size, slashes, mixed := first.end-first.start, first.slashes, first.mixed
		for !last.padded && last.next < len(b) {
			l := readKeyLine(b, last.next)
			if !l.full {
				break
			}
			last, lines = l, lines+1
			size, slashes, mixed = size+l.end-l.start, slashes+l.slashes, mixed || l.mixed
		}
		pos = last.next
		// Encoded bytes hold a slash in one character of 64 and soon a digit;
		// folders and long names in a list do not.
		if lines < 2 || !mixed || slashes*20 > size {
			continue
		}
		// The short last line of a key belongs to it when it can be nothing
		// else: it is padded, the footer comes next, or the text ends in it.
		if !last.padded && last.next < len(b) {
			if tail := readKeyLine(b, last.next); tail.encoded && !tail.full {
				cut := tail.next == len(b) && b[len(b)-1] != '\n'
				if tail.padded || cut || keyFooter(b, tail.next) {
					last, pos = tail, tail.next
				}
			}
		}
		found = append(found, ShapeMatch{Kind: "key-or-encoded-block", Offset: first.start, Length: last.end - first.start, block: true})
	}
	return found
}

// keyFooter reports a line such as "-----END CERTIFICATE-----" at pos,
// behind the marks a patch may put in front of it.
func keyFooter(b []byte, pos int) bool {
	for pos < len(b) && (b[pos] == ' ' || b[pos] == '\t' || b[pos] == '+') {
		pos++
	}
	return bytes.HasPrefix(b[pos:], []byte("-----END ")) || bytes.HasPrefix(b[pos:], []byte("------END "))
}

// keyBodyEnd returns where the body under a private key header ends: the
// header itself when no body follows. The footer line is left to be read.
func keyBodyEnd(b []byte, headerEnd int) int {
	end := headerEnd
	// A key kept in one line of JSON carries its line ends as "\n".
	for end < len(b) {
		if base64Byte[b[end]] {
			end++
		} else if b[end] == '\\' && end+1 < len(b) && (b[end+1] == 'n' || b[end+1] == 'r') {
			end += 2
		} else {
			break
		}
	}
	rest := readKeyLine(b, end)
	if rest.start != rest.end || rest.next >= len(b) && (end == len(b) || b[len(b)-1] != '\n') {
		return end
	}
	pos := rest.next
	for fields := 0; fields < keyHeaderFields && pos < len(b); fields++ {
		l := readKeyLine(b, pos)
		if l.encoded || !keyHeaderField(b[l.start:l.end]) {
			break
		}
		end, pos = l.end, l.next
		if blank := readKeyLine(b, pos); pos < len(b) && blank.start == blank.end {
			pos = blank.next
		}
	}
	for pos < len(b) {
		l := readKeyLine(b, pos)
		if !l.encoded {
			break
		}
		end, pos = l.end, l.next
	}
	return end
}

// keyHeaderField reports a line such as "Proc-Type: 4,ENCRYPTED".
func keyHeaderField(line []byte) bool {
	name, _, ok := bytes.Cut(line, []byte(": "))
	if !ok || len(name) == 0 {
		return false
	}
	for _, c := range name {
		if !asciiAlphaNum(c) && c != '-' {
			return false
		}
	}
	return true
}

// keyContinuation is used by a writer whose last output ended inside a
// masked key. It returns how much of the next text still belongs to that
// key, and whether the text after that has to wait: a line is judged when it
// is complete, and a short one when the line after it is known. At the end
// of the output (final) nothing waits; a line cut there belongs to the key.
func keyContinuation(b []byte, final bool) (end int, wait bool) {
	for pos := 0; pos < len(b); {
		l := readKeyLine(b, pos)
		complete := l.next < len(b) || b[len(b)-1] == '\n'
		switch {
		case !complete && (l.encoded || l.start == l.end):
			if final || len(b)-pos > maxShapeMatchLen {
				return len(b), !final
			}
			return end, true
		case !l.encoded:
			if pos == 0 && l.start == l.end {
				pos = l.next // the line end the last write stopped before
				continue
			}
			return end, false
		case l.end-l.start >= keyLineMin || pos == 0 && b[0] != '\n':
			// a whole line of the key, or the rest of the line the last
			// write stopped in
			end, pos = l.end, l.next
		case l.padded || keyFooter(b, l.next) && l.next < len(b):
			return l.end, false
		default:
			return end, l.next >= len(b) && !final
		}
	}
	return end, !final
}

// StripControl removes terminal control text from s: escape sequences as a
// whole, and single control characters other than line feed and tab. Text
// that somebody reads away from the terminal is stripped before it is
// masked, so that a colour code cannot divide a credential.
func StripControl(s string) string {
	if firstControl([]byte(s)) < 0 {
		return s
	}
	plain, _ := stripControl([]byte(s))
	return string(plain)
}

func controlAt(b []byte, i int) bool {
	c := b[i]
	return c < 0x20 && c != '\n' && c != '\t' || c == 0x7f ||
		c == 0xc2 && i+1 < len(b) && b[i+1] >= 0x80 && b[i+1] <= 0x9f
}

func firstControl(b []byte) int {
	for i := range b {
		if controlAt(b, i) {
			return i
		}
	}
	return -1
}

// controlEnd returns the end of the control text that starts at i.
func controlEnd(b []byte, i int) int {
	end, kind := i+1, b[i]
	if kind == 0xc2 {
		end, kind = i+2, 0
		switch b[i+1] {
		case 0x9b:
			kind = '['
		case 0x90, 0x98, 0x9d, 0x9e, 0x9f:
			kind = ']'
		}
	} else if kind != 0x1b || end >= len(b) {
		return end
	} else {
		kind = b[end]
		end++
	}
	switch kind {
	case 0:
	case '[': // parameters, then one final character
		for end < len(b) && b[end] >= 0x20 && b[end] <= 0x3f {
			end++
		}
		if end < len(b) && b[end] >= 0x40 && b[end] <= 0x7e {
			end++
		}
	case ']', 'P', 'X', '^', '_': // a string, closed by BEL or ESC \ in its line
		for end < len(b) && b[end] != '\n' {
			if b[end] == 0x07 {
				return end + 1
			}
			if b[end] == 0x1b {
				if end+1 < len(b) && b[end+1] == '\\' {
					return end + 2
				}
				return end
			}
			end++
		}
	default: // a short sequence such as ESC ( B
		for kind >= 0x20 && kind <= 0x2f && end < len(b) {
			kind = b[end]
			end++
		}
		if kind < 0x20 || kind > 0x7e {
			return end - 1
		}
	}
	return end
}

// controlCut says that removed bytes were taken out before plain[at].
type controlCut struct{ at, removed int }

// stripControl returns b without control text and where it was cut.
func stripControl(b []byte) ([]byte, []controlCut) {
	plain := make([]byte, 0, len(b))
	var cuts []controlCut
	removed := 0
	for i := 0; i < len(b); {
		if !controlAt(b, i) {
			plain = append(plain, b[i])
			i++
			continue
		}
		end := controlEnd(b, i)
		removed += end - i
		i = end
		if n := len(cuts); n > 0 && cuts[n-1].at == len(plain) {
			cuts[n-1].removed = removed
		} else {
			cuts = append(cuts, controlCut{len(plain), removed})
		}
	}
	return plain, cuts
}

// seenThrough maps a span found in stripped text back to the text it was
// stripped from. Control text inside the span belongs to it; control text
// before and after does not.
func seenThrough(cuts []controlCut, start, end int) (int, int) {
	at := func(p int) int {
		lo, hi := 0, len(cuts)
		for lo < hi {
			if mid := (lo + hi) / 2; cuts[mid].at <= p {
				lo = mid + 1
			} else {
				hi = mid
			}
		}
		if lo == 0 {
			return p
		}
		return p + cuts[lo-1].removed
	}
	if end <= start {
		return at(start), at(start)
	}
	return at(start), at(end-1) + 1
}
