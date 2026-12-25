package weave

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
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
	if err != nil || id.Version() != 8 || id[7] != 0x74 || d.IdempotencyKey != d.TaskID || age > 30*time.Second || age < -5*time.Second ||
		owner == "" || !strings.EqualFold(ev.Author, owner) || d.Verb != "run" || d.Args.Tool != "today_chat" || len(d.Args.Argv) != 0 || d.Args.Today == nil || !d.Args.Today.Valid() {
		return false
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
	// A short-lived drain may exit after emitting the receipt. Keep this
	// process alive for the assistant turn, with no durable gateway outbox.
	var turns sync.WaitGroup
	defer turns.Wait()
	reply, err := d.Args.Today.Run(ctx, human, &turns)
	if err != nil {
		reply = map[string]any{"ok": false}
	}
	body, err := json.Marshal(reply)
	if err != nil || len(body) > 1<<20 {
		return errTodayRefused
	}
	return g.emit(ctx, d.TaskID, "result", map[string]any{"text": string(body), "exit": 0})
}

var errTodayRefused = errors.New("Today chat refused")
