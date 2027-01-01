// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"context"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/agentpool"
)

// A-144: Any text from an agent drawn on /team/ (task, name) is rendered as
// text, never as HTML.
func TestTeamPageInertText(t *testing.T) {
	h, s, owner, p := setupTeamTestEnv(t)
	if _, err := p.Bind(context.Background(), "yara-tm"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Lease(context.Background(), agentpool.Request{
		Member: "yara-tm", Role: "worker", Repo: t.TempDir(),
		Task: `<script>window.__teamXss=1</script> <img src=x onerror="window.__teamXss=2">`,
	}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	_ = s

	alloc, acancel := chromedp.NewExecAllocator(context.Background(), browserOpts()...)
	t.Cleanup(acancel)
	ctx, cancel := chromedp.NewContext(alloc)
	t.Cleanup(cancel)
	ctx, tcancel := context.WithTimeout(ctx, 45*time.Second)
	t.Cleanup(tcancel)

	var xss int
	var text string
	if err := chromedp.Run(ctx,
		network.SetCookie(sessionCookie, owner.Value).WithDomain(u.Hostname()).WithPath("/"),
		chromedp.Navigate(srv.URL+"/team/"),
		chromedp.Click(`[data-view="members"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`.tm-card`, chromedp.ByQuery),
		chromedp.Evaluate(`window.__teamXss || 0`, &xss),
		chromedp.Text(`#team-list`, &text, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	if xss != 0 {
		t.Fatalf("team page executed script from agent task (xss=%d)", xss)
	}
	if !strings.Contains(text, "<script>") {
		t.Fatalf("expected script tag rendered as inert text, got %q", text)
	}
}

// A-146: Browser e2e on /team/: see a working member, stop it, add one, remove
// one, with plain confirm questions in between and no technical jargon.
func TestTeamPageEndToEnd(t *testing.T) {
	h, _, owner, p := setupTeamTestEnv(t)
	if _, err := p.Bind(context.Background(), "yara-tm"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Lease(context.Background(), agentpool.Request{
		Member: "yara-tm", Role: "worker", Repo: t.TempDir(),
		Task: "Update weekly report",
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
	ctx, tcancel := context.WithTimeout(ctx, 60*time.Second)
	t.Cleanup(tcancel)

	var bodyText string
	if err := chromedp.Run(ctx,
		network.SetCookie(sessionCookie, owner.Value).WithDomain(u.Hostname()).WithPath("/"),
		chromedp.Navigate(srv.URL+"/team/"),
		chromedp.Click(`[data-view="members"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`.tm-card`, chromedp.ByQuery),
		chromedp.Text(`#team-page`, &bodyText, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(bodyText, "Yara") || !strings.Contains(bodyText, "Working on: Update weekly report") {
		t.Fatalf("expected working Yara with task, got %q", bodyText)
	}
	lower := strings.ToLower(bodyText)
	for _, jargon := range []string{"lease", "pool", "bind", "seat", "secret-model"} {
		if strings.Contains(lower, jargon) {
			t.Fatalf("team page must not show jargon %q: %s", jargon, bodyText)
		}
	}

	if dir := os.Getenv("TEAM_SCREENSHOT_DIR"); dir != "" {
		var buf []byte
		if err := chromedp.Run(ctx,
			chromedp.EmulateViewport(1280, 800),
			chromedp.Sleep(150*time.Millisecond),
			chromedp.FullScreenshot(&buf, 90),
		); err == nil {
			_ = os.WriteFile(filepath.Join(dir, "team-page.png"), buf, 0o644)
		}
	}

	// Stop Yara with plain confirmation.
	var confirmQ, statusMsg string
	if err := chromedp.Run(ctx,
		chromedp.Click(`.tm-card[data-member="yara-tm"] .tm-actions button`, chromedp.ByQuery),
		chromedp.WaitVisible(`#team-confirm`, chromedp.ByQuery),
		chromedp.Text(`#team-confirm-text`, &confirmQ, chromedp.ByQuery),
		chromedp.Click(`#team-confirm-yes`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelector('#team-list')?.innerText.includes('Free')`, nil, chromedp.WithPollingInterval(50*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Text(`#team-status`, &statusMsg, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("stop flow failed: %v", err)
	}
	if !strings.Contains(confirmQ, "Stop Yara") || !strings.Contains(statusMsg, "stopped") {
		t.Fatalf("unexpected stop confirm/status: q=%q s=%q", confirmQ, statusMsg)
	}

	// Add Silas with plain confirmation. Stop had scrolled the page down, and the
	// button would be half under the fixed header.
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`scrollTo(0,0)`, nil),
		chromedp.Click(`#team-add-btn`, chromedp.ByQuery),
		chromedp.WaitVisible(`#team-picker .tm-card[data-member="silas-tm"] .tm-btn`, chromedp.ByQuery),
		chromedp.Click(`#team-picker .tm-card[data-member="silas-tm"] .tm-btn`, chromedp.ByQuery),
		chromedp.WaitVisible(`#team-confirm`, chromedp.ByQuery),
		chromedp.Text(`#team-confirm-text`, &confirmQ, chromedp.ByQuery),
		chromedp.Click(`#team-confirm-yes`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelector('#team-list')?.innerText.includes('Silas')`, nil, chromedp.WithPollingInterval(50*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
	); err != nil {
		var listText, stText, pickText string
		_ = chromedp.Run(ctx,
			chromedp.Text(`#team-list`, &listText, chromedp.ByQuery),
			chromedp.Text(`#team-status`, &stText, chromedp.ByQuery),
			chromedp.Text(`#team-picker`, &pickText, chromedp.ByQuery),
		)
		t.Fatalf("add flow failed: %v (confirm=%q status=%q list=%q picker=%q)", err, confirmQ, stText, listText, pickText)
	}
	if !strings.Contains(confirmQ, "Add Silas") {
		t.Fatalf("unexpected add confirm: %q", confirmQ)
	}

	// Remove Yara with plain confirmation.
	if err := chromedp.Run(ctx,
		chromedp.Click(`.tm-card[data-member="yara-tm"] .tm-actions button`, chromedp.ByQuery),
		chromedp.WaitVisible(`#team-confirm`, chromedp.ByQuery),
		chromedp.Text(`#team-confirm-text`, &confirmQ, chromedp.ByQuery),
		chromedp.Click(`#team-confirm-yes`, chromedp.ByQuery),
		chromedp.Poll(`!document.querySelector('#team-list')?.innerText.includes('Yara')`, nil, chromedp.WithPollingInterval(50*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
	); err != nil {
		t.Fatalf("remove flow failed: %v", err)
	}
	if !strings.Contains(confirmQ, "Remove Yara") {
		t.Fatalf("unexpected remove confirm: %q", confirmQ)
	}
}

func TestTeamNamedButtons(t *testing.T) {
	h, _, owner, p := setupTeamTestEnv(t)
	if _, err := p.Bind(t.Context(), "yara-tm"); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	alloc, stop := chromedp.NewExecAllocator(t.Context(), browserOpts()...)
	defer stop()
	ctx, cancel := chromedp.NewContext(alloc)
	defer cancel()
	ctx, timeout := context.WithTimeout(ctx, 12*time.Second)
	defer timeout()
	if err := chromedp.Run(ctx,
		network.SetCookie(sessionCookie, owner.Value).WithURL(srv.URL).WithPath("/"),
		chromedp.Navigate(srv.URL+"/team/"),
		chromedp.Click(`[data-view="members"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`//*[@data-member="yara-tm"]//button[normalize-space(.)="Start"]`, chromedp.BySearch),
		chromedp.Click(`//*[@data-member="yara-tm"]//button[normalize-space(.)="Status"]`, chromedp.BySearch),
		chromedp.Poll(`document.body.innerText.includes("No open or saved sessions.")`, nil),
	); err != nil {
		t.Fatal(err)
	}
}
