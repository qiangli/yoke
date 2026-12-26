// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"fmt"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	phoneStartLimitWindow = 10 * time.Minute
	phoneStartMaxInWindow = 5
	phoneStartMaxCached   = 256
)

var phoneRequestIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

var phoneAuditWrite = auditPairEvent

// phoneStartOutcome holds the cached result of a completed phone start.
type phoneStartOutcome struct {
	status int
	body   map[string]any
}

type phoneStartFlight struct {
	done chan struct{}
	res  phoneStartOutcome
}

// phoneStartTracker enforces:
//   - atomic in-flight idempotency per (deviceID, request_id)
//   - global rate limit of 5 starts in 10 minutes across ALL phones
//
// In-memory state; resets on server restart.
type phoneStartTracker struct {
	mu      sync.Mutex
	now     func() time.Time
	pending int
	starts  []time.Time
	flights map[string]*phoneStartFlight
	order   []string
}

func (t *phoneStartTracker) clock() time.Time {
	if t.now != nil {
		return t.now()
	}
	return time.Now()
}

func (t *phoneStartTracker) key(deviceID, reqID string) string {
	return deviceID + "\x00" + reqID
}

// claim checks if (deviceID, reqID) is already in flight or succeeded.
// The owner must release the flight. A nil flight means the table is full.
func (t *phoneStartTracker) claim(deviceID, reqID string) (*phoneStartFlight, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.flights == nil {
		t.flights = map[string]*phoneStartFlight{}
	}
	k := t.key(deviceID, reqID)
	if fl, exists := t.flights[k]; exists {
		return fl, false
	}
	// Evict completed results only. An outstanding id must never be
	// admitted twice, even under a flood of distinct failed requests.
	if len(t.flights) >= phoneStartMaxCached {
		if len(t.order) == 0 {
			return nil, false
		}
		delete(t.flights, t.order[0])
		t.order = t.order[1:]
	}
	fl := &phoneStartFlight{done: make(chan struct{})}
	t.flights[k] = fl
	return fl, true
}

func (t *phoneStartTracker) release(deviceID, reqID string, fl *phoneStartFlight, ok bool, res phoneStartOutcome) {
	t.mu.Lock()
	defer t.mu.Unlock()

	fl.res = res
	if ok {
		t.order = append(t.order, t.key(deviceID, reqID))
	} else {
		delete(t.flights, t.key(deviceID, reqID))
	}
	close(fl.done)
}

// Reserve room before releasing the lock so concurrent launches share one cap.
func (t *phoneStartTracker) reserveStart() (string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.clock()
	cutoff := now.Add(-phoneStartLimitWindow)
	kept := t.starts[:0]
	for _, ts := range t.starts {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	t.starts = kept
	if len(t.starts)+t.pending >= phoneStartMaxInWindow {
		if len(t.starts) == 0 {
			return "Five agents are starting. Try again shortly.", false
		}
		wait := t.starts[0].Add(phoneStartLimitWindow).Sub(now)
		mins := int((wait + time.Minute - 1) / time.Minute)
		if mins < 1 {
			mins = 1
		}
		return fmt.Sprintf("You started %d agents in the last 10 minutes. Try again in %d min.", phoneStartMaxInWindow, mins), false
	}
	t.pending++
	return "", true
}

func (t *phoneStartTracker) finishStart(success bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pending--
	if success {
		t.starts = append(t.starts, t.clock())
	}
}

// livePhoneDevice reloads the pairing store on every call.
// It never trusts cached flags or page state.
func (s *server) livePhoneDevice(r *http.Request, requireWrite, requireToday bool) (device, bool) {
	d, paired := pairedDevice(r)
	if !paired {
		return device{}, false
	}
	_, managed := r.Context().Value(phoneConnKey{}).(*phoneConn)
	if phoneForwarded(r) || !managed && (requireWrite || requireToday || !s.consoleHostAllowed(r)) {
		return device{}, false
	}
	if r.Method == http.MethodPost && !phoneOrigin(r) {
		return device{}, false
	}
	if !isSameOrigin(r) || checkChatOriginAndHost(r, []string{r.Host}) != nil {
		return device{}, false
	}
	st, err := s.pairing.load()
	if err != nil {
		return device{}, false
	}
	live, ok := st.findDevice(d.ID, time.Now())
	if !ok || live.Peer != nil {
		return device{}, false
	}
	if !slices.Contains(live.Scope, "team") || !live.TeamRead {
		return device{}, false
	}
	if requireWrite {
		p := s.opts.phone
		if p == nil || !slices.Contains(live.Scope, scopeTeamWrite) || !live.TeamWrite {
			return device{}, false
		}
		// Suspension preserves the owner's permission. Turning access off withdraws
		// it even if the paired device record remains valid for a later visit.
		p.mu.Lock()
		allowed := p.allowed != "" && !p.stopped
		p.mu.Unlock()
		if !allowed {
			return device{}, false
		}
	}
	if requireToday {
		set := s.newScopeSet(live.Scope)
		if !set["today"] {
			return device{}, false
		}
	}
	return live, true
}

// Start the audit before parsing. Only record member names verified against the roster.
type phoneAction struct {
	device                  device
	paired                  bool
	action, member, outcome string
}

func beginPhoneAction(r *http.Request, action string) *phoneAction {
	d, paired := pairedDevice(r)
	return &phoneAction{device: d, paired: paired, action: action, outcome: "refused_input"}
}

func (a *phoneAction) record() {
	if a.paired {
		auditPhoneTeam(a.action, a.device, a.outcome, a.member)
	}
}

func (s *server) authorizePhoneAction(w http.ResponseWriter, r *http.Request, a *phoneAction) bool {
	if !a.paired {
		return true
	}
	if s.phoneBeforeActionHook != nil {
		s.phoneBeforeActionHook(a.action)
	}
	live, ok := s.livePhoneDevice(r, true, a.action == "start")
	if !ok {
		a.outcome = "refused_revoked"
		http.Error(w, "Team request refused", http.StatusForbidden)
		return false
	}
	a.device = live
	a.outcome = "error"
	return true
}

// auditPhoneTeam records add/start/stop/remove and refusals with the phone's id
// and name (never message text). audit failures are logged without
// content and never hide or silently block the action.
func auditPhoneTeam(action string, d device, outcome, member string) {
	fields := map[string]string{
		"device":      d.ID,
		"device_name": d.Name,
		"outcome":     outcome,
	}
	if member != "" {
		fields["member"] = member
	}
	defer func() {
		if rec := recover(); rec != nil {
			log.Printf("webconsole: phone team audit failed (action=%s)", action)
		}
	}()
	phoneAuditWrite("team.phone."+action, fields)
}

func isJSONContentType(r *http.Request) bool {
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if ct == "" {
		return false
	}
	media, _, _ := strings.Cut(ct, ";")
	return strings.TrimSpace(media) == "application/json"
}

func phoneTeamActionFor(r *http.Request) (string, bool) {
	if r.Method != http.MethodPost {
		return "", false
	}
	switch r.URL.Path {
	case "/api/team/add":
		return "add", true
	case "/api/team/stop":
		return "stop", true
	case "/api/team/remove":
		return "remove", true
	case "/api/today/chat/session":
		return "start", true
	default:
		return "", false
	}
}
