// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"context"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/room"
)

// A-152: on /team/, a member whose plan limit is used up shows plain words
// with the local reset time (or without a time when unknown), and one
// button ends the work.
func TestTeamPageShowsLimitStop(t *testing.T) {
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
	reset := time.Now().Add(90 * time.Minute).Truncate(time.Minute)
	wantHM := reset.Local().Format("15:04")
	card := room.Card{ID: sess.ID, Member: "yara-tm", Tool: "claude", PID: os.Getpid(), Joined: time.Now().UTC().Format(time.RFC3339Nano)}
	if err := room.Join(card); err != nil {
		t.Fatal(err)
	}
	if err := room.SetTurn(card, &room.TurnStop{
		State:  "limit",
		Reason: "Usage limit reached",
		Since:  time.Now().UTC().Add(-2 * time.Minute),
		Reset:  reset.UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)

	alloc, acancel := chromedp.NewExecAllocator(context.Background(), browserOpts()...)
	t.Cleanup(acancel)
	ctx, cancel := chromedp.NewContext(alloc)
	t.Cleanup(cancel)
	ctx, tcancel := context.WithTimeout(ctx, 45*time.Second)
	t.Cleanup(tcancel)

	var text string
	if err := chromedp.Run(ctx,
		network.SetCookie(sessionCookie, owner.Value).WithDomain(u.Hostname()).WithPath("/"),
		chromedp.Navigate(srv.URL+"/team/"),
		chromedp.WaitVisible(`.tm-card`, chromedp.ByQuery),
		chromedp.Text(`.tm-card[data-member="yara-tm"]`, &text, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	want := "Stopped: the plan's limit is used up until " + wantHM
	if !strings.Contains(text, want) {
		t.Fatalf("expected %q in card text, got %q", want, text)
	}
	if err := chromedp.Run(ctx,
		clickStill(`.tm-card[data-member="yara-tm"] .tm-actions button`),
		chromedp.WaitVisible(`#team-confirm`, chromedp.ByQuery),
		chromedp.Text(`#team-confirm`, &text, chromedp.ByQuery),
		clickStill(`#team-confirm-yes`),
		chromedp.Poll(`document.querySelector('#team-status').textContent === 'Yara was stopped.'`, nil, chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("end the work: %v", err)
	}
	room.Leave(card.ID) // its app closes
	if err := chromedp.Run(ctx, chromedp.Navigate(srv.URL+"/team/"),
		chromedp.WaitVisible(`.tm-card[data-member="yara-tm"][data-state="free"]`, chromedp.ByQuery)); err != nil {
		t.Fatalf("not free after the app closed: %v", err)
	}
	if !strings.Contains(text, "End the work of Yara?") || !strings.Contains(text, "when the limit is reset") {
		t.Fatalf("question = %q", text)
	}
}
