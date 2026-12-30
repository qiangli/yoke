package weave

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/hostauth"
)

// Only the transient Today namespace can request chat. A general gateway
// run has a different task ID even when the caller supplies the same key.
func validTodayDirective(ev Event, d gatewayDirective, owner string) bool {
	id, err := uuid.Parse(d.TaskID)
	age := time.Since(ev.Created)
	if ev.Kind != "directive" || err != nil || id.Version() != 8 || id[7] != 0x74 || d.IdempotencyKey != d.TaskID || age > 30*time.Second || age < -5*time.Second ||
		owner == "" || !strings.EqualFold(ev.Author, owner) || d.Verb != "run" || d.Args.Tool != "today_chat" || len(d.Args.Argv) != 0 || d.Args.Today == nil || !d.Args.Today.Valid() {
		return false
	}
	if d.Args.Today.IsBoardRead() {
		// Check the raw envelope too. The general gateway argument struct
		// otherwise silently accepts unrelated fields alongside the read.
		var wire struct {
			Args map[string]json.RawMessage `json:"args"`
		}
		if json.Unmarshal(ev.Detail, &wire) != nil || len(wire.Args) != 2 || wire.Args["tool"] == nil || wire.Args["today"] == nil {
			return false
		}
	}
	return ev.ID == uuid.NewSHA1(uuid.NameSpaceURL, []byte("cloudbox:mcp:directive:"+ev.Author+":"+d.TaskID)).String()
}

func (g *gatewayConductor) todayChat(ctx context.Context, ev Event, d gatewayDirective) error {
	if !validTodayDirective(ev, d, fleet.PairedOwnerEmail()) {
		return errTodayRefused
	}
	if admitted, owner := g.admission(ctx, "bashy-mcp", ev.Author); !admitted || !owner {
		return errTodayRefused
	}
	human, err := hostauth.CurrentUser()
	if err != nil || human == "" {
		return errTodayRefused
	}
	// The outpost owns ctx for its lifetime. Let the next drain handle
	// reads while this turn runs, even if the assistant takes several minutes.
	var reply any
	if d.Args.Today.IsBoardRead() {
		reply, err = TodayBoardRead(*d.Args.Today, human)
	} else {
		reply, err = d.Args.Today.Run(ctx, human, &g.wg)
	}
	if err != nil {
		reply = map[string]any{"ok": false}
	}
	body, err := json.Marshal(reply)
	if err != nil || len(body) > 1<<20 {
		return errTodayRefused
	}
	if err := g.emit(ctx, d.TaskID, "result", map[string]any{"text": string(body), "exit": 0}); err != nil {
		return errors.New("Brief reply unavailable")
	}
	return nil
}

var errTodayRefused = errors.New("Brief chat refused")

// DrainAttachedToday accepts only a current local attachment. Never hand
// satellite requests to the general command runner or its durable outbox.
func DrainAttachedToday(ctx context.Context, base, token, host string) error {
	if base == "" || token == "" || host == "" {
		return errTodayRefused
	}
	matched := false
	for _, a := range fleet.Attachments() {
		name := a.Host
		if name == "" && a.Tunnel != nil {
			name = a.Tunnel.AgentName
		}
		if name == host && a.Endpoint == base && a.Token == token {
			matched = true
			break
		}
	}
	if !matched {
		return errTodayRefused
	}
	client := NewHTTPSessionClient(base, token)
	client.HTTP.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	reqs, err := fetchRequestBatch(ctx, client, "/api/v1/outpost/requests?today_chat=1")
	if err != nil {
		return errTodayRefused
	}
	g := newGatewayConductor(client, "")
	for _, req := range reqs {
		var d gatewayDirective
		if json.Unmarshal(req.Event.Detail, &d) != nil || d.TaskID != req.TaskID || d.Host != host {
			continue
		}
		switch d.Args.Tool {
		case "today_chat":
			if err := g.todayChat(ctx, req.Event, d); err != nil {
				return err
			}
		case "today_answer":
			if err := g.todayAnswer(ctx, req.Event, d); err != nil {
				return err
			}
		}
	}
	return nil
}
