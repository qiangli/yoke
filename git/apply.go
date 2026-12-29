package git

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type applyOp struct {
	kind byte // ' ', '-', '+'
	line string
}

type applyHunk struct {
	oldStart int
	oldCount int
	newCount int
	newStart int
	ops      []applyOp
	// noNewlineNew records a "\ No newline" marker after a '+' line:
	// the result file must not end with a newline.
	noNewlineNew bool
	noNewlineOld bool
}

type applyFile struct {
	oldPath               string // "" = create
	newPath               string // "" = delete
	indexMode             string
	oldHash               string
	newHash               string
	hunks                 []applyHunk
	special               bool // a symlink or submodule, not a plain file
	oldMode               string
	newMode               string
	binary                bool
	blocks                []applyBinaryBlock
	copyFile, traditional bool
}

var specialMode = regexp.MustCompile(`^(?:(?:new|deleted) file mode|index [0-9a-f]+\.\.[0-9a-f]+) 1[26]0000$`)

func parseApplyPatch(text string, strip int) ([]applyFile, error) {
	var files []applyFile
	var cur *applyFile
	var fallback, oldMode, newMode string
	var renameFrom, renameTo bool
	var isNew, isDel, binary bool
	// A section must describe a content change or a complete metadata change.
	flushFile := func(line int) error {
		if cur == nil {
			return nil
		}
		if renameFrom != renameTo || isNew && isDel {
			return fmt.Errorf("error: git diff header lacks filename information (line %d)", line)
		}
		if len(cur.hunks) == 0 && !binary && !renameFrom && oldMode == "" && newMode == "" {
			return corruptPatch(line)
		}
		if !isNew && !isDel && (oldMode == "") != (newMode == "") {
			return corruptPatch(line)
		}
		cur.binary = binary
		if cur.oldPath == "" && cur.newPath == "" && !isNew && !isDel {
			cur.oldPath, cur.newPath = fallback, fallback
		}
		if (cur.oldPath == "") != isNew || (cur.newPath == "") != isDel {
			return fmt.Errorf("error: git diff header lacks filename information (line %d)", line)
		}
		if oldMode != "" || newMode != "" {
			cur.oldMode, cur.newMode = oldMode, newMode
			if oldMode != "" && newMode != "" {
				if parseApplyMode(oldMode) == 0 || parseApplyMode(newMode) == 0 {
					return ErrUnsupported
				}
			}
		}
		files = append(files, *cur)
		cur = nil
		return nil
	}
	resetSection := func() {
		isNew, isDel = false, false
		renameFrom, renameTo = false, false
		fallback = ""
		oldMode, newMode = "", ""
		binary = false
	}
	setName := func(dest *string, raw, side string, count, line int) error {
		name := stripApplyComponents(raw, count)
		if cur.traditional && count == 1 && !strings.Contains(raw, "/") {
			name = raw
		}
		if name == "" {
			return fmt.Errorf("error: git diff header lacks filename information (line %d)", line)
		}
		if *dest != "" && *dest != name {
			return fmt.Errorf("error: invalid path %q: inconsistent %s filename at line %d (was %q)", name, side, line, *dest)
		}
		*dest = name
		return nil
	}
	lines := strings.Split(text, "\n")
	between := true // before the first file, and after a finished one
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		// A section ends at the first line that cannot belong to it. From there
		// on everything is the text of a mail or a log, until the next file
		// starts. A hunk in that text means that the counts of the hunk before
		// it are wrong: applying the rest would drop lines without a word.
		starts := startsPatchFile(lines, i)
		if cur != nil && !starts && !strings.HasPrefix(line, "@@ -") && (len(cur.hunks) > 0 || !patchHeaderLine(line)) {
			between = true
		}
		if between {
			if applyRanges.MatchString(line) {
				return nil, fmt.Errorf("error: patch fragment without header at line %d: %s", i+1, line)
			}
			if !starts {
				continue
			}
			between = false
			if err := flushFile(i + 1); err != nil {
				return nil, err
			}
		}
		if i == len(lines)-1 && line != "" {
			if strings.HasPrefix(line, "@@") || strings.HasPrefix(line, "diff --git") || strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ ") {
				return nil, corruptPatch(i + 1)
			}
			break
		}
		switch {
		case strings.HasPrefix(line, "diff --git "):
			if err := flushFile(i + 1); err != nil {
				return nil, err
			}
			cur = &applyFile{}
			resetSection()
			left, right := diffNames(line[len("diff --git "):])
			// Only matching names supply a default. A creation or deletion
			// mode consumes it immediately, before the ---/+++ pair.
			if name := stripApplyComponents(left, strip); name == stripApplyComponents(right, strip) {
				fallback = name
			}
		case strings.HasPrefix(line, "--- "):
			if i+1 >= len(lines) || !strings.HasPrefix(lines[i+1], "+++ ") {
				return nil, corruptPatch(i + 2)
			}
			if cur == nil || len(cur.hunks) > 0 {
				if err := flushFile(i + 1); err != nil {
					return nil, err
				}
				cur = &applyFile{traditional: true}
				resetSection()
			}
			raw := patchName(line[4:])
			if raw == "/dev/null" || cur.traditional && epochHeader(line) {
				isNew = true
			} else if err := setName(&cur.oldPath, raw, "old", strip, i+1); err != nil {
				return nil, err
			}

		case strings.HasPrefix(line, "+++ "):
			if i == 0 || !strings.HasPrefix(lines[i-1], "--- ") {
				return nil, corruptPatch(i + 1)
			}
			raw := patchName(line[4:])
			if raw == "/dev/null" || cur.traditional && epochHeader(line) {
				isDel = true
			} else if err := setName(&cur.newPath, raw, "new", strip, i+1); err != nil {
				return nil, err
			}
		case strings.HasPrefix(line, "copy from "), strings.HasPrefix(line, "rename from "):
			cur.copyFile = strings.HasPrefix(line, "copy ")
			renameFrom = true
			_, raw, _ := strings.Cut(line, " from ")
			if err := setName(&cur.oldPath, patchName(raw), "old", max(0, strip-1), i+1); err != nil {
				return nil, err
			}
		case strings.HasPrefix(line, "copy to "), strings.HasPrefix(line, "rename to "):
			renameTo = true
			_, raw, _ := strings.Cut(line, " to ")
			if err := setName(&cur.newPath, patchName(raw), "new", max(0, strip-1), i+1); err != nil {
				return nil, err
			}
		case strings.HasPrefix(line, "old mode"):
			oldMode = strings.TrimSpace(strings.TrimPrefix(line, "old mode"))
		case strings.HasPrefix(line, "new mode"):
			newMode = strings.TrimSpace(strings.TrimPrefix(line, "new mode"))
		case strings.HasPrefix(line, "new file mode "):
			if cur.newPath == "" {
				cur.newPath = fallback
			}
			isNew = true
			newMode = strings.TrimPrefix(line, "new file mode ")
			if newMode == "120000" {
				cur.special = true
			}
		case strings.HasPrefix(line, "deleted file mode "):
			if cur.oldPath == "" {
				cur.oldPath = fallback
			}
			isDel = true
			oldMode = strings.TrimPrefix(line, "deleted file mode ")
			if oldMode == "120000" {
				cur.special = true
			}
		case strings.HasPrefix(line, "index "):
			if pair, mode, ok := strings.Cut(strings.TrimPrefix(line, "index "), " "); ok {
				cur.indexMode = mode
				cur.special = cur.special || specialMode.MatchString(line)
				cur.oldHash, cur.newHash, _ = strings.Cut(pair, "..")
			} else {
				cur.oldHash, cur.newHash, _ = strings.Cut(strings.TrimPrefix(line, "index "), "..")
			}
		case strings.HasPrefix(line, "new file mode") || strings.HasPrefix(line, "deleted file mode") || strings.HasPrefix(line, "index ") || strings.HasPrefix(line, "similarity ") || strings.HasPrefix(line, "dissimilarity "):
			// Informational only.
		case strings.HasPrefix(line, "Binary files ") || strings.HasPrefix(line, "GIT binary patch"):
			binary, between = true, true
			if line == "GIT binary patch" {
				blocks, end, e := readApplyBinary(lines, i)
				if e != nil {
					return nil, e
				}
				cur.blocks = blocks
				i = end
			}
		case strings.HasPrefix(line, "@@"):
			m := applyRanges.FindStringSubmatch(line)
			if m == nil {
				return nil, corruptPatch(i + 1)
			}
			var h applyHunk
			for n, dest := range []*int{&h.oldStart, &h.oldCount, &h.newStart, &h.newCount} {
				if m[n+1] == "" {
					*dest = 1
					continue
				}
				v, e := strconv.Atoi(m[n+1])
				if e != nil {
					return nil, corruptPatch(i + 1)
				}
				*dest = v
			}
			old, next := h.oldCount, h.newCount
			for old > 0 || next > 0 {
				i++
				if i >= len(lines)-1 {
					return nil, corruptPatch(i + 1)
				}
				body := lines[i]
				if body == "" {
					body = " "
				}
				switch body[0] {
				case ' ':
					old--
					next--
				case '-':
					old--
				case '+':
					next--
				default:
					return nil, corruptPatch(i + 1)
				}
				if old < 0 || next < 0 {
					return nil, corruptPatch(i + 1)
				}
				h.ops = append(h.ops, applyOp{body[0], body[1:]})
				if i+1 < len(lines) && lines[i+1] == "\\ No newline at end of file" {
					i++
					if body[0] != '-' {
						h.noNewlineNew = true
					}
					if body[0] != '+' {
						h.noNewlineOld = true
					}
				}
			}
			if !slices.ContainsFunc(h.ops, func(op applyOp) bool { return op.kind != ' ' }) {
				return nil, corruptPatch(i + 1)
			}
			cur.hunks = append(cur.hunks, h)
		}
	}
	if err := flushFile(len(lines)); err != nil {
		return nil, err
	}
	return files, nil
}

