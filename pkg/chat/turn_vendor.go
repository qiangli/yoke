package chat

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/room"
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

type vendorLog struct {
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
	if r.Event == "bootstrap.app.startup.runtime_config.completed" && r.Context.WorkingDirectory == v.cwd && at.Sub(v.start) < 30*time.Second {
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
	if r.Kind == "runtime.session_start.intake_v3" && p.Payload.Route.PID == v.pid && v.pid > 0 {
		v.session = dir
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
