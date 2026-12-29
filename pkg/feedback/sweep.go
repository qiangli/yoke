package feedback

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/telemetry"
)

const telemetrySweepInterval = time.Hour

// feedbackCapture is Capture, a seam so tests can observe sweep filings.
var feedbackCapture = Capture

// SweepTelemetry files one Capture per command/verb whose local spool window
// shows >=3 failures or any anomaly. It reads only the local spool via
// telemetry.ReadHistory/SummarizeHistory; it never queries a collector.
// At most one sweep runs per hour (timestamp file next to the outbox).
func SweepTelemetry(stderr io.Writer) error {
	if stderr == nil {
		stderr = io.Discard
	}
	if usingRealOutboxInTest() {
		return nil
	}
	dir, err := directory()
	if err != nil {
		fmt.Fprintf(stderr, "feedback: telemetry sweep: %v\n", err)
		return err
	}
	if !enabled(dir) {
		return nil
	}
	stampPath := filepath.Join(dir, "telemetry-sweep")
	var since time.Time
	if data, err := os.ReadFile(stampPath); err == nil {
		if at, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(data))); err == nil {
			if time.Since(at) < telemetrySweepInterval {
				return nil
			}
			since = at
		}
	}
	all, err := telemetry.ReadHistory()
	if err != nil {
		fmt.Fprintf(stderr, "feedback: telemetry sweep: read history: %v\n", err)
		return err
	}
	// Count only spans recorded since the previous sweep. The spool keeps
	// older rows, and re-filing them would count a recurrence that never
	// happened (and reopen a todo closed by a fix that already landed).
	rows := all[:0:0]
	for _, r := range all {
		// 141 is SIGPIPE: the caller stopped reading (Today cancels slow
		// reads at its deadline). 75 is EX_TEMPFAIL: try again later, not a
		// defect. Neither says anything about the command, so neither is a
		// failure or a duration sample (todo e33fb643).
		if r.At.After(since) && r.ExitStatus != sigpipeExit && r.ExitStatus != tempfailExit {
			rows = append(rows, r)
		}
	}
	summaries := telemetry.SummarizeHistory(rows)

	type agg struct {
		runs       int
		failures   int
		anomalies  int
		exitCounts map[int]int
	}
	aggs := map[string]*agg{}
	for _, s := range summaries {
		k := s.Command + "\x00" + s.Verb
		a := aggs[k]
		if a == nil {
			a = &agg{exitCounts: map[int]int{}}
			aggs[k] = a
		}
		a.runs += s.Runs
		a.failures += s.Failures
		a.anomalies += s.Anomalies
	}
	// Summaries carry no exit codes, so derive the dominant failure code
	// from the rows themselves.
	for _, r := range rows {
		if r.ExitStatus == 0 {
			continue
		}
		if a := aggs[r.Command+"\x00"+r.Verb]; a != nil {
			a.exitCounts[r.ExitStatus]++
		}
	}
	keys := make([]string, 0, len(aggs))
	for k := range aggs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		command, verb, _ := strings.Cut(k, "\x00")
		a := aggs[k]
		switch {
		case a.failures >= 3:
			code := dominantExit(a.exitCounts)
			verbField := captureVerb(command, verb, "exit-"+strconv.Itoa(code))
			sig := captureSig(command, verb, "exit-"+strconv.Itoa(code))
			feedbackCapture(stderr, verbField, nil, code, "otel", sig)
		case anomalyBurst(a.anomalies, a.runs):
			verbField := captureVerb(command, verb, "anomaly")
			sig := captureSig(command, verb, "anomaly")
			feedbackCapture(stderr, verbField, nil, 0, "otel", sig)
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fmt.Fprintf(stderr, "feedback: telemetry sweep: %v\n", err)
		return err
	}
	if err := writeRecord(dir, stampPath, []byte(time.Now().UTC().Format(time.RFC3339Nano))); err != nil {
		fmt.Fprintf(stderr, "feedback: telemetry sweep: %v\n", err)
		return err
	}
	return nil
}

// sigpipeExit is the shell status of a process ended by SIGPIPE (128+13).
const sigpipeExit = 141

// tempfailExit is sysexits.h's EX_TEMPFAIL: try again later, not a failure.
const tempfailExit = 75

// anomalyBurst reports whether a window's anomalies are a defect signal.
// An anomaly is a run slower than the p90 of the runs before it, so about one
// healthy run in ten is one by construction; filing on any single anomaly
// filed a bug for nearly every command (todo e33fb643). A burst is at least
// three anomalous runs making up at least a quarter of the window.
func anomalyBurst(anomalies, runs int) bool {
	return anomalies >= 3 && anomalies*4 >= runs
}

func dominantExit(counts map[int]int) int {
	best, bestN := 0, -1
	for code, n := range counts {
		if n > bestN || (n == bestN && code < best) {
			best, bestN = code, n
		}
	}
	if bestN < 0 {
		return 1
	}
	return best
}

func captureVerb(command, verb, suffix string) string {
	parts := []string{command}
	if verb != "" {
		parts = append(parts, verb)
	}
	return strings.Join(append(parts, suffix), " ")
}

func captureSig(command, verb, suffix string) string {
	if verb == "" {
		return command + "/" + suffix
	}
	return command + "/" + verb + "/" + suffix
}
