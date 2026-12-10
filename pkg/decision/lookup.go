package decision

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

// Lookup returns the last appended record with key. A missing journal is a miss.
func Lookup(key string) (Record, bool, error) {
	path, err := Path()
	if err != nil {
		return Record{}, false, fmt.Errorf("decision: locate journal: %w — set a readable BASHY_HOME and retry bashy approve list", err)
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return Record{}, false, nil
	}
	if err != nil {
		return Record{}, false, fmt.Errorf("decision: open journal: %w — inspect it with ls -ld %q", err, path)
	}
	defer f.Close()

	var latest Record
	found := false
	reader := bufio.NewReader(f)
	for lineNumber := 1; ; lineNumber++ {
		line, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			// Append publishes newline-terminated rows. An incomplete tail
			// is never a decision and may belong to an interrupted append.
			return latest, found, nil
		}
		if err != nil {
			return Record{}, false, fmt.Errorf("decision: read journal: %w — inspect it with ls -ld %q", err, path)
		}
		var r Record
		if err := json.Unmarshal(line, &r); err != nil {
			return Record{}, false, fmt.Errorf("decision: malformed journal row %d: %w — inspect it with sed -n '%dp' %q", lineNumber, err, lineNumber, path)
		}
		if r.Key == key {
			latest, found = r, true
		}
	}
}
