package telemetry

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// HistoryRecord is the stable local projection of an invocation or stage span.
// It deliberately excludes arguments, paths, query text and profile data.
type HistoryRecord struct {
	Command          string    `json:"command"`
	Verb             string    `json:"verb,omitempty"`
	Stage            string    `json:"stage,omitempty"`
	Door             string    `json:"door,omitempty"`
	At               time.Time `json:"at"`
	DurationMS       int64     `json:"duration_ms"`
	ExitStatus       int       `json:"exit_status"`
	Timeout          bool      `json:"timeout,omitempty"`
	Anomaly          bool      `json:"anomaly,omitempty"`
	Requests         int       `json:"requests,omitempty"`
	Candidates       int       `json:"candidates,omitempty"`
	CacheHits        int       `json:"cache_hits,omitempty"`
	BuildsStarted    int       `json:"builds_started,omitempty"`
	BuildsPassed     int       `json:"builds_passed,omitempty"`
	BuildsRegistered int       `json:"builds_registered,omitempty"`
}

type DurationEstimate struct {
	Runs     int   `json:"runs"`
	MedianMS int64 `json:"median_ms"`
	P90MS    int64 `json:"p90_ms"`
}

type HistorySummary struct {
	Command          string           `json:"command"`
	Verb             string           `json:"verb,omitempty"`
	Stage            string           `json:"stage,omitempty"`
	Door             string           `json:"door,omitempty"`
	Runs             int              `json:"runs"`
	Failures         int              `json:"failures"`
	FailureRate      float64          `json:"failure_rate"`
	Timeouts         int              `json:"timeouts"`
	Anomalies        int              `json:"anomalies"`
	LastRun          time.Time        `json:"last_run"`
	Duration         DurationEstimate `json:"duration"`
	Requests         int              `json:"requests"`
	Candidates       int              `json:"candidates"`
	CacheHits        int              `json:"cache_hits"`
	BuildsStarted    int              `json:"builds_started"`
	BuildsPassed     int              `json:"builds_passed"`
	BuildsRegistered int              `json:"builds_registered"`
}

// ReadHistory projects only the newest 4 MiB of the existing bounded spool.
// Reads are explicit query work; the command recording path does no history IO.
func ReadHistory() ([]HistoryRecord, error) { return ReadHistoryFile(SpoolPath()) }

func ReadHistoryFile(path string) ([]HistoryRecord, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	const tail = int64(4 << 20)
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	r := bufio.NewReader(f)
	if info.Size() > tail {
		if _, err = f.Seek(info.Size()-tail, io.SeekStart); err != nil {
			return nil, err
		}
		// The first fragment can be a partial JSON line.
		r.Reset(f)
		_, _ = r.ReadString('\n')
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 4096), 1<<20)
	rows := make([]HistoryRecord, 0, 128)
	for sc.Scan() {
		var raw struct {
			Time             string          `json:"_time"`
			Command          string          `json:"cmd_name"`
			Verb             string          `json:"cmd_verb"`
			Stage            string          `json:"stage_name"`
			Door             string          `json:"door_id"`
			Duration         int64           `json:"duration_ms"`
			Exit             json.RawMessage `json:"cmd_exit_code"`
			Timeout          json.RawMessage `json:"cmd_timeout"`
			Anomaly          json.RawMessage `json:"run_anomaly"`
			Requests         json.RawMessage `json:"requests_count"`
			Candidates       json.RawMessage `json:"candidates_count"`
			CacheHits        json.RawMessage `json:"cache_hits_count"`
			BuildsStarted    json.RawMessage `json:"builds_started_count"`
			BuildsPassed     json.RawMessage `json:"builds_passed_count"`
			BuildsRegistered json.RawMessage `json:"builds_registered_count"`
		}
		if json.Unmarshal(sc.Bytes(), &raw) != nil || raw.Command == "" {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, raw.Time)
		if err != nil {
			continue
		}
		exit, _ := strconv.Atoi(strings.Trim(string(raw.Exit), "\""))
		command := safeCommand(raw.Command)
		if raw.Verb != "" && !allowedVerb(raw.Verb) {
			continue
		}
		if raw.Stage != "" && !allowedStage(raw.Stage) {
			continue
		}
		if !allowedDoor(raw.Door) {
			continue
		}
		rows = append(rows, HistoryRecord{Command: command, Verb: raw.Verb, Stage: raw.Stage, Door: raw.Door, At: at, DurationMS: raw.Duration, ExitStatus: exit, Timeout: strings.Trim(string(raw.Timeout), "\"") == "true", Anomaly: strings.Trim(string(raw.Anomaly), "\"") == "true", Requests: countValue(raw.Requests), Candidates: countValue(raw.Candidates), CacheHits: countValue(raw.CacheHits), BuildsStarted: countValue(raw.BuildsStarted), BuildsPassed: countValue(raw.BuildsPassed), BuildsRegistered: countValue(raw.BuildsRegistered)})
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	markHistoryAnomalies(rows)
	return rows, nil
}

