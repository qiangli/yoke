// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/qiangli/yoke/pkg/ask"
)

// The decisions contract (Sprint 824 S7). A shaped app lists the decisions it
// needs from its owner at GET /decisions.json (schema dhnt.decisions/v1) and
// takes the chosen option at POST /decisions/{id} as {"option": ID}. The app
// server runs contained and cannot reach the owner's chain of command, so the
// console, which acts for the owner, raises each pending decision as a typed
// approval request and posts the answer back. A decision starts at the owner
// unless the app names a chain link to delegate it to ("at"); from there it
// climbs the chain by the usual rules. The owner's rules for the app apply
// (--app), so a rule can answer it at once.

// DecisionsSchema is the schema of an app's GET /decisions.json.
const DecisionsSchema = "dhnt.decisions/v1"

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

// decisionBridge remembers, per app decision key, that a waiter runs and the
// answer still to be posted when the app's server was not running.
type decisionBridge struct {
	mu      sync.Mutex
	waiting map[string]bool
	answers map[string]string    // key -> option not yet posted
	synced  map[string]time.Time // app -> last sync
}

func decisionKey(app, id string) string { return "app:" + app + "/" + id }

// syncDecisions reads the app's pending decisions as its owner and raises
// each new one. It runs after a write the owner did not make, such as a
// visitor's booking; an app without the contract answers 404 and is skipped.
func (s *shapedServers) syncDecisions(a *shapedApp, p *serverProc) {
	owner := appFacet{Kind: FacetOwner, Principal: a.ownerPrincipal()}
	var doc appDecisions
	if err := decisionCall(p, owner, http.MethodGet, "/decisions.json", nil, &doc); err != nil || doc.Schema != DecisionsSchema {
		return
	}
	for _, d := range doc.Decisions {
		if strings.TrimSpace(d.ID) == "" || strings.TrimSpace(d.Title) == "" || len(d.Options) == 0 {
			continue
		}
		key := decisionKey(a.name, d.ID)
		if !s.decisions.claim(key) {
			continue
		}
		spec := ask.NeedSpec{Kind: "decision", Title: d.Title, Recommend: d.Recommend, Key: key,
			App: a.name, At: d.At, Risk: d.Risk, Refs: []string{key}}
		for _, o := range d.Options {
			spec.Options = append(spec.Options, ask.ApprovalOption{ID: o.ID, Name: o.Label})
		}
		for _, f := range d.Fields {
			if fv, err := ask.ParseFieldValue(f); err == nil {
				spec.Fields = append(spec.Fields, fv)
			}
		}
		r, err := ask.RaiseNeed(spec)
		if err != nil {
			slog.Warn("app decision: cannot raise it to the owner's chain", "app", a.name, "decision", d.ID, "err", err)
			s.decisions.release(key)
			continue
		}
		go s.awaitDecision(a, p, key, d.ID, r.ID)
	}
}

// awaitDecision waits for the answer and posts it to the app. When the
// server that asked has stopped, the answer waits for the app's next request.
func (s *shapedServers) awaitDecision(a *shapedApp, p *serverProc, key, id, requestID string) {
	defer s.decisions.release(key)
	d, err := ask.WaitDecision(context.Background(), requestID)
	if err != nil {
		return
	}
	// The chosen option, else the plain verdict ("allow" or "deny"): the app
	// maps allow to its recommendation and deny to its refusal.
	option := d.OptionID
	if option == "" {
		option = d.Verdict
	}
	if !s.postDecision(a, p, id, option) {
		s.decisions.defer_(key, option)
	}
}

// flushDecisions posts answers that arrived while the app's server was
// stopped; serveServer calls it whenever the app runs again.
func (s *shapedServers) flushDecisions(a *shapedApp, p *serverProc) {
	for key, option := range s.decisions.take("app:" + a.name + "/") {
		if !s.postDecision(a, p, strings.TrimPrefix(key, "app:"+a.name+"/"), option) {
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
	err := decisionCall(p, owner, http.MethodPost, "/decisions/"+url.PathEscape(id), body, nil)
	if err != nil {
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
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

type decisionHTTPError struct{ code int }

func (e *decisionHTTPError) Error() string { return "HTTP " + http.StatusText(e.code) }

// resyncEvery bounds the decision syncs a busy app's reads cause.
const resyncEvery = time.Minute

// due reports whether app has not synced its decisions within resyncEvery,
// and marks it synced now when so.
func (b *decisionBridge) due(app string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.synced == nil {
		b.synced = map[string]time.Time{}
	}
	if last, ok := b.synced[app]; ok && now.Sub(last) < resyncEvery {
		return false
	}
	b.synced[app] = now
	return true
}

func (b *decisionBridge) claim(key string) bool {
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
	b.waiting[key] = true
	return true
}

func (b *decisionBridge) release(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.waiting, key)
}

func (b *decisionBridge) defer_(key, option string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.answers == nil {
		b.answers = map[string]string{}
	}
	b.answers[key] = option
}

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
