// Package tartv parses `tar -tv` output into indented JSON records.
// Kept free of pkg/lens and pkg/fleet so cmds/tar does not link heavy
// dependency closures (go-git, otel, grpc, gopsutil).
package tartv

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Parse converts `tar -tv` text output into indented JSON.
func Parse(data []byte) ([]byte, error) {
	text := strings.TrimSpace(string(data))
	if text == "" {
		return []byte("[]\n"), nil
	}
	lines := strings.Split(text, "\n")
	var results []map[string]any

	for lineIdx, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 6 {
			return nil, fmt.Errorf("malformed tar -tv output on line %d: insufficient columns (%d < 6)", lineIdx+1, len(fields))
		}

		mode := fields[0]
		if len(mode) < 9 || !strings.ContainsAny(string(mode[0]), "-dclhbp") {
			return nil, fmt.Errorf("malformed tar -tv output on line %d: invalid permissions %q", lineIdx+1, mode)
		}

		userGroup := fields[1]
		owner, group := userGroup, ""
		if idx := strings.Index(userGroup, "/"); idx != -1 {
			owner = userGroup[:idx]
			group = userGroup[idx+1:]
		}

		var size int64
		if !strings.Contains(fields[2], ",") {
			s, err := strconv.ParseInt(fields[2], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("malformed tar -tv output on line %d: invalid size %q", lineIdx+1, fields[2])
			}
			size = s
		}

		date := fields[3] + " " + fields[4]
		nameStartIdx := 5
		if len(fields[3]) != 10 && len(fields) >= 7 {
			// Month Day Time/Year format: e.g. Oct 17 12:00
			date = fields[3] + " " + fields[4] + " " + fields[5]
			nameStartIdx = 6
		}

		if nameStartIdx >= len(fields) {
			return nil, fmt.Errorf("malformed tar -tv output on line %d: missing name", lineIdx+1)
		}

		nameRaw := strings.Join(fields[nameStartIdx:], " ")
		filename := nameRaw
		linkTo := ""
		if idx := strings.Index(nameRaw, " -> "); idx != -1 {
			filename = nameRaw[:idx]
			linkTo = nameRaw[idx+4:]
		} else if idx := strings.Index(nameRaw, " link to "); idx != -1 {
			filename = nameRaw[:idx]
			linkTo = nameRaw[idx+9:]
		}

		record := map[string]any{
			"filename": filename,
			"flags":    mode,
			"owner":    owner,
			"group":    group,
			"size":     size,
			"date":     date,
		}
		if linkTo != "" {
			record["link_to"] = linkTo
		}
		results = append(results, record)
	}

	if results == nil {
		results = []map[string]any{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(results); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