// Stage reporters can be short-lived processes, so their process-local sketch
// cannot compare separate runs. The bounded query projection marks outliers
// against the preceding retained records for the same command/verb/stage/door.
func markHistoryAnomalies(rows []HistoryRecord) {
	type key struct{ command, verb, stage, door string }
	prior := map[key][]HistoryRecord{}
	for i := range rows {
		row := &rows[i]
		k := key{row.Command, row.Verb, row.Stage, row.Door}
		window := prior[k]
		if len(window) >= 5 {
			values := make([]int64, len(window))
			failures := 0
			for j, old := range window {
				values[j] = old.DurationMS
				if old.ExitStatus != 0 {
					failures++
				}
			}
			sort.Slice(values, func(a, b int) bool { return values[a] < values[b] })
			p90 := values[(9*len(values)+9)/10-1]
			if row.DurationMS > p90 || row.ExitStatus != 0 && failures*10 < len(window) {
				row.Anomaly = true
			}
		}
		window = append(window, *row)
		if len(window) > 32 {
			window = window[len(window)-32:]
		}
		prior[k] = window
	}
}

func countValue(raw json.RawMessage) int {
	n, err := strconv.Atoi(strings.Trim(string(raw), "\""))
	if err != nil || n < 0 || n > 1_000_000 {
		return 0
	}
	return n
}

func Estimate(rows []HistoryRecord) (DurationEstimate, bool) {
	if len(rows) == 0 {
		return DurationEstimate{}, false
	}
	values := make([]int64, 0, len(rows))
	for _, row := range rows {
		values = append(values, row.DurationMS)
	}
	sort.Slice(values, func(i, j int) bool { return values[i] < values[j] })
	return DurationEstimate{Runs: len(values), MedianMS: values[(len(values)-1)/2], P90MS: values[(9*len(values)+9)/10-1]}, true
}

func SummarizeHistory(rows []HistoryRecord) []HistorySummary {
	type key struct{ command, verb, stage, door string }
	groups := map[key][]HistoryRecord{}
	for _, row := range rows {
		k := key{row.Command, row.Verb, row.Stage, row.Door}
		groups[k] = append(groups[k], row)
	}
	out := make([]HistorySummary, 0, len(groups))
	for k, group := range groups {
		s := HistorySummary{Command: k.command, Verb: k.verb, Stage: k.stage, Door: k.door, Runs: len(group)}
		s.Duration, _ = Estimate(group)
		for _, row := range group {
			if row.ExitStatus != 0 {
				s.Failures++
			}
			if row.Timeout {
				s.Timeouts++
			}
			if row.Anomaly {
				s.Anomalies++
			}
			s.Requests += row.Requests
			s.Candidates += row.Candidates
			s.CacheHits += row.CacheHits
			s.BuildsStarted += row.BuildsStarted
			s.BuildsPassed += row.BuildsPassed
			s.BuildsRegistered += row.BuildsRegistered
			if row.At.After(s.LastRun) {
				s.LastRun = row.At
			}
		}
		s.FailureRate = float64(s.Failures) / float64(s.Runs)
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Command != b.Command {
			return a.Command < b.Command
		}
		if a.Verb != b.Verb {
			return a.Verb < b.Verb
		}
		if a.Stage != b.Stage {
			return a.Stage < b.Stage
		}
		return a.Door < b.Door
	})
	return out
}
