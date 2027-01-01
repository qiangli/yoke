package chat

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/room"
)

// TurnObservation summarizes observable turn and screen signals for a live session.
type TurnObservation struct {
	Known        bool      // tool/session gives a real turn signal; false => "unknown"
	Waiting      bool      // screen shows a question, gate, or selection menu
	Working      bool      // a turn is running right now
	StartedAfter bool      // a real turn started after msgAt
	LastTurnEnd  time.Time // when the last completed turn ended
	Screen       string    // rendered bottom screen when LogPath is readable
	ScreenHash   string    // WaitScreenKey of Screen
	ComposerText string    // normalized unsent text currently visible in composer
	HasComposer  bool      // bottom of screen is a composer prompt
}

var (
	screenActiveTurn = regexp.MustCompile(`(?i)\besc\s+to\s+(?:interrupt|cancel)\b`)
	screenAgentRow   = regexp.MustCompile(`(?m)^\s*[•▸⏺✻]\s+\S`)
)

func knownTerminalTurnTool(tool string) bool {
	switch strings.ToLower(strings.TrimSpace(tool)) {
	case "codex", "claude", "ycode", "agy", "gemini", "muse", "zcode":
		return true
	}
	return false
}

// ReadCardScreen loads and renders the bottom screen of a session's capture log.
func ReadCardScreen(c room.Card) (screen, hash string, ok bool) {
	if c.Mode == "oneshot" || room.HasCapability(c, room.CapReplyText) || strings.TrimSpace(c.LogPath) == "" {
		return "", "", false
	}
	tail, err := agentpty.ReadWaitTail(c.LogPath)
	if err != nil || strings.TrimSpace(agentpty.ScreenText(tail)) == "" {
		return "", "", false
	}
	screen = agentpty.WaitScreen(tail, c.Cols, c.Rows)
	return screen, agentpty.WaitScreenKey(screen), true
}

// InspectTurnSignals evaluates structured events and terminal capture for turn
// start, turn completion, active work, and waiting prompts. When the tool gives
// no real turn signal, Known is false ("unknown").
func InspectTurnSignals(c room.Card, msgAt time.Time) TurnObservation {
	var obs TurnObservation
	if c.Mode == "oneshot" || room.HasCapability(c, room.CapReplyText) {
		return obs
	}
	if screen, hash, ok := ReadCardScreen(c); ok {
		obs.Screen = screen
		obs.ScreenHash = hash
		_, waiting := agentpty.ParseWait(screen)
		gate := agentpty.VisibleDialogGate(screen)
		form := agentpty.LooksLikeQuestionForm(screen)
		obs.Waiting = waiting || gate.Kind != agentpty.GateNone || form
		obs.ComposerText, obs.HasComposer = agentpty.ComposerInputText(screen)
	}

	if p := strings.TrimSpace(c.EventsPath); p != "" {
		if evObs, ok := inspectEventFileSignals(c, p, msgAt); ok {
			obs.Known = true
			obs.Working = evObs.Working
			obs.StartedAfter = evObs.StartedAfter
			obs.LastTurnEnd = evObs.LastTurnEnd
			return obs
		}
	}

	p := strings.TrimSpace(c.LogPath)
	if p == "" {
		return obs
	}
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
		return obs
	}
	tail, err := readTailBytes(p, 32<<10)
	if err != nil || len(tail) == 0 {
		return obs
	}
	raw := string(tail)
	modAt := st.ModTime().UTC()

	// Check structured NDJSON turn lines embedded in log if present.
	if evObs, hasJSON := inspectJSONTurnLines(c, tail, modAt, msgAt); hasJSON {
		obs.Known = true
		obs.Working = evObs.Working
		obs.StartedAfter = evObs.StartedAfter
		obs.LastTurnEnd = evObs.LastTurnEnd
		return obs
	}

	if !knownTerminalTurnTool(c.Tool) {
		return obs
	}

	activeNow := !obs.Waiting && !obs.HasComposer && (codexWorking.MatchString(raw) || screenActiveTurn.MatchString(agentpty.ScreenText(obs.Screen)))
	sanitized := SanitizeTurn(promptRow.ReplaceAllString(raw, "\n"))
	completedTurn := turnFooter.MatchString(sanitized) || (!agentpty.LooksLikeQuestionForm(obs.Screen) && screenAgentRow.MatchString(sanitized))

	if !activeNow && !completedTurn && !obs.HasComposer && !obs.Waiting {
		return obs
	}
	obs.Known = true

	if activeNow {
		obs.Working = true
		if !msgAt.IsZero() && !modAt.Before(msgAt) {
			obs.StartedAfter = true
		}
		return obs
	}

	// If unsent text sits in the composer input line, no turn started for it yet.
	if obs.HasComposer && obs.ComposerText != "" {
		obs.StartedAfter = false
		return obs
	}

	if completedTurn && obs.HasComposer && obs.ComposerText == "" && !obs.Waiting {
		obs.LastTurnEnd = modAt
		if !msgAt.IsZero() && modAt.After(msgAt) {
			obs.StartedAfter = true
		}
	}
	return obs
}

func readTailBytes(path string, capBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > capBytes {
		_, _ = f.Seek(st.Size()-capBytes, io.SeekStart)
	}
	return io.ReadAll(f)
}

func inspectEventFileSignals(c room.Card, path string, msgAt time.Time) (TurnObservation, bool) {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return TurnObservation{}, false
	}
	buf, err := os.ReadFile(path)
	if err != nil {
		return TurnObservation{}, false
	}
	obs, has := inspectJSONTurnLines(c, buf, st.ModTime().UTC(), msgAt)
	if !has && c.Events {
		return TurnObservation{Known: true}, true
	}
	return obs, has
}

func inspectJSONTurnLines(c room.Card, buf []byte, modAt, msgAt time.Time) (TurnObservation, bool) {
	nl := bytes.LastIndexByte(buf, '\n')
	if nl >= 0 {
		buf = buf[:nl+1]
	}
	tool, hasTool := newCatalog().Tool(c.Tool)
	done := tool.CLI.Launch.EventsDone

	var obs TurnObservation
	sawAny := false
	inTurn := false
	for _, line := range bytes.Split(buf, []byte{'\n'}) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var row struct {
			Type      string    `json:"type"`
			Event     string    `json:"event"`
			Timestamp time.Time `json:"timestamp"`
		}
		if json.Unmarshal(line, &row) != nil {
			continue
		}
		evAt := row.Timestamp.UTC()
		isStart := row.Type == EventTurnStart || row.Type == "turn.started" || row.Type == EventToolCall || row.Type == "assistant" || row.Type == "item.completed" || row.Event == "step_update"
		isEnd := row.Type == EventTurnEnd || row.Type == "turn.completed" || row.Type == "result" || row.Event == "result" || (hasTool && done.Declared() && done.Match(line))
		if !isStart && !isEnd {
			continue
		}
		sawAny = true
		at := evAt
		if at.IsZero() {
			at = modAt
		}
		afterMsg := !msgAt.IsZero() && ((!evAt.IsZero() && !evAt.Before(msgAt)) || (evAt.IsZero() && modAt.After(msgAt)))
		if isStart {
			inTurn = true
			if afterMsg {
				obs.StartedAfter = true
			}
		}
		if isEnd {
			inTurn = false
			obs.LastTurnEnd = at
			if afterMsg {
				obs.StartedAfter = true
			}
		}
	}
	if !sawAny {
		return TurnObservation{}, false
	}
	obs.Known = true
	obs.Working = inTurn
	return obs, true
}
