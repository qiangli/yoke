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
	var latest Record
	found := false
	err := scanKey(key, func(r Record) { latest, found = r, true })
	if err != nil {
		return Record{}, false, err
	}
	return latest, found, nil
}

// History returns complete records for key in journal append order.
func History(key string) ([]Record, error) {
	var rows []Record
	err := scanKey(key, func(r Record) { rows = append(rows, r) })
	return rows, err
}

// scanKey shares parsing and incomplete-tail handling between journal readers.
func scanKey(key string, visit func(Record)) error {
	path, err := Path()
	if err != nil {
		return fmt.Errorf("decision: locate journal: %w — set a readable BASHY_HOME and retry bashy approve list", err)
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("decision: open journal: %w — inspect it with ls -ld %q", err, path)
	}
	defer f.Close()

	reader := bufio.NewReader(f)
	for lineNumber := 1; ; lineNumber++ {
		line, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			// Append publishes newline-terminated rows. An incomplete tail
			// is never a decision and may belong to an interrupted append.
			return nil
		}
		if err != nil {
			return fmt.Errorf("decision: read journal: %w — inspect it with ls -ld %q", err, path)
		}
		var r Record
		if err := json.Unmarshal(line, &r); err != nil {
			return fmt.Errorf("decision: malformed journal row %d: %w — inspect it with sed -n '%dp' %q", lineNumber, err, lineNumber, path)
		}
		if r.Key == key {
			visit(r)
		}
	}
}
