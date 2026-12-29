package git

import (
	"fmt"
	"github.com/go-git/gcfg"
	"strings"
)

func configLineEnd(lines []string, i int) int {
	for {
		line := strings.TrimSuffix(strings.TrimSuffix(lines[i], "\n"), "\r")
		i++
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") || i == len(lines) || (len(line)-len(strings.TrimRight(line, "\\")))%2 == 0 {
			return i
		}
	}
}

// editConfig keeps all bytes outside the selected logical line. Parse section
// headers with the same reader used by include expansion, including quoted names.
func editConfig(data []byte, section, sub, key, value string, unset bool) ([]byte, error) {
	lines := strings.SplitAfter(string(data), "\n")
	var active, foundSection bool
	start, end, insert := -1, 0, 0
	for i := 0; i < len(lines); {
		begin := i
		i = configLineEnd(lines, begin)
		line := strings.TrimSpace(lines[begin])
		if strings.HasPrefix(line, "[") {
			err := gcfg.ReadWithCallback(strings.NewReader(strings.Join(lines[begin:i], "")), func(s, u, n, v string, implicit bool) error {
				if n != "" {
					return fmt.Errorf("cannot edit combined config section and option")
				}
				active = strings.EqualFold(section, s) && sub == u
				return nil
			})
			if err != nil {
				return nil, err
			}
			if active {
				foundSection = true
				insert = i
			}
			continue
		}
		if !active || line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		insert = i
		name, _, _ := strings.Cut(line, "=")
		if j := strings.IndexAny(name, " \t#;"); j >= 0 {
			name = name[:j]
		}
		if !strings.EqualFold(name, key) {
			continue
		}
		if start >= 0 {
			return nil, ErrConfigUnset
		}
		start, end = begin, i
	}
	escape := strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "\n", "\\n", "\t", "\\t", "\b", "\\b")
	// Quoted where git quotes.
	quote := ""
	if strings.HasPrefix(value, " ") || strings.HasSuffix(value, " ") || strings.ContainsAny(value, ";#\r") {
		quote = "\""
	}
	replacement := "\t" + key + " = " + quote + escape.Replace(value) + quote + "\n"
	if unset {
		if start < 0 {
			return nil, ErrConfigUnset
		}
		replacement = ""
	}
	if start < 0 {
		if !foundSection {
			insert = len(lines)
			header := "[" + section
			if sub != "" {
				header += " \"" + escape.Replace(sub) + "\""
			}
			replacement = header + "]\n" + replacement
		}
		start, end = insert, insert
	}
	before := strings.Join(lines[:start], "")
	if before != "" && !strings.HasSuffix(before, "\n") {
		before += "\n"
	}
	return []byte(before + replacement + strings.Join(lines[end:], "")), nil
}

// removeConfigSection drops every [section "sub"] with what it holds, comments
// included, as git does. It reports whether there was one.
func removeConfigSection(data []byte, section, sub string) ([]byte, bool, error) {
	return filterConfigSection(data, section, sub, nil)
}

// filterConfigSection also drops selected options outside the removed
// section, including repeated values and their continuation lines.
func filterConfigSection(data []byte, section, sub string, drop func(section, sub, key, value string) bool) ([]byte, bool, error) {
	var current, subsection string
	var out strings.Builder
	found, active := false, false
	lines := strings.SplitAfter(string(data), "\n")
	for i := 0; i < len(lines); {
		begin := i
		i = configLineEnd(lines, begin)
		raw := strings.Join(lines[begin:i], "")
		line := strings.TrimSpace(raw)
		skip := false
		if strings.HasPrefix(line, "[") {
			active = false
			err := gcfg.ReadWithCallback(strings.NewReader(raw), func(s, u, n, v string, implicit bool) error {
				if n != "" {
					return fmt.Errorf("cannot edit combined config section and option")
				}
				current, subsection = strings.ToLower(s), u
				active = strings.EqualFold(section, s) && sub == u
				return nil
			})
			if err != nil {
				return nil, false, err
			}
			found = found || active
		} else if !active && drop != nil && line != "" && line[0] != '#' && line[0] != ';' {
			// Decode the logical line so quotes, comments and continuations
			// have the same meaning as in the complete configuration.
			err := gcfg.ReadWithCallback(strings.NewReader("[option]\n"+raw), func(_, _, key, value string, _ bool) error {
				if key != "" {
					skip = drop(current, subsection, strings.ToLower(key), value)
				}
				return nil
			})
			if err != nil {
				return nil, false, err
			}
		}
		if !active && !skip {
			out.WriteString(raw)
		}
	}
	return []byte(out.String()), found, nil
}
