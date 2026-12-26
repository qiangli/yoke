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

// phoneBeforeActionHook is a test seam for verifying Addition F (live device
// record re-checked immediately before add/start/stop/remove).
var phoneBeforeActionHook func(action string)

// phoneAuditHook is a test seam for observing audit write errors (Addition H).
var phoneAuditWrite = auditPairEvent

// phoneStartOutcome holds the cached result of a completed phone start.
type phoneStartOutcome struct {
	status int
	body   map[string]any
}

type phoneStartFlight struct {
	done chan struct{}
	res  phoneStartOutcome
	ok   bool // true only when the start succeeded (201)
}

// phoneStartTracker enforces:
//   - Addition C: atomic in-flight idempotency per (deviceID, request_id)
//   - Addition D: global rate limit of 5 starts in 10 minutes across ALL phones
//
// In-memory state; resets on server restart (documented in CONTRACT-638a.md).
type phoneStartTracker struct {
	mu      sync.Mutex
	now     func() time.Time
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
// Returns (cached, wait, owner). When owner is true, caller MUST call release.
func (t *phoneStartTracker) claim(deviceID, reqID string) (phoneStartOutcome, *phoneStartFlight, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.flights == nil {
		t.flights = map[string]*phoneStartFlight{}
	}
	k := t.key(deviceID, reqID)
	if fl, exists := t.flights[k]; exists {
		return phoneStartOutcome{}, fl, false
	}
	fl := &phoneStartFlight{done: make(chan struct{})}
	t.flights[k] = fl
	t.order = append(t.order, k)
	for len(t.order) > phoneStartMaxCached {
		oldest := t.order[0]
		t.order = t.order[1:]
		if cur, ok := t.flights[oldest]; ok && cur != fl {
			delete(t.flights, oldest)
		}
	}
	return phoneStartOutcome{}, fl, true
}

func (t *phoneStartTracker) release(deviceID, reqID string, fl *phoneStartFlight, ok bool, res phoneStartOutcome) {
	t.mu.Lock()
	defer t.mu.Unlock()
	fl.ok = ok
	fl.res = res
	if !ok {
		delete(t.flights, t.key(deviceID, reqID))
	}
	close(fl.done)
}

// allowGlobalStart checks the global 5-in-10-minute cap across ALL phones.
// When allowed, it returns ("", true) without recording until commitStart.
func (t *phoneStartTracker) checkGlobalLimit() (string, bool) {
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
	if len(t.starts) >= phoneStartMaxInWindow {
		wait := t.starts[0].Add(phoneStartLimitWindow).Sub(now)
		mins := int((wait + time.Minute - 1) / time.Minute)
		if mins < 1 {
			mins = 1
		}
		return fmt.Sprintf("You started %d agents in the last 10 minutes. Try again in %d min.", phoneStartMaxInWindow, mins), false
	}
	return "", true
}

func (t *phoneStartTracker) recordGlobalStart() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.starts = append(t.starts, t.clock())
}

// livePhoneDevice reloads the pairing store on every call (Must 3, Addition F).
// It never trusts cached flags or page state.
func (s *server) livePhoneDevice(r *http.Request, requireWrite, requireToday bool) (device, bool) {
	d, paired := pairedDevice(r)
	if !paired {
		return device{}, false
	}
	if _, managed := r.Context().Value(phoneConnKey{}).(*phoneConn); !managed || phoneForwarded(r) {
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
	if requireWrite && (!slices.Contains(live.Scope, scopeTeamWrite) || !live.TeamWrite) {
		return device{}, false
	}
	if requireToday {
		set := s.newScopeSet(live.Scope)
		if !hasTodayReadScope(set) {
			return device{}, false
		}
	}
	return live, true
}

// auditPhoneTeam records add/start/stop/remove and refusals with the phone's id
// and name (never message text). Addition H: audit failures are logged without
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
