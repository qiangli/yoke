// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/room"
)

// A-150: /api/team carries the active stop state, safe reason and reset time
// for a pool-leased member whose plan limit is used up; Stop still releases it.
func TestTeamPageAPILimitStop(t *testing.T) {
	h, _, owner, p := setupTeamTestEnv(t)
	if _, err := p.Bind(context.Background(), "yara-tm"); err != nil {
		t.Fatal(err)
	}
	sess, err := p.Lease(context.Background(), agentpool.Request{
		Member: "yara-tm", Role: "worker", Repo: t.TempDir(), Task: "Draft update",
	})
	if err != nil {
		t.Fatal(err)
	}
	reset := time.Now().UTC().Add(90 * time.Minute).Truncate(time.Minute)
	card := room.Card{ID: sess.ID, Member: "yara-tm", Tool: "claude", PID: os.Getpid(), Joined: time.Now().UTC().Format(time.RFC3339Nano)}
	if err := room.Join(card); err != nil {
		t.Fatal(err)
	}
	if err := room.SetTurn(card, &room.TurnStop{
		State:  "limit",
		Reason: "Usage limit reached",
		Since:  time.Now().UTC().Add(-2 * time.Minute),
		Reset:  reset,
	}); err != nil {
		t.Fatal(err)
	}

	w := teamReq(h, http.MethodGet, "/api/team", "127.0.0.1:8080", "", "", owner, false)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/team = %d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Members []teamMemberView `json:"members"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Members) != 1 {
		t.Fatalf("expected 1 member, got %+v", resp.Members)
	}
	m := resp.Members[0]
	if m.StopState != "limit" || !m.StopReset.Equal(reset) || m.StopReason != "Usage limit reached" {
		t.Fatalf("expected limit stop on /api/team member, got %+v", m)
	}

	// Stop still releases the member.
	sw := teamReq(h, http.MethodPost, "/api/team/stop", "127.0.0.1:8080", "http://127.0.0.1:8080", `{"name":"yara-tm"}`, owner, false)
	if sw.Code != http.StatusOK {
		t.Fatalf("POST /api/team/stop = %d body=%s", sw.Code, sw.Body.String())
	}
}
