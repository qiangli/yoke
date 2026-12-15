package steward

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// DutyRun is one completion in the supervisor's duty-runs.jsonl.
type DutyRun struct {
	Name       string    `json:"name"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	Effects    []string  `json:"effects"`
	ExitStatus int       `json:"exit_status"`
	TimedOut   bool      `json:"timed_out"`
	// Error is the tail of a failed run's diagnostics, so `steward duties`
	// shows why it failed without reading session.log.
	Error string `json:"error,omitempty"`
}

// LastDuties retains one record per duty even for long-running hosts.
func LastDuties(dir string) ([]DutyRun, error) {
	rows := []DutyRun{}
	f, err := os.Open(filepath.Join(dir, "duty-runs.jsonl"))
	if os.IsNotExist(err) {
		return rows, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	latest := map[string]DutyRun{}
	scan := bufio.NewScanner(f)
	for n := 1; scan.Scan(); n++ {
		var r DutyRun
		if err := json.Unmarshal(scan.Bytes(), &r); err != nil {
			return nil, fmt.Errorf("duty-runs.jsonl line %d: %w. Check the journal with bashy steward status", n, err)
		}
		if last, ok := latest[r.Name]; !ok || !last.FinishedAt.After(r.FinishedAt) {
			latest[r.Name] = r
		}
	}
	if err := scan.Err(); err != nil {
		return nil, err
	}
	for _, r := range latest {
		rows = append(rows, r)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
	return rows, nil
}
