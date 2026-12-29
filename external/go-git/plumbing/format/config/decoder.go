// Modified for yoke; the changes are described in README.yoke.md.

package config

import (
	"io"
	"strings"

	"github.com/go-git/gcfg"
)

// A Decoder reads and decodes config files from an input stream.
type Decoder struct {
	io.Reader
}

// NewDecoder returns a new decoder that reads from r.
func NewDecoder(r io.Reader) *Decoder {
	return &Decoder{r}
}

// Decode reads the whole config from its input and stores it in the
// value pointed to by config.
func (d *Decoder) Decode(config *Config) error {
	cb := func(s string, ss string, k string, v string, bv bool) error {
		if ss == "" && k == "" {
			config.Section(s)
			return nil
		}

		if ss != "" && k == "" {
			config.Section(s).Subsection(ss)
			return nil
		}

		config.AddOption(s, ss, k, v)
		return nil
	}
	return ReadWithCallback(d, cb)
}

// LogicalLine joins backslash-newline pairs before gcfg decodes escapes.
// Return the next physical line so editors can preserve the original bytes.
func LogicalLine(lines []string, i int) (string, int) {
	var joined strings.Builder
	quoted := false
	for {
		line := lines[i]
		i++
		body := strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if i < len(lines) && strings.HasSuffix(body, "\\") {
			continued := false
		scan:
			for j := 0; j < len(body); j++ {
				switch body[j] {
				case '#', ';':
					if !quoted {
						break scan
					}
				case '"':
					quoted = !quoted
				case '\\':
					j++
					continued = j == len(body)
				}
			}
			if continued {
				joined.WriteString(body[:len(body)-1])
				continue
			}
		}
		if joined.Len() == 0 {
			return line, i
		}
		joined.WriteString(line)
		return joined.String(), i
	}
}

// ReadWithCallback gives include expansion and ordinary reads the same
// continuation handling. gcfg alone leaves a newline in the decoded value.
func ReadWithCallback(r io.Reader, cb func(string, string, string, string, bool) error) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	text := string(data)
	if strings.Contains(text, "\\\n") || strings.Contains(text, "\\\r\n") {
		var joined strings.Builder
		lines := strings.SplitAfter(text, "\n")
		for i := 0; i < len(lines); {
			line, next := LogicalLine(lines, i)
			joined.WriteString(line)
			i = next
		}
		text = joined.String()
	}
	return gcfg.ReadWithCallback(strings.NewReader(text), cb)
}
