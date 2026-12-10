// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/team"
)

// The decisions contract (Sprint 824 S7). A shaped app lists the decisions it
// needs from its owner at GET /decisions.json (schema dhnt.decisions/v1) and
// takes the chosen option at POST /decisions/{id} as {"option": ID}. The app
// server runs contained and cannot reach the owner's chain of command, so the
// console, which acts for the owner, raises each pending decision as a typed
// approval request and posts the answer back.
//
// Trust: the app is less trusted than the console. Only an app whose data is
// app-wide ("data": "app") is bridged: its server runs the owner's revision on
// the owner's data whoever calls, so no visitor's own code or data can put a
// decision in the owner's queue. A decision starts at the owner; the app may
// name a chain link to delegate it to ("at"), honoured only when the owner
// scoped that role to this app (bashy team add ROLE --scope app:NAME).
// The owner's rules for the app apply (--app). Each sync reads a bounded
// body and raises a bounded number of decisions.

// DecisionsSchema is the schema of an app's GET /decisions.json.
const DecisionsSchema = "dhnt.decisions/v1"

const (
	maxDecisionsBody    = 256 << 10
	maxDecisionsPerSync = 20
	// writeSyncEvery and readSyncEvery bound how often requests to one app
	// read its decisions: writes that may add one, and reads that re-attach a
	// waiter to a decision raised before the console restarted.
	writeSyncEvery = 2 * time.Second
	readSyncEvery  = time.Minute
	// settledFor is how long a decided, cancelled or expired decision is not
	// raised again, so a cancel sticks while the app still lists it.
	settledFor = 24 * time.Hour
)

type appDecisionOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

type appDecision struct {
	ID        string              `json:"id"`
	Title     string              `json:"title"`
	Options   []appDecisionOption `json:"options"`
	Recommend string              `json:"recommend"`
	// At is the chain link the owner delegates this decision to; empty means
	// the owner decides.
	At string `json:"at"`
	// Fields are numeric facts for the owner's rules, as name=value:unit.
	Fields []string `json:"fields"`
	Risk   []string `json:"risk"`
}

type appDecisions struct {
	Schema    string        `json:"schema"`
	Decisions []appDecision `json:"decisions"`
}

// decisionBridge tracks, per app decision key, a running waiter, an answer
// still to post, and recently settled keys; and per app, the last sync.
type decisionBridge struct {
	mu      sync.Mutex
	waiting map[string]bool
	answers map[string]string    // key -> option not yet posted
	settled map[string]time.Time // key -> when it was settled
	synced  map[string]time.Time // app -> last sync
}

func decisionKey(app, id string) string { return "app:" + app + "/" + id }

// bridgeDecisions runs after the console served a request to an app-wide app:
// it posts answers that waited for the server, and reads new decisions when a
// write the owner did not make may have added one (or now and then on reads).
func (s *shapedServers) bridgeDecisions(a *shapedApp, p *serverProc, write bool) {
	if a.ownerPrincipal() != osPrincipal(currentOSUser()) {
		return // the console raises requests only for its own user
	}
	every := readSyncEvery
	if write {
		every = writeSyncEvery
	}
	// Writes and reads keep separate windows: a read that just synced must
	// not swallow the sync a write right after it needs.
	kind := "read"
	if write {
		kind = "write"
	}
	sync := s.decisions.due(a.name+"\x00"+kind, time.Now(), every)
	if !sync && !s.decisions.hasAnswers(a.name) {
		return
	}
	p.touch(1)
	go func() {
		defer p.touch(-1)
		s.flushDecisions(a, p)
		if sync {
			s.syncDecisions(a, p)
		}
	}()
}

// syncDecisions reads the app's pending decisions as its owner and raises
// each new one. An app without the contract answers 404 and is skipped.
func (s *shapedServers) syncDecisions(a *shapedApp, p *serverProc) {
	owner := appFacet{Kind: FacetOwner, Principal: a.ownerPrincipal()}
	var doc appDecisions
	if err := decisionCall(p, owner, http.MethodGet, "/decisions.json", nil, &doc); err != nil || doc.Schema != DecisionsSchema {
		return
	}
	raised := 0
	for _, d := range doc.Decisions {
		if raised >= maxDecisionsPerSync {
			slog.Warn("app decision: too many pending decisions; the rest wait for the next sync", "app", a.name, "limit", maxDecisionsPerSync)
			return
		}
		if strings.TrimSpace(d.ID) == "" || strings.TrimSpace(d.Title) == "" || len(d.Options) == 0 {
			continue
		}
		key := decisionKey(a.name, d.ID)
		if !s.decisions.claim(key, time.Now()) {
			continue
		}
		raised++
		spec := ask.NeedSpec{Kind: "decision", Title: d.Title, Key: key, App: a.name, At: delegateLink(a.name, d.At),
			Risk: d.Risk, Refs: []string{key}}
		for _, o := range d.Options {
			spec.Options = append(spec.Options, ask.ApprovalOption{ID: o.ID, Name: o.Label})
		}
		if slices.ContainsFunc(d.Options, func(o appDecisionOption) bool { return o.ID == d.Recommend }) {
			spec.Recommend = d.Recommend
		}
		for _, f := range d.Fields {
			if fv, err := ask.ParseFieldValue(f); err == nil {
				spec.Fields = append(spec.Fields, fv)
			}
		}
		r, err := ask.RaiseNeed(spec)
		if err != nil {
			slog.Warn("app decision: cannot raise it to the owner's chain", "app", a.name, "decision", d.ID, "err", err)
			s.decisions.settle(key, time.Now()) // back off instead of retrying on every write
			continue
		}
		go s.awaitDecision(a, p, key, d.ID, r.ID)
	}
}

