package telemetry

import (
	"sort"
	"sync"
	"sync/atomic"
)

// The hot-path anomaly sketch is deliberately process-local and bounded. A
// contended lock drops an observation; spans still flow through the SDK batcher.
var recentRuns = struct {
	sync.Mutex
	byCommand map[string][]runSample
}{byCommand: make(map[string][]runSample)}

type runSample struct {
	ms     int64
	failed bool
}

var droppedRunSamples atomic.Uint64

// DroppedRunSamples counts observations omitted under contention or at the key cap.
func DroppedRunSamples() uint64 { return droppedRunSamples.Load() }

func noteInvocation(command string, ms int64, failed bool) bool {
	if !recentRuns.TryLock() {
		droppedRunSamples.Add(1)
		return false
	}
	defer recentRuns.Unlock()
	prior := recentRuns.byCommand[command]
	var anomaly bool
	if len(prior) >= 5 {
		values := make([]int64, len(prior))
		failures := 0
		for i, s := range prior {
			values[i] = s.ms
			if s.failed {
				failures++
			}
		}
		sort.Slice(values, func(i, j int) bool { return values[i] < values[j] })
		p90 := values[(9*len(values)+9)/10-1]
		anomaly = ms > p90 || failed && failures*10 < len(prior)
	}
	if len(prior) == 0 && len(recentRuns.byCommand) >= 256 {
		droppedRunSamples.Add(1)
		return anomaly
	}
	if len(prior) >= 32 {
		prior = prior[1:]
	}
	recentRuns.byCommand[command] = append(prior, runSample{ms, failed})
	return anomaly
}
