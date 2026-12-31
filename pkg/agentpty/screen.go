package agentpty

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/width"
)

// WaitScreen draws the end of a capture on a terminal of the recorded size
// and returns the rows a person sees. Claude Code changes single characters
// in place, a countdown among them, so the raw bytes of a waiting question
// end in loose digits and the question itself is far above them.
//
// Output that never moves the cursor is its own screen, and a capture of
// unknown size cannot be drawn: both come back unchanged.
func WaitScreen(tail string, cols, rows int) string {
	if cols <= 0 || rows <= 0 || cols > 500 || rows > 200 || !strings.Contains(tail, "\x1b[") {
		return tail
	}
	s := &screenGrid{cols: cols, rows: rows, bottom: rows - 1, y: rows - 1, cells: make([][]rune, rows), used: make([]bool, rows)}
	for i := range s.cells {
		s.cells[i] = s.blank()
	}
	// A capture longer than the tail is cut anywhere, even inside an update.
	// The rest of that update has no known place: start at the first position
	// that is given outright, unless that would skip much of the tail.
	from := 0
	if at := cursorRow.FindStringIndex(tail); at != nil && len(tail) >= waitTailCap && at[0] < waitTailCap/4 {
		from = at[0]
	}
	s.draw(tail[from:])
	if !s.moved {
		return tail
	}
	out := make([]string, rows)
	for i, row := range s.cells {
		out[i] = strings.TrimRight(strings.ReplaceAll(string(row), "\x00", ""), " ")
	}
	return strings.Join(out, "\n")
}

// screenGrid holds the characters of one screen. Colours are dropped. A cell
// of 0 is the second half of a wide character.
type screenGrid struct {
	cells       [][]rune
	used        []bool // rows that may hold a character; the others are blank
	cols, rows  int
	x, y        int
	top, bottom int // scroll region
	sx, sy      int // saved cursor
	moved       bool
}

func (s *screenGrid) blank() []rune { return []rune(strings.Repeat(" ", s.cols)) }

func (s *screenGrid) at(y, x int) {
	s.y, s.x = min(max(y, 0), s.rows-1), min(max(x, 0), s.cols-1)
}

// shift moves the rows from..bottom up by n (down when n is negative). One
// call costs one pass over the region, whatever n is.
func (s *screenGrid) shift(from, n int) {
	size := s.bottom - from + 1
	if size <= 0 || n == 0 {
		return
	}
	n = min(max(n, -size), size)
	cells, used := s.cells[from:s.bottom+1], s.used[from:s.bottom+1]
	cut := n
	if n < 0 {
		cut = size + n
	}
	copy(cells, append(append([][]rune{}, cells[cut:]...), cells[:cut]...))
	copy(used, append(append([]bool{}, used[cut:]...), used[:cut]...))
	if n > 0 {
		from = s.bottom + 1 - n
	}
	for y := from; y < from+max(n, -n); y++ {
		s.erase(y, 0, s.cols)
	}
}

func (s *screenGrid) lineFeed() {
	if s.y == s.bottom {
		s.shift(s.top, 1)
	} else {
		s.at(s.y+1, s.x)
	}
}

func (s *screenGrid) put(r rune) {
	w := 1
	if unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf) {
		return
	}
	if k := width.LookupRune(r).Kind(); k == width.EastAsianWide || k == width.EastAsianFullwidth {
		w = 2
	}
	if s.x+w > s.cols {
		s.x = 0
		s.lineFeed()
	}
	if s.x+w > s.cols {
		return
	}
	s.cells[s.y][s.x], s.used[s.y] = r, true
	if w == 2 {
		s.cells[s.y][s.x+1] = 0
	}
	s.x += w
}

func (s *screenGrid) erase(y, from, to int) {
	if !s.used[y] {
		return
	}
	for x := max(from, 0); x < min(to, s.cols); x++ {
		s.cells[y][x] = ' '
	}
	if from <= 0 && to >= s.cols {
		s.used[y] = false
	}
}

