package telemetry

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
)

// RemoveCommandHistory removes only records for one registered app command.
// It holds the spool's existing cross-process lock while compacting in place.
func RemoveCommandHistory(command string) (int, error) {
	if !(strings.HasPrefix(command, "app-") || strings.HasPrefix(command, "site-")) || safeCommand(command) != command {
		return 0, errors.New("expected a registered apps command")
	}
	path := SpoolPath()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	release, err := lockSpool(context.Background(), f)
	if err != nil {
		return 0, err
	}
	defer release()
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	data, err := io.ReadAll(io.LimitReader(f, hardSpoolBytes()+1))
	if err != nil {
		return 0, err
	}
	if int64(len(data)) > hardSpoolBytes() {
		return 0, errors.New("spool exceeds hard bound")
	}
	var kept []byte
	removed := 0
	scan := bufio.NewScanner(bytes.NewReader(data))
	scan.Buffer(make([]byte, 4096), 1<<20)
	for scan.Scan() {
		line := scan.Bytes()
		var row struct {
			Command string `json:"cmd_name"`
		}
		if json.Unmarshal(line, &row) == nil && row.Command == command {
			removed++
			continue
		}
		kept = append(kept, line...)
		kept = append(kept, '\n')
	}
	if err = scan.Err(); err != nil {
		return 0, err
	}
	if removed == 0 {
		return 0, nil
	}
	if _, err = f.WriteAt(kept, 0); err != nil {
		return 0, err
	}
	if err = f.Truncate(int64(len(kept))); err != nil {
		return 0, err
	}
	return removed, f.Sync()
}
