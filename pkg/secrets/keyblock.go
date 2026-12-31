package secrets

import (
	"bytes"
	"unicode/utf8"
)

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

// controlReading says how much text a control character takes with it.
// Readers do not agree: a terminal takes a sequence as a whole and a string
// up to its end; a terminal that does not know the string, or a reader that
// only drops the control characters, shows what follows. A value is looked
// for under each reading, so that no reader can put together what was not
// found.
type controlReading uint8

const (
	readSequences controlReading = iota // a sequence as a whole, a string up to its end
	readOpeners                         // a sequence as a whole, of a string only its opener
	readBytes                           // the control characters themselves and nothing after them
)

// controlEnd returns the end of the control text that starts at i.
func controlEnd(b []byte, i int, how controlReading) int {
	end, kind := i+1, b[i]
	if kind == 0xc2 {
		end, kind = i+2, 0
		switch b[i+1] {
		case 0x9b:
			kind = '['
		case 0x90, 0x98, 0x9d, 0x9e, 0x9f:
			kind = ']'
		}
		if how == readBytes {
			return end
		}
	} else if kind != 0x1b || end >= len(b) || how == readBytes {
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
		if how == readOpeners {
			return end
		}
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

// plainControl reports control text that reads the same under every
// reading as far as a value goes: a single control character, or a colour
// or erase sequence in its common form, ESC [ digits m or K. Dropped as
// bytes it leaves "[", which is part of no value, and letters that begin
// none.
func plainControl(b []byte, i, end int) bool {
	if end-i == 1 || end-i == 2 && b[i] == 0xc2 {
		return true
	}
	if end-i < 3 || b[i] != 0x1b || b[i+1] != '[' || b[end-1] != 'm' && b[end-1] != 'K' {
		return false
	}
	for _, c := range b[i+2 : end-1] {
		if (c < '0' || c > '9') && c != ';' {
			return false
		}
	}
	return true
}

// controlCut says that removed bytes were taken out before plain[at].
type controlCut struct{ at, removed int }

// stripControl returns b without control text and where it was cut.
func stripControl(b []byte) ([]byte, []controlCut) {
	plain, cuts, _ := stripControlAs(b, readSequences)
	return plain, cuts
}

// stripControlAs strips under one reading. other reports control text that
// another reading takes differently in a way that matters for a value.
func stripControlAs(b []byte, how controlReading) (plain []byte, cuts []controlCut, other bool) {
	plain = make([]byte, 0, len(b))
	removed := 0
	for i := 0; i < len(b); {
		if !controlAt(b, i) {
			plain = append(plain, b[i])
			i++
			continue
		}
		end := controlEnd(b, i, how)
		other = other || !plainControl(b, i, end)
		removed += end - i
		i = end
		if n := len(cuts); n > 0 && cuts[n-1].at == len(plain) {
			cuts[n-1].removed = removed
		} else {
			cuts = append(cuts, controlCut{len(plain), removed})
		}
	}
	return plain, cuts, other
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

// reading is one way to read a text: its plain form, and how a span found
// there is placed in the text it was made from. The plain form is for
// finding only; what goes out is the text itself.
type reading struct {
	plain []byte
	cuts  []controlCut
	// units are the escapes of the text the plain form was made from, in
	// order: each stands for one character, and a span that touches one
	// takes it whole.
	units [][2]int
	// from is the reading whose plain form this one was made from; nil
	// when it was made from the text itself.
	from *reading
}

// place returns the span of the text for a span of the plain form.
func (r reading) place(start, end int) (int, int) {
	empty := end <= start
	if len(r.cuts) > 0 {
		start, end = seenThrough(r.cuts, start, end)
	}
	if n := len(r.units); n > 0 {
		// the last escape that begins at or before the position
		at := func(p int) (int, int) {
			lo, hi := 0, n
			for lo < hi {
				if mid := (lo + hi) / 2; r.units[mid][0] <= p {
					lo = mid + 1
				} else {
					hi = mid
				}
			}
			if lo == 0 {
				return p, p
			}
			return r.units[lo-1][0], r.units[lo-1][1]
		}
		if from, to := at(start); start < to {
			start = from
		}
		if _, to := at(end - 1); !empty && end < to {
			end = to
		}
		if empty {
			end = start
		}
	}
	if r.from != nil {
		return r.from.place(start, end)
	}
	return start, end
}

// readings returns the ways b is read. The first is the reading of a
// terminal, or b itself when it holds no control text; the others exist
// only where a reader could see something else: control text that readers
// take differently, and escapes of JSON or of an address.
func readings(b []byte) []reading {
	all := []reading{{plain: b}}
	if firstControl(b) >= 0 {
		plain, cuts, other := stripControlAs(b, readSequences)
		all[0] = reading{plain: plain, cuts: cuts}
		if other {
			for _, how := range []controlReading{readOpeners, readBytes} {
				plain, cuts, _ := stripControlAs(b, how)
				all = append(all, reading{plain: plain, cuts: cuts})
			}
		}
	}
	if plain, cuts, units := unescape(all[0].plain); units != nil {
		first := all[0]
		all = append(all, reading{plain: plain, cuts: cuts, units: units, from: &first})
	}
	return all
}

// unescape writes out the escapes of JSON (\u002d, \n, \") and of an
// address (%3D, and %253D for one escaped twice), so that a name, a
// separator or a prefix written with them is read as what it stands for.
// An escape of a line feed becomes a line feed; one of another control
// character, or of a carriage return, is left out. units is nil when the
// text holds no escape.
func unescape(b []byte) (plain []byte, cuts []controlCut, units [][2]int) {
	removed := 0
	last := 0 // b[:last] is written out
	for i := 0; i < len(b); {
		j := bytes.IndexAny(b[i:], "\\%")
		if j < 0 {
			break
		}
		i += j
		var out [4]byte
		n, size := escapeAt(b, i, out[:0])
		if size == 0 {
			i++
			continue
		}
		if plain == nil {
			plain = make([]byte, 0, len(b))
		}
		plain = append(plain, b[last:i]...)
		plain = append(plain, out[:n]...)
		removed += size - n
		cuts = append(cuts, controlCut{len(plain), removed})
		units = append(units, [2]int{i, i + size})
		i += size
		last = i
	}
	if units == nil {
		return b, nil, nil
	}
	return append(plain, b[last:]...), cuts, units
}

// escapeAt reads the escape at b[i]. It returns the bytes it stands for,
// appended to out, and its size in b; size 0 when there is no escape.
func escapeAt(b []byte, i int, out []byte) (n, size int) {
	var r rune
	switch {
	case b[i] == '%' && i+3 <= len(b) && hexDigits(b[i+1:i+3]):
		r, size = rune(unhex(b[i+1:i+3])), 3
		if r == '%' && i+5 <= len(b) && hexDigits(b[i+3:i+5]) {
			r, size = rune(unhex(b[i+3:i+5])), 5
		}
		if r >= 0x80 {
			return 0, 0 // a part of a character, not one
		}
	case b[i] != '\\' || i+1 >= len(b):
		return 0, 0
	case b[i+1] == 'u' && i+6 <= len(b) && hexDigits(b[i+2:i+6]):
		r, size = rune(unhex(b[i+2:i+6])), 6
		if r >= 0xd800 && r <= 0xdfff {
			return 0, 0 // half of a pair
		}
	case b[i+1] == 'n':
		r, size = '\n', 2
	case b[i+1] == 't':
		r, size = '\t', 2
	case b[i+1] == 'r':
		r, size = '\r', 2
	case b[i+1] == '"' || b[i+1] == '/' || b[i+1] == '\\':
		r, size = rune(b[i+1]), 2
	default:
		return 0, 0
	}
	if r != '\n' && r != '\t' && (r < 0x20 || r >= 0x7f && r <= 0x9f) {
		return 0, size
	}
	return utf8.EncodeRune(out[:4], r), size
}

func unhex(digits []byte) (v int) {
	for _, c := range digits {
		v <<= 4
		switch {
		case c >= 'a':
			v |= int(c-'a') + 10
		case c >= 'A':
			v |= int(c-'A') + 10
		default:
			v |= int(c - '0')
		}
	}
	return v
}

// text returns the length-giving text a reading places its spans in: the
// plain form of the reading it was made from, down to the text itself.
// Only its length and its line ends are read, and only for a span that
// could not be placed.
func (r reading) text() []byte {
	if r.from != nil {
		return r.from.text()
	}
	if len(r.cuts) == 0 {
		return r.plain
	}
	return nil
}