// delegateLink honours an app's "at" only for a role the owner scoped to this
// app; otherwise the decision starts at the owner.
func delegateLink(app, at string) string {
	at = strings.TrimSpace(at)
	if at == "" {
		return ""
	}
	if scope, ok := team.RoleScope(at); ok && scope == "app:"+app {
		return at
	}
	slog.Warn("app decision: ignoring a delegate link the owner did not scope to this app; the owner decides",
		"app", app, "at", at, "fix", "bashy team add "+at+" --reports-to steward --scope app:"+app)
	return ""
}

// awaitDecision waits for the answer and posts it to the app. When the
// server that asked has stopped, the answer waits for the app's next request.
// A cancelled or expired request is settled: it is not raised again soon.
func (s *shapedServers) awaitDecision(a *shapedApp, p *serverProc, key, id, requestID string) {
	d, err := ask.WaitDecision(context.Background(), requestID)
	if err != nil {
		s.decisions.settle(key, time.Now())
		return
	}
	// The chosen option, else the plain verdict ("allow" or "deny"): the app
	// maps allow to its recommendation and deny to its refusal.
	option := d.OptionID
	if option == "" {
		option = d.Verdict
	}
	if s.postDecision(a, p, id, option) {
		s.decisions.settle(key, time.Now())
	} else {
		s.decisions.defer_(key, option)
	}
}

// flushDecisions posts answers that arrived while the app's server was
// stopped. Each key stays claimed until its answer is posted.
func (s *shapedServers) flushDecisions(a *shapedApp, p *serverProc) {
	prefix := "app:" + a.name + "/"
	for key, option := range s.decisions.take(prefix) {
		if s.postDecision(a, p, strings.TrimPrefix(key, prefix), option) {
			s.decisions.settle(key, time.Now())
		} else {
			s.decisions.defer_(key, option)
		}
	}
}

func (s *shapedServers) postDecision(a *shapedApp, p *serverProc, id, option string) bool {
	select {
	case <-p.exited:
		return false
	default:
	}
	owner := appFacet{Kind: FacetOwner, Principal: a.ownerPrincipal()}
	body, _ := json.Marshal(map[string]string{"option": option})
	if err := decisionCall(p, owner, http.MethodPost, "/decisions/"+url.PathEscape(id), body, nil); err != nil {
		slog.Warn("app decision: the app did not take the answer", "app", a.name, "decision", id, "err", err)
		return false
	}
	return true
}

func decisionCall(p *serverProc, facet appFacet, method, path string, body []byte, out any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "http://"+p.addr+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	setFacetHeaders(req.Header, facet)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return &decisionHTTPError{resp.StatusCode}
	}
	if out != nil {
		return json.NewDecoder(io.LimitReader(resp.Body, maxDecisionsBody)).Decode(out)
	}
	return nil
}

type decisionHTTPError struct{ code int }

func (e *decisionHTTPError) Error() string { return "HTTP " + http.StatusText(e.code) }

// claim reserves key for one waiter: false when one runs, an answer waits,
// or the key was settled within settledFor.
func (b *decisionBridge) claim(key string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.waiting == nil {
		b.waiting = map[string]bool{}
	}
	if b.waiting[key] {
		return false
	}
	if _, pending := b.answers[key]; pending {
		return false
	}
	if at, ok := b.settled[key]; ok && now.Sub(at) < settledFor {
		return false
	}
	b.waiting[key] = true
	return true
}

// settle ends key's wait and keeps it from being raised again for settledFor.
func (b *decisionBridge) settle(key string, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.waiting, key)
	if b.settled == nil {
		b.settled = map[string]time.Time{}
	}
	for k, at := range b.settled {
		if now.Sub(at) >= settledFor {
			delete(b.settled, k)
		}
	}
	b.settled[key] = now
}

// defer_ keeps an answer for the app's next run; the key stays claimed.
func (b *decisionBridge) defer_(key, option string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.answers == nil {
		b.answers = map[string]string{}
	}
	if b.waiting == nil {
		b.waiting = map[string]bool{}
	}
	b.answers[key] = option
	b.waiting[key] = true
}

// take hands over the answers waiting for an app; their keys stay claimed.
func (b *decisionBridge) take(prefix string) map[string]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := map[string]string{}
	for k, v := range b.answers {
		if strings.HasPrefix(k, prefix) {
			out[k] = v
			delete(b.answers, k)
		}
	}
	return out
}

func (b *decisionBridge) hasAnswers(app string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for k := range b.answers {
		if strings.HasPrefix(k, "app:"+app+"/") {
			return true
		}
	}
	return false
}

// due reports whether app has not synced within every, and marks it synced
// now when so.
func (b *decisionBridge) due(app string, now time.Time, every time.Duration) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.synced == nil {
		b.synced = map[string]time.Time{}
	}
	if last, ok := b.synced[app]; ok && now.Sub(last) < every {
		return false
	}
	b.synced[app] = now
	return true
}
