//go:build verifydom

package webconsole

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
)

// A request card takes a long reason, and opens the chat with the asker with a
// reference that is written but not sent. The request stays open.
func TestNeedsDiscuss(t *testing.T) {
	for _, size := range []struct {
		name          string
		width, height int64
	}{{"phone", 390, 844}, {"desktop", 1280, 900}} {
		t.Run(size.name, func(t *testing.T) { needsDiscuss(t, size.width, size.height) })
	}
}

func needsDiscuss(t *testing.T, width, height int64) {
	stubFilterBoard(t)
	isolateNeedsStore(t)
	r := raiseNeed(t, ask.NeedSpec{Kind: ask.NeedDecision, Title: "Ship the check-in hotfix?",
		Options: []ask.ApprovalOption{{ID: "ship", Name: "Ship now"}, {ID: "hold"}}, Recommend: "ship"})
	var gone atomic.Bool
	var writes, age atomic.Int32
	update := make(chan struct{}, 1)
	base, ctx, errs := todayDOMEnv(t, "<p>Feed</p>", func(next http.Handler) http.Handler {
		board := func(req *http.Request) map[string]any {
			v := boardMapThrough(next, req)
			v["can_answer"] = true
			delete(v, "outposts")
			for _, n := range v["needs_you"].([]any) {
				n.(map[string]any)["age_seconds"] = 60 * (1 + int(age.Load()))
			}
			return v
		}
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method == http.MethodPost && (strings.Contains(req.URL.Path, "/needs/") || strings.HasPrefix(req.URL.Path, "/api/today/chat")) {
				writes.Add(1)
			}
			switch {
			case req.URL.Path == "/api/sprint/stream":
				writeStreamSnapshot(w, board(req))
				select {
				case <-update:
					age.Add(1)
					writeStreamSnapshot(w, board(req))
				case <-req.Context().Done():
					return
				}
				<-req.Context().Done()
			case req.Method == http.MethodGet && req.URL.Path == "/api/sprint/needs":
				v := board(req.Clone(req.Context()))
				json.NewEncoder(w).Encode(v)
			case req.URL.Path == "/api/today/chat/messages":
				seats := []any{map[string]any{"id": "assistant", "agent_key": "as", "name": "Ada", "live": true}}
				if !gone.Load() {
					seats = append(seats, map[string]any{"id": "manager:1", "agent_key": "mg", "name": "mgr-741", "live": true})
				}
				json.NewEncoder(w).Encode(map[string]any{"seats": seats, "messages": []any{}})
			default:
				next.ServeHTTP(w, req)
			}
		})
	})
	const card = `#bd-needs .bd-need`
	const box = card + ` textarea`
	typed := strings.Repeat("one more line of the reason\n", 9) + "last"
	quoted := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	poll := func(expr string) chromedp.Action {
		return chromedp.Poll(expr, nil, chromedp.WithPollingTimeout(10*time.Second))
	}
	kept := poll(`document.querySelector('` + box + `')?.value === ` + quoted(typed))
	reference := `About your request "Ship the check-in hotfix?" (#` + r.ID[:8] + `): `
	written := poll(`document.querySelector('#today-chat-input')?.value === ` + quoted(reference))
	var look struct {
		Rows                    int
		Font, Box, Wide, Tall   float64
		Resize, Words, Overflow string
	}
	var start, grown, half float64
	if err := chromedp.Run(ctx,
		chromedp.EmulateViewport(width, height),
		chromedp.Navigate(base+"/sprint/#needs"),
		chromedp.WaitVisible(box, chromedp.ByQuery),
		chromedp.Evaluate(`(() => { const t = document.querySelector('`+box+`'), a = document.querySelector('`+card+` a.discuss'),
			s = getComputedStyle(t), r = a.getBoundingClientRect();
			return {Rows: t.rows, Font: parseFloat(s.fontSize), Box: t.offsetHeight, Wide: r.width, Tall: r.height,
				Resize: s.resize, Words: a.innerText.trim(), Overflow: ''}; })()`, &look),
		chromedp.Evaluate(`document.querySelector('`+box+`').offsetHeight`, &start),
		chromedp.SendKeys(box, typed, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('`+box+`').offsetHeight`, &grown),
		chromedp.Evaluate(`innerHeight / 2`, &half),
	); err != nil {
		t.Fatal(err)
	}
	if look.Rows != 3 || look.Font < 16 || look.Resize != "vertical" || look.Wide < 120 || look.Tall > 100 || look.Tall < 44 || look.Words != "Discuss with mgr-741" {
		t.Errorf("card = %+v", look)
	}
	if grown <= start || grown > half+1 {
		t.Errorf("box height %v after typing, was %v, half the screen is %v", grown, start, half)
	}
	update <- struct{}{}
	if err := chromedp.Run(ctx,
		// An update that arrives while the person is elsewhere on the page.
		chromedp.Evaluate(`document.activeElement.blur()`, nil),
		chromedp.Sleep(300*time.Millisecond), kept,
		chromedp.Evaluate(`document.querySelector('`+card+`').scrollIntoView()`, nil),
		clickStill(card+` a.discuss`),
		chromedp.WaitVisible(`#today-chat-input`, chromedp.ByQuery),
		written,
		poll(`document.querySelector('#today-chat-agent').innerText.includes('mgr-741')`),
		// The page beside the chat has filled by now; the field is still in view.
		chromedp.Sleep(time.Second),
		poll(`(() => { const r = document.querySelector('#today-chat-input').getBoundingClientRect(); return r.top > 0 && r.bottom <= innerHeight; })()`),
		// Not NavigateBack: a page restored whole fires no load event to wait
		// for, and its elements are not new ones to the driver.
		chromedp.Evaluate(`history.back()`, nil),
		chromedp.Sleep(time.Second),
		kept,
		poll(`(() => { const r = document.querySelector('`+card+`')?.getBoundingClientRect(); return !!r && r.height > 0 && r.top < innerHeight && r.bottom > 0; })()`),
	); err != nil {
		var where string
		chromedp.Run(ctx, chromedp.Evaluate(`location.href + ' | ' + (document.querySelector('#today-chat-input')?.value ?? '-') + ' | ' + document.body.innerText.slice(0, 600)`, &where))
		t.Fatal(err, " at ", where)
	}
	// The asker that no longer runs is said so, and its manager offered.
	gone.Store(true)
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`sessionStorage.clear()`, nil),
		chromedp.Navigate(base+"/sprint/#needs"),
		clickStill(card+` a.discuss`),
		chromedp.WaitVisible(`#today-chat-input`, chromedp.ByQuery),
		poll(`document.querySelector('#today-chat-notice')?.innerText.includes('mgr-741 is not running now.')`),
		clickStill(`#today-chat-boss`),
		written,
		poll(`document.querySelector('#today-chat-agent').innerText.includes('Ada')`),
	); err != nil {
		t.Fatal(err)
	}
	// On Today itself the chat opens where the person is.
	gone.Store(false)
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`sessionStorage.clear()`, nil),
		chromedp.Navigate(base+"/today/"),
		poll(`!!document.querySelector('#today-needs .discuss')?.offsetParent`),
		chromedp.Evaluate(`window.stayed = true`, nil),
		clickStill(`#today-needs .discuss`),
		written,
		poll(`window.stayed === true`),
	); err != nil {
		t.Fatal(err)
	}
	if open, err := ask.PendingNeeds(); err != nil || len(open) != 1 || writes.Load() != 0 {
		t.Errorf("pending = %d (%v), writes = %d; want the request open and nothing sent", len(open), err, writes.Load())
	}
	assertNoJSErrors(t, "needs discuss", errs())
}

