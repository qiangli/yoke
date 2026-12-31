// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"time"
)

// The board stream: one snapshot, then differences.
//
// Transport is server-sent events, not a WebSocket, and that is the smaller
// robust choice here: the board is read-only and every message flows
// server -> page, so a plain HTTP response with a Flusher does the whole
// job — no upgrade, no Origin dance, no new dependency (the WebSocket
// libraries in go.mod serve the terminal and desktop, which are duplex;
// this page never sends). SSE also rides the exact console gate the
// polled API rides, because it is an ordinary GET under the same mux.
//
// The page patches only the nodes a difference names. A difference is
// keyed by the record it describes — card, story, run, sprint, and the
// "needs you" request id — so a client can find the one node to replace
// and leave every sibling (and any focused input) untouched.

// boardStreamTick is how often a stream re-reads the cached board and
// diffs it against what this client last saw. The collect itself stays
// behind boardTTL; the tick only notices a finished refresh.
var boardStreamTick = time.Second

const boardStreamHeartbeat = 15 * time.Second

// boardChange is one keyed difference. Value carries the full new record
// for an upsert (records are small; a field-level patch language would be
// a second projection to keep in sync) and is absent for a remove.
type boardChange struct {
	Kind     string          `json:"kind"` // card | story | run | sprint | need | needs | panel
	Key      string          `json:"key"`
	Op       string          `json:"op"` // upsert | remove
	SprintID int64           `json:"sprint_id,omitempty"`
	Value    json.RawMessage `json:"value,omitempty"`
}

type boardStreamEvent struct {
	Type    string        `json:"type"` // snapshot | diff
	Seq     int64         `json:"seq"`
	Board   *boardView    `json:"board,omitempty"`
	Changes []boardChange `json:"changes,omitempty"`
}

// boardEntities flattens a snapshot into its diffable records, keyed as
// the page keys its DOM nodes. Volatile counters (ages, elapsed times)
// are zeroed before comparison: they change on every read and would turn
// the stream into the full re-render it replaces.
func boardEntities(v boardView) map[string]boardChange {
	out := map[string]boardChange{}
	put := func(kind, key string, sprintID int64, rec any) {
		raw, err := json.Marshal(rec)
		if err != nil {
			return
		}
		out[kind+":"+key] = boardChange{Kind: kind, Key: key, Op: "upsert", SprintID: sprintID, Value: raw}
	}
	if v.PageCounts != nil {
		put("counts", "page", 0, v.PageCounts)
	}
	for _, sp := range v.Sprints {
		put("sprint", strconv.FormatInt(sp.ID, 10), sp.ID, sp)
	}
	for _, t := range v.Todos {
		put("story", t.ID, t.SprintID, t)
	}
	for _, r := range v.Runs {
		key := strconv.FormatInt(r.ID, 10)
		if r.Repo != "" {
			key = r.Repo + "#" + key
		}
		put("run", key, r.SprintID, r)
	}
	for _, lane := range v.Lanes {
		for _, c := range lane.Cards {
			nc := c
			nc.Elapsed, nc.ETA, nc.AgeSeconds = 0, 0, 0
			put("card", lane.ID+"/"+c.Layer+":"+c.ID, 0, nc)
		}
	}
	for _, n := range v.NeedsYou {
		nn := n
		nn.AgeSeconds = 0
		key := nn.ID
		if key == "" {
			key = nn.Short
		}
		put("need", key, 0, nn)
	}
	// The one Needs-you box: a single record, replaced whole.
	if v.Needs != nil {
		put("needs", "summary", 0, v.Needs)
	}
	for _, p := range v.Panels {
		put("panel", p.ID, 0, p)
	}
	return out
}

// diffBoardViews returns the keyed differences from prev to next, in a
// stable order so one state change produces exactly one diff event with
// a deterministic payload.
func diffBoardViews(prev, next boardView) []boardChange {
	a, b := boardEntities(prev), boardEntities(next)
	var changes []boardChange
	for key, nb := range b {
		if oa, ok := a[key]; !ok || string(oa.Value) != string(nb.Value) {
			changes = append(changes, nb)
		}
	}
	for key, oa := range a {
		if _, ok := b[key]; !ok {
			changes = append(changes, boardChange{Kind: oa.Kind, Key: oa.Key, Op: "remove", SprintID: oa.SprintID})
		}
	}
	sort.Slice(changes, func(i, j int) bool {
		if changes[i].Kind != changes[j].Kind {
			return changes[i].Kind < changes[j].Kind
		}
		return changes[i].Key < changes[j].Key
	})
	return changes
}

// handleBoardStream serves GET /api/sprint/stream: the caller's first
// snapshot, then one diff event per state change, over one connection.
// Access is the console gate's, exactly as /api/sprint — this handler
// adds no check of its own and must never grow one that disagrees.
func (s *server) handleBoardStream(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "streaming unsupported"})
		return
	}
	snap, err := s.boardSnapshot(r)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	var seq int64 = 1
	send := func(ev boardStreamEvent) bool {
		raw, err := json.Marshal(ev)
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, raw); err != nil {
			return false
		}
		fl.Flush()
		return true
	}
	if !send(boardStreamEvent{Type: "snapshot", Seq: seq, Board: &snap}) {
		return
	}
	prev := snap

	tick := time.NewTicker(boardStreamTick)
	defer tick.Stop()
	beat := time.NewTicker(boardStreamHeartbeat)
	defer beat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-beat.C:
			if _, err := fmt.Fprint(w, ": heartbeat\n\n"); err != nil {
				return
			}
			fl.Flush()
		case <-tick.C:
			next, err := s.boardSnapshot(r)
			if err != nil {
				continue // keep serving the last good board, as the cache does
			}
			changes := diffBoardViews(prev, next)
			if len(changes) == 0 {
				continue
			}
			seq++
			if !send(boardStreamEvent{Type: "diff", Seq: seq, Changes: changes}) {
				return
			}
			prev = next
		}
	}
}
