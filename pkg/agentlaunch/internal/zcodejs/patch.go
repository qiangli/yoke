package zcodejs

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// The pinned ZCode patches each replace a single contiguous hunk per
// regular text file. Reject every other format and require exact context.
var header = regexp.MustCompile(`^@@ -([0-9]+)(?:,([0-9]+))? \+([0-9]+)(?:,([0-9]+))? @@`)

func applyPatch(root string, data []byte) error {
	if len(data) == 0 || data[len(data)-1] != '\n' {
		return fmt.Errorf("invalid patch end")
	}
	lines := strings.Split(string(data[:len(data)-1]), "\n")
	for len(lines) > 0 {
		if len(lines) < 5 || !strings.HasPrefix(lines[0], "diff --git ") {
			return fmt.Errorf("expected patch header")
		}
		diff := lines[0]
		lines = lines[1:]
		if strings.HasPrefix(lines[0], "index ") {
			lines = lines[1:]
		}
		target := strings.TrimPrefix(lines[0], "--- a/")
		if !fs.ValidPath(target) || strings.ContainsAny(target, "\\:") || diff != "diff --git a/"+target+" b/"+target || lines[1] != "+++ b/"+target {
			return fmt.Errorf("invalid patch target %q", target)
		}
		m := header.FindStringSubmatch(lines[2])
		if m == nil || m[1] != m[3] {
			return fmt.Errorf("invalid hunk header")
		}
		start, err := strconv.Atoi(m[1])
		if err != nil || start < 1 {
			return fmt.Errorf("invalid hunk start")
		}
		count := func(s string) int {
			if s == "" {
				return 1
			}
			n, _ := strconv.Atoi(s)
			return n
		}
		lines = lines[3:]
		var before, after []string
		for len(lines) > 0 && !strings.HasPrefix(lines[0], "diff --git ") {
			line := lines[0]
			lines = lines[1:]
			if line == "" || !strings.ContainsRune(" +-", rune(line[0])) {
				return fmt.Errorf("unsupported patch line")
			}
			if line[0] != '+' {
				before = append(before, line[1:])
			}
			if line[0] != '-' {
				after = append(after, line[1:])
			}
		}
		if len(before) == 0 || len(before) != count(m[2]) || len(after) != count(m[4]) {
			return fmt.Errorf("hunk size mismatch")
		}
		file := filepath.Join(root, target)
		b, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		rows := bytes.Split(b, []byte("\n"))
		i := start - 1
		if i > len(rows)-len(before) || string(bytes.Join(rows[i:i+len(before)], []byte("\n"))) != strings.Join(before, "\n") {
			return fmt.Errorf("patch context mismatch: %s", target)
		}
		var replace [][]byte
		for _, row := range after {
			replace = append(replace, []byte(row))
		}
		rows = append(rows[:i], append(replace, rows[i+len(before):]...)...)
		if err = os.WriteFile(file, bytes.Join(rows, []byte("\n")), 0644); err != nil {
			return err
		}
	}
	return nil
}