func (s *screenGrid) draw(b string) {
	for i := 0; i < len(b); {
		if b[i] != 0x1b {
			r, n := utf8.DecodeRuneInString(b[i:])
			i += n
			switch {
			case r == '\r':
				s.x = 0
			case r == '\n':
				s.lineFeed()
			case r == '\b':
				s.at(s.y, s.x-1)
			case r == '\t':
				s.at(s.y, (s.x/8+1)*8)
			case r >= ' ' && r != 0x7f && r != utf8.RuneError:
				s.put(r)
			}
			continue
		}
		i++
		if i == len(b) {
			return
		}
		c := b[i]
		i++
		switch c {
		case '[':
			from := i
			for i < len(b) && (b[i] < 0x40 || b[i] > 0x7e) {
				i++
			}
			if i == len(b) {
				return // cut off: the rest is not here yet
			}
			s.csi(b[from:i], b[i])
			i++
		case ']', 'P', '_', '^', 'X': // a string for the terminal, not the screen
			for i < len(b) && b[i] != 0x07 && b[i] != 0x1b {
				i++
			}
			if i < len(b) && b[i] == 0x07 {
				i++
			} // ESC \ is read as the next, empty sequence
		case '(', ')':
			i++
		case '7':
			s.sx, s.sy = s.x, s.y
		case '8':
			s.at(s.sy, s.sx)
		case 'M':
			if s.y == s.top {
				s.shift(s.top, -1)
			} else {
				s.at(s.y-1, s.x)
			}
		}
	}
}

func (s *screenGrid) csi(params string, final byte) {
	if params != "" && params[0] >= '<' { // private modes change no text
		return
	}
	var p [2]int
	for i, f := range strings.SplitN(params, ";", 3) {
		if i < len(p) {
			p[i], _ = strconv.Atoi(f)
		}
	}
	n := min(max(p[0], 1), max(s.cols, s.rows))
	if strings.IndexByte("ABCDEFGHfdJKLMPSTX@r", final) >= 0 {
		s.moved = true
	}
	switch final {
	case 'A':
		s.at(s.y-n, s.x)
	case 'B':
		s.at(s.y+n, s.x)
	case 'C':
		s.at(s.y, s.x+n)
	case 'D':
		s.at(s.y, s.x-n)
	case 'E':
		s.at(s.y+n, 0)
	case 'F':
		s.at(s.y-n, 0)
	case 'G':
		s.at(s.y, n-1)
	case 'd':
		s.at(n-1, s.x)
	case 'H', 'f':
		s.at(n-1, max(p[1], 1)-1)
	case 's':
		s.sx, s.sy = s.x, s.y
	case 'u':
		s.at(s.sy, s.sx)
	case 'J', 'K':
		from, to := s.x, s.cols
		if p[0] == 1 {
			from, to = 0, s.x+1
		} else if p[0] >= 2 {
			from = 0
		}
		s.erase(s.y, from, to)
		if final == 'J' {
			for y := range s.cells {
				if p[0] >= 2 || p[0] == 0 && y > s.y || p[0] == 1 && y < s.y {
					s.erase(y, 0, s.cols)
				}
			}
		}
	case 'X':
		s.erase(s.y, s.x, s.x+n)
	case 'P', '@': // delete or insert characters in the row
		row := s.cells[s.y]
		n = min(n, s.cols-s.x)
		if final == 'P' {
			copy(row[s.x:], row[s.x+n:])
			s.erase(s.y, s.cols-n, s.cols)
		} else {
			copy(row[s.x+n:], row[s.x:])
			s.erase(s.y, s.x, s.x+n)
		}
	case 'L', 'M':
		if s.y >= s.top && s.y <= s.bottom {
			if final == 'L' {
				n = -n
			}
			s.shift(s.y, n)
		}
	case 'S':
		s.shift(s.top, n)
	case 'T':
		s.shift(s.top, -n)
	case 'r':
		s.top, s.bottom = 0, s.rows-1
		if p[1] > p[0] && p[1] <= s.rows {
			s.top, s.bottom = max(p[0], 1)-1, p[1]-1
		}
		s.at(0, 0)
	}
}