// startsPatchFile reports whether a new file section begins at line i. Without
// "diff --git" git wants all three lines, because a mail may well contain "--- ".
func startsPatchFile(lines []string, i int) bool {
	return strings.HasPrefix(lines[i], "diff --git ") || i+2 < len(lines) &&
		strings.HasPrefix(lines[i], "--- ") && strings.HasPrefix(lines[i+1], "+++ ") && strings.HasPrefix(lines[i+2], "@@ -")
}

func patchHeaderLine(line string) bool {
	return slices.ContainsFunc([]string{"--- ", "+++ ", "index ", "old mode ", "new mode ", "new file mode ", "deleted file mode ",
		"copy from ", "copy to ", "rename from ", "rename to ", "similarity ", "dissimilarity ", "Binary files ", "GIT binary patch"},
		func(p string) bool { return strings.HasPrefix(line, p) })
}

var applyRanges = regexp.MustCompile(`^@@ -([0-9]+)(?:,([0-9]+))? \+([0-9]+)(?:,([0-9]+))? @@`)

func corruptPatch(n int) error { return fmt.Errorf("error: corrupt patch at line %d", n) }

// Traditional unified diffs mark a missing side with the Unix epoch.
func epochHeader(line string) bool {
	_, stamp, ok := strings.Cut(line, "\t")
	if !ok {
		return false
	}
	for _, layout := range []string{"2006-01-02 15:04:05 -0700", "2006-01-02 15:04:05 -07:00"} {
		if t, err := time.Parse(layout, stamp); err == nil {
			return t.Equal(time.Unix(0, 0))
		}
	}
	return false
}