// On a prefixed page (/h/NAME/...) without local Today, Discuss opens Meet with
// real editable text in the composer, names a stopped asker and offers its
// chain manager, keeps the typed reason on Back, and sends or decides nothing.
func TestNeedsDiscussPrefixed(t *testing.T) {
	stubFilterBoard(t)
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_FLEET_DIR", "")
	isolateNeedsStore(t)
	t.Setenv("BASHY_AGENT", "worker-1")
	cat := fleet.New()
	for _, name := range []string{"worker-1", "mgr-741"} {
		if err := cat.SaveAgent(fleet.Agent{Name: name, Nick: name, Tool: "claude", Model: "m1"}); err != nil {
			t.Fatal(err)
		}
	}
	r := raiseNeed(t, ask.NeedSpec{Kind: ask.NeedDecision, Title: "Ship the check-in hotfix?",
		Options: []ask.ApprovalOption{{ID: "ship", Name: "Ship now"}, {ID: "hold"}}, Recommend: "ship", Sprint: "1"})
	prevSeats := role.SprintSeats
	t.Cleanup(func() { role.SprintSeats = prevSeats })
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{{Number: 1, Open: true, Title: "Hotfix", Holder: "mgr-741", Liveness: role.LivenessLive}}, nil
	}
	workerCard := room.Card{ID: room.AgentClaimID("worker-1"), Member: "worker-1", Nick: "worker-1", PID: os.Getpid()}
	mgrCard := room.Card{ID: room.AgentClaimID("mgr-741"), Member: "mgr-741", Nick: "mgr-741", PID: os.Getpid()}
	if err := room.Join(workerCard); err != nil {
		t.Fatal(err)
	}
	if err := room.Join(mgrCard); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.Leave(workerCard.ID); room.Leave(mgrCard.ID) })
	const prefix = "/h/demo"
	const ssoSecret = "synthetic-prefixed-sso-secret"
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	if err := os.MkdirAll(filepath.Join(xdg, "matrix"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(xdg, "matrix", "agent.json"), []byte(`{"service_sso":{"apps":"`+ssoSecret+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var asVisitor atomic.Bool
	var writes atomic.Int32
	base, ctx, errs := domEnvWrapped(t, Options{}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rest, ok := strings.CutPrefix(r.URL.Path, prefix)
			if !ok {
				http.NotFound(w, r)
				return
			}
			if rest == "" {
				rest = "/"
			}
			user, rel := "owner@example.com", coopauth.RelOwner
			if asVisitor.Load() {
				user, rel = "shared-visitor@example.invalid", coopauth.RelMember
			}
			ts := strconv.FormatInt(time.Now().Unix(), 10)
			r2 := r.Clone(r.Context())
			r2.URL.Path = rest
			r2.URL.RawPath = ""
			r2.Header.Set(coopauth.HdrForwardedPrefix, prefix)
			r2.Header.Set(coopauth.HdrRemoteUser, user)
			r2.Header.Set(coopauth.HdrRemoteEmail, user)
			r2.Header.Set(coopauth.HdrIdentityTs, ts)
			idMac := hmac.New(sha256.New, []byte(ssoSecret))
			idMac.Write([]byte(user + "\n\n" + prefix + "\n" + ts))
			r2.Header.Set(coopauth.HdrIdentitySig, hex.EncodeToString(idMac.Sum(nil)))
			r2.Header.Set(coopauth.HdrRelationship, rel)
			relMac := hmac.New(sha256.New, []byte(ssoSecret))
			relMac.Write([]byte("v2\n" + rel + "\n\n\n\n" + user + "\n" + prefix + "\n" + ts))
			r2.Header.Set(coopauth.HdrRelationshipSig, hex.EncodeToString(relMac.Sum(nil)))
			req := r2
			if req.Method == http.MethodPost && (strings.Contains(req.URL.Path, "/needs/") || strings.HasSuffix(req.URL.Path, "/messages")) {
				writes.Add(1)
			}
			if req.URL.Path == "/api/sprint/stream" || (req.Method == http.MethodGet && req.URL.Path == "/api/sprint/needs") {
				v := boardMapThrough(next, req)
				v["can_answer"] = true
				delete(v, "outposts")
				if req.URL.Path == "/api/sprint/stream" {
					writeStreamSnapshot(w, v)
					<-req.Context().Done()
					return
				}
				json.NewEncoder(w).Encode(v)
				return
			}
			next.ServeHTTP(w, req)
		})
	})

	const card = `#bd-needs .bd-need`
	const box = card + ` textarea`
	const composer = `textarea[aria-label^="Message "]`
	typed := "Need the rollout notes before shipping."
	quoted := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	poll := func(expr string) chromedp.Action {
		return chromedp.Poll(expr, nil, chromedp.WithPollingTimeout(8*time.Second))
	}
	reference := `About your request "Ship the check-in hotfix?" (#` + r.ID[:8] + `): `
	kept := poll(`document.querySelector('` + box + `')?.value === ` + quoted(typed))
	written := poll(`document.querySelector('` + composer + `')?.value === ` + quoted(reference))

	// Warm browser launch once before per-step timeouts.
	if err := chromedp.Run(ctx); err != nil {
		t.Fatal(err)
	}
	step := func(name string, actions ...chromedp.Action) {
		t.Helper()
		sCtx, sCancel := context.WithTimeout(ctx, 15*time.Second)
		defer sCancel()
		if err := chromedp.Run(sCtx, actions...); err != nil {
			var where string
			_ = chromedp.Run(ctx, chromedp.Evaluate(`location.href + ' | ' + document.title + ' | ' + (document.querySelector('`+composer+`')?.value ?? '-') + ' | ' + (document.body?.innerText?.slice(0, 400) ?? '')`, &where))
			t.Fatalf("%s: %v at %q errs:%v", name, err, where, errs())
		}
	}
	step("load card",
		chromedp.EmulateViewport(390, 844),
		chromedp.Navigate(base+prefix+"/sprint/#needs"),
		chromedp.WaitVisible(box, chromedp.ByQuery),
		chromedp.SendKeys(box, typed, chromedp.ByQuery),
		kept,
	)
	step("open meet",
		clickStill(card+` a.discuss`),
		chromedp.WaitVisible(composer, chromedp.ByQuery),
		poll(`location.pathname.startsWith('`+prefix+`/meet/')`),
		poll(`!document.querySelector('`+composer+`')?.disabled`),
		written,
		poll(`!document.querySelector('#composer-suggestion-hint')`),
		chromedp.SendKeys(composer, "extra", chromedp.ByQuery),
		poll(`document.querySelector('`+composer+`')?.value === ` + quoted(reference+"extra")),
	)
	step("back keeps reason",
		chromedp.Evaluate(`history.back()`, nil),
		chromedp.Sleep(time.Second),
		kept,
	)

	// Stopped asker is named and its manager offered; Back keeps the reason.
	room.Leave(workerCard.ID)
	step("stopped asker offers manager",
		clickStill(card+` a.discuss`),
		chromedp.WaitVisible(composer, chromedp.ByQuery),
		poll(`document.querySelector('#dm-stopped-notice')?.innerText.includes('worker-1 is not running now.')`),
		poll(`document.querySelector('#dm-manager-offer')?.innerText.includes('Discuss with mgr-741')`),
		clickStill(`#dm-manager-offer`),
		poll(`new URLSearchParams(location.search).get('dm') === 'mgr-741'`),
		poll(`!document.querySelector('#dm-stopped-notice')`),
		written,
	)
	step("back keeps reason after manager",
		chromedp.Evaluate(`history.back()`, nil),
		chromedp.Sleep(time.Second),
		kept,
	)
	asVisitor.Store(true)
	step("visitor sees no stopped notice or manager offer",
		chromedp.Navigate(base+prefix+"/meet/?dm=worker-1&sprint=1"),
		chromedp.WaitVisible(composer, chromedp.ByQuery),
		poll(`document.querySelector('h1')?.textContent?.includes('worker-1')`),
		poll(`!document.querySelector('#dm-stopped-notice') && !document.querySelector('#dm-manager-offer')`),
	)
	if open, err := ask.PendingNeeds(); err != nil || len(open) != 1 || writes.Load() != 0 {
		t.Errorf("pending = %d (%v), writes = %d; want the request open and nothing sent", len(open), err, writes.Load())
	}
	assertNoJSErrors(t, "needs discuss prefixed", errs())
}
