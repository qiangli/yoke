package chat

import (
	"database/sql"
	"encoding/json"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/room"
	_ "modernc.org/sqlite"
)

// Never put arbitrary provider messages (which can include the request,
// account or key) on the board. Copy only a recognized duration and date.
var usageWindow = regexp.MustCompile(`^Usage limit reached for ([1-9][0-9]{0,2}) hours?\.`)
var usageLimit = regexp.MustCompile(`^Usage limit reached for ([1-9][0-9]{0,2}) hours?\. Your limit will reset at (\d{4}-\d\d-\d\d[ T]\d\d:\d\d:\d\d(?:Z|[+-]\d\d:\d\d)?|\d{10}(?:\d{3})?)\.?$`)

func zcodeLimit(at time.Time, message string, epoch int64) *room.TurnStop {
	s := &room.TurnStop{State: "limit", Since: at, Reason: "model_rate_limited"}
	m := usageLimit.FindStringSubmatch(message)
	if window := usageWindow.FindStringSubmatch(message); window != nil {
		hours, _ := strconv.Atoi(window[1])
		s.WindowEnd = at.Add(time.Duration(hours) * time.Hour)
		s.Reason = strings.TrimSuffix(window[0], ".")
		if m != nil && epoch == 0 {
			epoch, _ = strconv.ParseInt(m[2], 10, 64)
		}
	}
	switch {
	case epoch >= 1e12:
		s.Reset = time.UnixMilli(epoch).UTC()
	case epoch > 0:
		s.Reset = time.Unix(epoch, 0).UTC()
	case m != nil:
		stamp := strings.Replace(m[2], " ", "T", 1)
		if t, err := time.Parse(time.RFC3339, stamp); err == nil {
			s.Reset = t.UTC()
		} else if t, err := time.Parse("2006-01-02T15:04:05", stamp); err == nil {
			// This zone is a vendor-specific inference. Never use the host clock's zone.
			candidate := t.Add(-8 * time.Hour)
			if candidate.After(at) && !candidate.After(s.WindowEnd) {
				s.Reset = candidate
				s.Inferred = true
			}
		}
	}
	if !s.Reset.IsZero() && (!s.Reset.After(at) || s.Reset.Year() > 9999) {
		s.Reset = time.Time{}
	}
	if s.Reset.IsZero() && m != nil {
		s.Reason += ". Your limit will reset at " + m[2]
	}
	return s
}

type turnEvent struct {
	stop    *room.TurnStop
	success bool
}

// ZCode gives every new conversation a fresh bootstrap, even within the
// same PTY. A directory or a trace alone cannot distinguish sibling processes.
// Only inspect the runtime registration. Never read conversation contents.
func zcodePresence(home string, pid int) string {
	if pid <= 0 || home == "" {
		return ""
	}
	uri := url.URL{Scheme: "file", Path: filepath.ToSlash(filepath.Join(home, ".zcode/cli/db/db.sqlite")), RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return ""
	}
	defer db.Close()
	var id string
	if err = db.QueryRow("SELECT min(session_id) FROM session_runtime_presence WHERE process_id=? HAVING count(DISTINCT session_id)=1", pid).Scan(&id); err != nil {
		return ""
	}
	return id
}

type vendorLog struct {
	boundAt                     time.Time
	tool, cwd, session, hardRun string
	pid                         int
	start                       time.Time
	ambiguous                   bool
}

func (v *vendorLog) zcode(line []byte) turnEvent {
	var r struct {
		Timestamp                time.Time
		Event, SessionID, Status string
		Context                  struct{ WorkingDirectory string }
		Error                    struct {
			Cause struct {
				Code, Message string
				ResetAt       int64
				Context       struct{ ResetAt int64 }
			}
		}
	}
	if json.Unmarshal(line, &r) != nil || r.SessionID == "" || r.Timestamp.Before(v.start) {
		return turnEvent{}
	}
	at := r.Timestamp.UTC()
	// A standalone log replay can establish the original bootstrap only.
	// Live streams are bound by process before reading any records.
	if v.pid == 0 && r.Event == "bootstrap.app.startup.runtime_config.completed" && r.Context.WorkingDirectory == v.cwd && at.Sub(v.start) < 30*time.Second {
		if v.session != "" && v.session != r.SessionID {
			v.ambiguous = true
		}
		v.session = r.SessionID
	}
	if v.ambiguous || r.SessionID != v.session {
		return turnEvent{}
	}
	switch r.Event {
	case "turn.completed":
		return turnEvent{success: true}
	case "turn.failed":
		if r.Status != "failed" || r.Error.Cause.Code == "" {
			break
		}
		cause := r.Error.Cause
		if cause.Code == "model_rate_limited" {
			return turnEvent{stop: zcodeLimit(at, cause.Message, max(cause.ResetAt, cause.Context.ResetAt))}
		}
		return turnEvent{stop: &room.TurnStop{State: "error", Reason: "turn.failed", Since: at}}
	}
	return turnEvent{}
}

func (v *vendorLog) muse(line []byte, dir string) turnEvent {
	var r struct {
		At      int64  `json:"recorded_at"`
		Type    string `json:"record_type"`
		Stream  struct{ Kind, ID string }
		Kind    string `json:"payload_type"`
		Payload struct {
			Kind    string
			Run     string `json:"run_id"`
			Record  struct{ PID int }
			Payload struct {
				Route struct{ PID int } `json:"route_facts"`
			}
			Event struct {
				Kind, Reason, Terminal string
				Continue               *bool `json:"can_continue"`
			}
		}
	}
	if json.Unmarshal(line, &r) != nil || r.Type != "event" || r.Stream.Kind != "session" || r.Stream.ID != dir || dir == "" {
		return turnEvent{}
	}
	at := time.UnixMicro(r.At).UTC()
	if at.Before(v.start) {
		return turnEvent{}
	}
	p := r.Payload
	var pid int
	switch r.Kind {
	case "runtime.session_start.intake_v3":
		pid = p.Payload.Route.PID
	case "runtime.session.route_facts":
		pid = p.Record.PID
	}
	if pid > 0 && pid == v.pid && at.After(v.boundAt) {
		if v.session != dir {
			v.hardRun = ""
		}
		v.session, v.boundAt = dir, at
	}
	if dir != v.session || r.Kind != "runtime.session" || p.Kind != "run" || p.Run == "" {
		return turnEvent{}
	}
	e := p.Event
	if e.Kind == "context_compaction_fallback" && e.Reason == "hard_threshold_failed" && e.Continue != nil && !*e.Continue {
		v.hardRun = p.Run
	}
	if e.Kind != "terminal" {
		return turnEvent{}
	}
	hard := p.Run == v.hardRun
	if hard {
		v.hardRun = ""
	}
	switch e.Terminal {
	case "completed":
		return turnEvent{success: true}
	case "failed":
		if hard {
			return turnEvent{stop: &room.TurnStop{State: "terminal", Since: at, Reason: "context_compaction_fallback hard_threshold_failed (can_continue=false)"}}
		}
		return turnEvent{stop: &room.TurnStop{State: "error", Since: at, Reason: "terminal failed"}}
	}
	return turnEvent{}
}