func patchName(s string) string {
	s, _, _ = strings.Cut(s, "\t")
	if strings.HasPrefix(s, "\"") {
		if name, e := strconv.Unquote(s); e == nil {
			return name
		}
	}
	return s
}
func diffNames(s string) (string, string) {
	if strings.HasPrefix(s, "\"") {
		q, e := strconv.QuotedPrefix(s)
		if e == nil {
			return patchName(q), patchName(strings.TrimPrefix(s[len(q):], " "))
		}
	}
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' && strings.HasPrefix(s[:i], "a/") && strings.HasPrefix(s[i+1:], "b/") && s[2:i] == s[i+3:] {
			return s[:i], s[i+1:]
		}
	}
	for _, sep := range []string{" b/", " \"", " "} {
		if a, b, ok := strings.Cut(s, sep); ok {
			return a, patchName(sep[1:] + b)
		}
	}
	return "", ""
}

// applyOneFile verifies hunk against current lines and returns the new
// lines plus trailing-newline state. Pure: no filesystem writes.
func applyOneFile(current []string, endsNewline bool, hunks []applyHunk, zero, emptySource bool, diagnostics *strings.Builder) ([]string, bool, int, error) {
	out := []string{}
	pos := 0 // consumed from current (0-based)
	newline := endsNewline
	for hi, h := range hunks {
		start := h.newStart - 1 - (len(out) - pos) // to 0-based; 0 for insertions/new files
		if start < 0 {
			start = 0
		}
		matches := func(at int) bool {
			if at < pos || at > len(current) || h.oldCount > len(current)-at {
				return false
			}
			if h.oldStart == 0 && len(current) != 0 && (!zero || emptySource) {
				return false
			}
			if !zero && h.oldStart == 1 && at != 0 {
				return false
			}
			if !zero && len(h.ops) > 0 && h.ops[len(h.ops)-1].kind != ' ' && at+h.oldCount != len(current) {
				return false
			}
			j := at
			for _, op := range h.ops {
				if op.kind != '+' {
					if current[j] != op.line {
						return false
					}
					j++
				}
			}
			if h.noNewlineOld {
				return j == len(current) && !endsNewline
			}
			return j != len(current) || h.oldCount == 0 || endsNewline
		}
		if start > len(current) {
			start = len(current)
		}
		if !matches(start) {
			found := -1
			for delta := 1; delta <= len(current); delta++ {
				if matches(start + delta) {
					found = start + delta
					break
				}
				if matches(start - delta) {
					found = start - delta
					break
				}
			}
			start = found
		}
		if start < pos || start > len(current) {
			return nil, false, h.oldStart, fmt.Errorf("hunk does not fit")
		}
		actual := len(out) + start - pos + 1
		if diagnostics != nil && actual != h.newStart && h.newCount > 0 {
			offset := actual - h.newStart
			unit := "lines"
			if offset == 1 || offset == -1 {
				unit = "line"
			}
			fmt.Fprintf(diagnostics, "Hunk #%d succeeded at %d (offset %d %s).\n", hi+1, actual, offset, unit)
		}
		out = append(out, current[pos:start]...)
		pos = start
		for _, op := range h.ops {
			switch op.kind {
			case ' ':
				out = append(out, current[pos])
				pos++
			case '-':
				pos++
			case '+':
				out = append(out, op.line)
			}
		}
		if pos < len(current) {
			continue
		}
		if h.noNewlineNew {
			newline = false
		} else if len(h.ops) > 0 {
			// A trailing added line without a marker ends the file
			// with a newline (standard patch text).
			newline = true
		}
	}
	out = append(out, current[pos:]...)
	return out, newline, 0, nil
}

func splitTextLines(content string) ([]string, bool) {
	if content == "" {
		return nil, false
	}
	endsNewline := strings.HasSuffix(content, "\n")
	lines := strings.Split(content, "\n")
	if endsNewline {
		lines = lines[:len(lines)-1]
	}
	return lines, endsNewline
}

func joinTextLines(lines []string, endsNewline bool) string {
	s := strings.Join(lines, "\n")
	if endsNewline && len(lines) > 0 {
		s += "\n"
	}
	return s
}
