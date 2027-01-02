//go:build verifydom

package browsercmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/binmgr"
	"github.com/qiangli/yoke/pkg/browser/live"
)

func TestDOMCopySheetHelperRefusesInstalledChrome(t *testing.T) {
	for _, p := range []string{
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		"/Applications/Chromium.app/Contents/MacOS/Chromium",
		`C:\Program Files\Google\Chrome\Application\chrome.exe`,
		"",
	} {
		if err := checkHeadlessShell(p); err == nil {
			t.Errorf("checkHeadlessShell(%q) unexpectedly succeeded", p)
		}
	}
	missing := func(binmgr.Tool) (string, bool) { return "", false }
	offline := func(context.Context, binmgr.Tool) (string, error) { return "", errors.New("offline") }
	if _, err := resolveHeadlessShell(t.Context(), missing, offline); err == nil || !strings.Contains(err.Error(), "chrome-headless-shell") {
		t.Fatalf("unexpected resolveHeadlessShell error: %v", err)
	}
}

func TestDOMCopySheetCopyAgainRequiredReloadStartOverAndRefused(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	const secretVal = "sk-dom-secret-value-42"
	if err := live.PutSheetSecret("dom-key", secretVal); err != nil {
		t.Fatal(err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	svc := live.New(port)
	if err := svc.EnsureReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	s := &copySheet{
		Title: "Store submission",
		Intro: "Copy each field into the form beside this sheet.",
		Sections: []copySection{
			{Name: "Listing", Fields: []copyField{
				{Label: "Title", Value: "My Store Title", Required: true},
				{Label: "Subtitle", Value: "Short helper subtitle"},
				{Label: "Category", Value: "Developer Tools", Required: true},
				{Label: "Description", Value: "Line one\nLine two"},
			}},
			{Name: "Access", Fields: []copyField{
				{Label: "API key", Secret: "dom-key", Required: true},
				{Label: "Notes", Value: "Optional reviewer note"},
			}},
		},
	}
	if err := os.MkdirAll(live.SheetDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(live.SheetDir(), fmt.Sprintf("dom-copy-again-%d.html", time.Now().UnixNano()))
	if err := os.WriteFile(path, []byte(renderCopySheet(s, nil, false)), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })

	body, _ := json.Marshal(map[string]string{"path": path})
	resp, err := http.Post(fmt.Sprintf("http://127.0.0.1:%d/sheet", port), "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	var reg struct{ URL string }
	_ = json.NewDecoder(resp.Body).Decode(&reg)
	resp.Body.Close()
	if reg.URL == "" {
		t.Fatalf("register sheet: %s", resp.Status)
	}

	ctx, _ := newHeadlessShellTab(t)
	origin := fmt.Sprintf("http://127.0.0.1:%d", port)
	focusCopySheet(t, ctx, reg.URL, origin)

	// 1. Initial state: 0 of 6 copied, 3 required left with jump links, Start over hidden.
	var state struct {
		Progress  string   `json:"progress"`
		ReqStatus string   `json:"reqStatus"`
		ReqLinks  []string `json:"reqLinks"`
		StartHide bool     `json:"startHide"`
		LinksHref []string `json:"linksHref"`
	}
	runCopySheetStep(t, ctx, "check initial state",
		chromedp.Evaluate(`({
			progress: document.getElementById('progress').textContent,
			reqStatus: document.getElementById('req-status').textContent,
			reqLinks: Array.from(document.querySelectorAll('#req-links a')).map(a => a.textContent),
			linksHref: Array.from(document.querySelectorAll('#req-links a')).map(a => a.getAttribute('href')),
			startHide: document.getElementById('start-over').hidden
		})`, &state),
	)
	if state.Progress != "0 of 6 copied" || state.ReqStatus != "3 required left:" || !state.StartHide {
		t.Fatalf("unexpected initial state: %+v", state)
	}
	if strings.Join(state.ReqLinks, ",") != "Title,Category,API key" || len(state.LinksHref) != 3 {
		t.Fatalf("unexpected initial required links: %+v", state)
	}

	// 2. Keyboard navigation: focus the Category required link, press Enter to jump to #f-2,
	// Tab to its Copy button, press Enter to copy, verify screen reader text, green check, last highlight,
	// Copied -> Copy again transition, and no grey-out.
	var catCopied, statusText, btnAfter, markDisplay, opacity, focusedID string
	var btnDisabled bool
	runCopySheetStep(t, ctx, "keyboard jump and copy Category",
		chromedp.Evaluate(`document.querySelectorAll('#req-links a')[1].focus()`, nil),
		chromedp.KeyEvent("\r"),
		chromedp.Evaluate(`document.activeElement ? document.activeElement.id : ''`, &focusedID),
		chromedp.ActionFunc(func(ctx context.Context) error {
			return input.DispatchKeyEvent(input.KeyDown).WithKey("Tab").WithCode("Tab").WithWindowsVirtualKeyCode(9).Do(ctx)
		}),
		chromedp.ActionFunc(func(ctx context.Context) error {
			return input.DispatchKeyEvent(input.KeyUp).WithKey("Tab").WithCode("Tab").WithWindowsVirtualKeyCode(9).Do(ctx)
		}),
		chromedp.KeyEvent("\r"),
		chromedp.Poll(`document.querySelector('#f-2 .copy').textContent === 'Copied'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate(`document.getElementById('status').textContent`, &statusText),
		chromedp.Evaluate(`navigator.clipboard.readText()`, &catCopied, func(p *runtime.EvaluateParams) *runtime.EvaluateParams { return p.WithAwaitPromise(true) }),
		chromedp.Poll(`document.querySelector('#f-2 .copy').textContent === 'Copy again'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate(`document.querySelector('#f-2 .copy').textContent`, &btnAfter),
		chromedp.Evaluate(`getComputedStyle(document.querySelector('#f-2 .mark')).display`, &markDisplay),
		chromedp.Evaluate(`getComputedStyle(document.querySelector('#f-2')).opacity`, &opacity),
		chromedp.Evaluate(`document.querySelector('#f-2 .copy').disabled`, &btnDisabled),
	)
	if focusedID != "f-2" {
		t.Fatalf("required link jump focused %q, want f-2", focusedID)
	}
	if catCopied != "Developer Tools" || statusText != "Category copied, 1 of 6" || btnAfter != "Copy again" {
		t.Fatalf("copy result: clip=%q status=%q btnAfter=%q", catCopied, statusText, btnAfter)
	}
	if markDisplay == "none" || opacity != "1" || btnDisabled {
		t.Fatalf("visual state wrong: mark=%q opacity=%q disabled=%v", markDisplay, opacity, btnDisabled)
	}

	// 3. Copy Title, then click Copy again on Category -> Category becomes .last again, count stays 2 of 6.
	var lastID, titleClip, catAgainClip, prog, reqLeft string
	runCopySheetStep(t, ctx, "copy Title and copy Category again",
		chromedp.Click(`#f-0 .copy`, chromedp.ByQuery),
		chromedp.Poll(`document.getElementById('progress').textContent === '2 of 6 copied'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate(`navigator.clipboard.readText()`, &titleClip, func(p *runtime.EvaluateParams) *runtime.EvaluateParams { return p.WithAwaitPromise(true) }),
		chromedp.Evaluate(`document.querySelector('.f.last').id`, &lastID),
		chromedp.Click(`#f-2 .copy`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelector('#f-2').classList.contains('last')`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate(`navigator.clipboard.readText()`, &catAgainClip, func(p *runtime.EvaluateParams) *runtime.EvaluateParams { return p.WithAwaitPromise(true) }),
		chromedp.Evaluate(`document.getElementById('progress').textContent`, &prog),
		chromedp.Evaluate(`document.getElementById('req-status').textContent`, &reqLeft),
	)
	if titleClip != "My Store Title" || lastID != "f-0" || catAgainClip != "Developer Tools" || prog != "2 of 6 copied" || reqLeft != "1 required left:" {
		t.Fatalf("copy-again mismatch: titleClip=%q lastID=%q catAgain=%q prog=%q reqLeft=%q", titleClip, lastID, catAgainClip, prog, reqLeft)
	}

	// 4. Copy secret API key -> All required fields copied.
	var allReqText string
	var reqLinksHidden bool
	runCopySheetStep(t, ctx, "copy secret field to complete required",
		chromedp.Click(`[data-secret] button[data-act=copy]`, chromedp.ByQuery),
		chromedp.Poll(`document.getElementById('progress').textContent === '3 of 6 copied'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate(`document.getElementById('req-status').textContent`, &allReqText),
		chromedp.Evaluate(`document.getElementById('req-links').hidden`, &reqLinksHidden),
	)
	if allReqText != "All required fields copied." || !reqLinksHidden {
		t.Fatalf("required completion mismatch: text=%q hidden=%v", allReqText, reqLinksHidden)
	}

	// 5. No field values (or secret values/names) stored in localStorage or sessionStorage.
	var storageDump string
	runCopySheetStep(t, ctx, "inspect browser storage",
		chromedp.Evaluate(`JSON.stringify({local: Object.entries(localStorage), session: Object.entries(sessionStorage)})`, &storageDump),
	)
	for _, forbidden := range []string{"My Store Title", "Developer Tools", secretVal, "dom-key"} {
		if strings.Contains(storageDump, forbidden) {
			t.Fatalf("storage leaked %q: %s", forbidden, storageDump)
		}
	}

	// 6. Reload survival: all 3 marks, count, All required fields copied, last highlight, Copy again buttons survive.
	var reloadState struct {
		Progress  string   `json:"progress"`
		ReqStatus string   `json:"reqStatus"`
		DoneCount int      `json:"doneCount"`
		LastID    string   `json:"lastID"`
		Btns      []string `json:"btns"`
	}
	runCopySheetStep(t, ctx, "reload sheet and check persisted marks",
		chromedp.Reload(),
		chromedp.Poll(`document.getElementById('progress') && document.getElementById('progress').textContent === '3 of 6 copied'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate(`({
			progress: document.getElementById('progress').textContent,
			reqStatus: document.getElementById('req-status').textContent,
			doneCount: document.querySelectorAll('.f.done').length,
			lastID: document.querySelector('.f.last') ? document.querySelector('.f.last').id : '',
			btns: Array.from(document.querySelectorAll('.f.done .copy')).map(b => b.textContent)
		})`, &reloadState),
	)
	if reloadState.Progress != "3 of 6 copied" || reloadState.ReqStatus != "All required fields copied." || reloadState.DoneCount != 3 || reloadState.LastID != "f-4" {
		t.Fatalf("reload state mismatch: %+v", reloadState)
	}
	for _, b := range reloadState.Btns {
		if b != "Copy again" {
			t.Fatalf("expected Copy again after reload, got %v", reloadState.Btns)
		}
	}

	// 7. Save 1200px and 390px screenshots when half (3 of 6) the fields are copied.
	// Wait: let's click Category or Title? Actually 3 of 6 is literally half of 6!
	// Even better, let's capture on a sheet with 1 required left? Or 3 of 6 copied (with 2 regular + 1 secret, or let's reset and copy 3 including Subtitle so 1 required left link is also visible in the screenshot!).
	// Let's test Start over FIRST, then copy 3 of 6 fields (Title, Subtitle, Description) leaving 2 required links visible for the screenshots!
	var afterReset struct {
		Progress  string `json:"progress"`
		ReqStatus string `json:"reqStatus"`
		DoneCount int    `json:"doneCount"`
		LastCount int    `json:"lastCount"`
		StartHide bool   `json:"startHide"`
		Storage   string `json:"storage"`
	}
	runCopySheetStep(t, ctx, "click Start over",
		chromedp.Click(`#start-over`, chromedp.ByQuery),
		chromedp.Poll(`document.getElementById('progress').textContent === '0 of 6 copied'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate(`({
			progress: document.getElementById('progress').textContent,
			reqStatus: document.getElementById('req-status').textContent,
			doneCount: document.querySelectorAll('.f.done').length,
			lastCount: document.querySelectorAll('.f.last').length,
			startHide: document.getElementById('start-over').hidden,
			storage: localStorage.getItem('bashy-copysheet:' + location.pathname) || ''
		})`, &afterReset),
	)
	if afterReset.DoneCount != 0 || afterReset.LastCount != 0 || !afterReset.StartHide || afterReset.ReqStatus != "3 required left:" || afterReset.Storage != "" {
		t.Fatalf("start over failed: %+v", afterReset)
	}

	// 8. Refused clipboard (both regular field and secret field): field is NOT marked and sheet says so.
	var refusedReg, refusedSecret struct {
		DoneCount int    `json:"doneCount"`
		LastCount int    `json:"lastCount"`
		Progress  string `json:"progress"`
		Status    string `json:"status"`
		StatusErr bool   `json:"statusErr"`
		Note      string `json:"note"`
		Storage   string `json:"storage"`
	}
	runCopySheetStep(t, ctx, "refused clipboard on regular and secret fields",
		chromedp.Evaluate(`(() => {
			Object.defineProperty(navigator, 'clipboard', {
				configurable: true,
				value: { writeText: () => Promise.reject(new DOMException('Denied', 'NotAllowedError')) }
			});
			document.execCommand = () => false;
		})()`, nil),
		chromedp.Click(`#f-0 .copy`, chromedp.ByQuery),
		chromedp.Poll(`document.getElementById('status').classList.contains('err')`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate(`({
			doneCount: document.querySelectorAll('.f.done').length,
			lastCount: document.querySelectorAll('.f.last').length,
			progress: document.getElementById('progress').textContent,
			status: document.getElementById('status').textContent,
			statusErr: document.getElementById('status').classList.contains('err'),
			storage: localStorage.getItem('bashy-copysheet:' + location.pathname) || ''
		})`, &refusedReg),
		chromedp.Click(`[data-secret] button[data-act=copy]`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelector('[data-secret] .sx').textContent.includes('Clipboard refused')`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate(`({
			doneCount: document.querySelectorAll('.f.done').length,
			lastCount: document.querySelectorAll('.f.last').length,
			progress: document.getElementById('progress').textContent,
			status: document.getElementById('status').textContent,
			statusErr: document.getElementById('status').classList.contains('err'),
			note: document.querySelector('[data-secret] .sx').textContent,
			storage: localStorage.getItem('bashy-copysheet:' + location.pathname) || ''
		})`, &refusedSecret),
	)
	if refusedReg.DoneCount != 0 || refusedReg.LastCount != 0 || refusedReg.Progress != "0 of 6 copied" || !refusedReg.StatusErr || !strings.Contains(refusedReg.Status, "Clipboard refused") || refusedReg.Storage != "" {
		t.Fatalf("refused regular clipboard wrong: %+v", refusedReg)
	}
	if refusedSecret.DoneCount != 0 || refusedSecret.LastCount != 0 || refusedSecret.Progress != "0 of 6 copied" || !strings.Contains(refusedSecret.Note, "Clipboard refused") || !strings.Contains(refusedSecret.Status, "Clipboard refused") || refusedSecret.Storage != "" {
		t.Fatalf("refused secret clipboard wrong: %+v", refusedSecret)
	}

	// Capture two screenshots (1200px and 390px wide, half the fields copied) if COPY1_SHOTS_DIR is set.
	if shotsDir := os.Getenv("COPY1_SHOTS_DIR"); shotsDir != "" {
		focusCopySheet(t, ctx, reg.URL, origin)
		runCopySheetStep(t, ctx, "copy half the fields for screenshots",
			chromedp.Click(`#f-0 .copy`, chromedp.ByQuery),
			chromedp.Poll(`document.getElementById('progress').textContent === '1 of 6 copied'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
			chromedp.Click(`#f-1 .copy`, chromedp.ByQuery),
			chromedp.Poll(`document.getElementById('progress').textContent === '2 of 6 copied'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
			chromedp.Click(`#f-3 .copy`, chromedp.ByQuery),
			chromedp.Poll(`document.querySelector('#f-3 .copy').textContent === 'Copy again'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		)
		for _, w := range []int64{1200, 390} {
			var png []byte
			runCopySheetStep(t, ctx, fmt.Sprintf("capture %dpx shot", w),
				emulation.SetDeviceMetricsOverride(w, 900, 2, false),
				chromedp.FullScreenshot(&png, 90),
			)
			if err := os.MkdirAll(shotsDir, 0o755); err != nil {
				t.Fatal(err)
			}
			outPath := filepath.Join(shotsDir, fmt.Sprintf("copysheet-%d.png", w))
			if err := os.WriteFile(outPath, png, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestDOMCopySheetRepeatedAndSuffixLabels(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	svc := live.New(port)
	if err := svc.EnsureReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	s := &copySheet{
		Title: "Address labels",
		Sections: []copySection{{
			Fields: []copyField{
				{Label: "Address", Value: "100 First St"},
				{Label: "Address", Value: "200 Second St"},
				{Label: "Address#2", Value: "300 Third St", Required: true},
			},
		}},
	}
	if err := os.MkdirAll(live.SheetDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(live.SheetDir(), fmt.Sprintf("dom-addr-labels-%d.html", time.Now().UnixNano()))
	if err := os.WriteFile(path, []byte(renderCopySheet(s, nil, false)), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })

	body, _ := json.Marshal(map[string]string{"path": path})
	resp, err := http.Post(fmt.Sprintf("http://127.0.0.1:%d/sheet", port), "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	var reg struct{ URL string }
	_ = json.NewDecoder(resp.Body).Decode(&reg)
	resp.Body.Close()
	if reg.URL == "" {
		t.Fatalf("register sheet: %s", resp.Status)
	}

	ctx, _ := newHeadlessShellTab(t)
	origin := fmt.Sprintf("http://127.0.0.1:%d", port)
	focusCopySheet(t, ctx, reg.URL, origin)

	var keys []string
	var initState struct {
		Progress  string   `json:"progress"`
		ReqStatus string   `json:"reqStatus"`
		ReqLinks  []string `json:"reqLinks"`
		ReqHrefs  []string `json:"reqHrefs"`
	}
	runCopySheetStep(t, ctx, "check initial keys and required state",
		chromedp.Evaluate(`Array.from(document.querySelectorAll('.f[data-k]')).map(f => f.dataset.k)`, &keys),
		chromedp.Evaluate(`({
			progress: document.getElementById('progress').textContent,
			reqStatus: document.getElementById('req-status').textContent,
			reqLinks: Array.from(document.querySelectorAll('#req-links a')).map(a => a.textContent),
			reqHrefs: Array.from(document.querySelectorAll('#req-links a')).map(a => a.getAttribute('href'))
		})`, &initState),
	)
	if len(keys) != 3 || keys[0] == keys[1] || keys[1] == keys[2] || keys[0] == keys[2] {
		t.Fatalf("expected 3 distinct data-k keys, got %v", keys)
	}
	for _, k := range keys {
		if strings.Contains(k, "Address") {
			t.Fatalf("data-k should not be built from label %q: %v", k, keys)
		}
	}
	if initState.Progress != "0 of 3 copied" || initState.ReqStatus != "1 required left:" || strings.Join(initState.ReqLinks, ",") != "Address#2" || strings.Join(initState.ReqHrefs, ",") != "#f-2" {
		t.Fatalf("unexpected initial state: %+v", initState)
	}

	// Copy the second Address field (#f-1).
	var clipVal, storageVal string
	var afterCopy struct {
		Progress  string `json:"progress"`
		ReqStatus string `json:"reqStatus"`
		F1Done    bool   `json:"f1Done"`
		F1Last    bool   `json:"f1Last"`
		F2Done    bool   `json:"f2Done"`
		F2Last    bool   `json:"f2Last"`
	}
	runCopySheetStep(t, ctx, "copy second Address field",
		chromedp.Click(`#f-1 .copy`, chromedp.ByQuery),
		chromedp.Poll(`document.getElementById('progress').textContent === '1 of 3 copied'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate(`navigator.clipboard.readText()`, &clipVal, func(p *runtime.EvaluateParams) *runtime.EvaluateParams { return p.WithAwaitPromise(true) }),
		chromedp.Evaluate(`localStorage.getItem('bashy-copysheet:' + location.pathname) || ''`, &storageVal),
		chromedp.Evaluate(`({
			progress: document.getElementById('progress').textContent,
			reqStatus: document.getElementById('req-status').textContent,
			f1Done: document.getElementById('f-1').classList.contains('done'),
			f1Last: document.getElementById('f-1').classList.contains('last'),
			f2Done: document.getElementById('f-2').classList.contains('done'),
			f2Last: document.getElementById('f-2').classList.contains('last')
		})`, &afterCopy),
	)
	if clipVal != "200 Second St" || afterCopy.Progress != "1 of 3 copied" || afterCopy.ReqStatus != "1 required left:" || !afterCopy.F1Done || !afterCopy.F1Last || afterCopy.F2Done || afterCopy.F2Last {
		t.Fatalf("unexpected state after copying second field: clip=%q state=%+v", clipVal, afterCopy)
	}
	if strings.Contains(storageVal, "Address") {
		t.Fatalf("storage should not persist field labels: %s", storageVal)
	}

	// Reload: only the second field (#f-1) must stay marked; Address#2 (#f-2) must remain required and unmarked.
	var afterReload struct {
		Progress  string   `json:"progress"`
		ReqStatus string   `json:"reqStatus"`
		ReqLinks  []string `json:"reqLinks"`
		LastCount int      `json:"lastCount"`
		F0Done    bool     `json:"f0Done"`
		F1Done    bool     `json:"f1Done"`
		F1Last    bool     `json:"f1Last"`
		F1Btn     string   `json:"f1Btn"`
		F2Done    bool     `json:"f2Done"`
		F2Last    bool     `json:"f2Last"`
		F2Btn     string   `json:"f2Btn"`
	}
	runCopySheetStep(t, ctx, "reload sheet and check only second field is marked",
		chromedp.Reload(),
		chromedp.Poll(`document.getElementById('progress') && document.getElementById('progress').textContent !== ''`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate(`({
			progress: document.getElementById('progress').textContent,
			reqStatus: document.getElementById('req-status').textContent,
			reqLinks: Array.from(document.querySelectorAll('#req-links a')).map(a => a.textContent),
			lastCount: document.querySelectorAll('.f.last').length,
			f0Done: document.getElementById('f-0').classList.contains('done'),
			f1Done: document.getElementById('f-1').classList.contains('done'),
			f1Last: document.getElementById('f-1').classList.contains('last'),
			f1Btn: document.querySelector('#f-1 .copy').textContent,
			f2Done: document.getElementById('f-2').classList.contains('done'),
			f2Last: document.getElementById('f-2').classList.contains('last'),
			f2Btn: document.querySelector('#f-2 .copy').textContent
		})`, &afterReload),
	)
	if afterReload.Progress != "1 of 3 copied" || afterReload.ReqStatus != "1 required left:" || strings.Join(afterReload.ReqLinks, ",") != "Address#2" ||
		afterReload.LastCount != 1 || afterReload.F0Done || !afterReload.F1Done || !afterReload.F1Last || afterReload.F1Btn != "Copy again" ||
		afterReload.F2Done || afterReload.F2Last || afterReload.F2Btn != "Copy" {
		t.Fatalf("reload mismatch: %+v", afterReload)
	}

	// Start over clears marks and stays cleared on reload.
	var afterReset struct {
		Progress  string   `json:"progress"`
		ReqStatus string   `json:"reqStatus"`
		ReqLinks  []string `json:"reqLinks"`
		DoneCount int      `json:"doneCount"`
		LastCount int      `json:"lastCount"`
		Storage   string   `json:"storage"`
	}
	runCopySheetStep(t, ctx, "start over and reload",
		chromedp.Click(`#start-over`, chromedp.ByQuery),
		chromedp.Poll(`document.getElementById('progress').textContent === '0 of 3 copied'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Reload(),
		chromedp.Poll(`document.getElementById('progress') && document.getElementById('progress').textContent === '0 of 3 copied'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate(`({
			progress: document.getElementById('progress').textContent,
			reqStatus: document.getElementById('req-status').textContent,
			reqLinks: Array.from(document.querySelectorAll('#req-links a')).map(a => a.textContent),
			doneCount: document.querySelectorAll('.f.done').length,
			lastCount: document.querySelectorAll('.f.last').length,
			storage: localStorage.getItem('bashy-copysheet:' + location.pathname) || ''
		})`, &afterReset),
	)
	if afterReset.Progress != "0 of 3 copied" || afterReset.ReqStatus != "1 required left:" || strings.Join(afterReset.ReqLinks, ",") != "Address#2" ||
		afterReset.DoneCount != 0 || afterReset.LastCount != 0 || afterReset.Storage != "" {
		t.Fatalf("start over reload mismatch: %+v", afterReset)
	}

	// Restored marks must be checked by exact boolean true, not truthy strings or numbers.
	var nonBool struct {
		Progress  string `json:"progress"`
		ReqStatus string `json:"reqStatus"`
		DoneCount int    `json:"doneCount"`
		LastCount int    `json:"lastCount"`
	}
	runCopySheetStep(t, ctx, "reject non-boolean restored marks on reload",
		chromedp.Evaluate(fmt.Sprintf(`localStorage.setItem('bashy-copysheet:' + location.pathname, JSON.stringify({copied:{%q:"true",%q:1},last:%q}))`, keys[2], keys[0], keys[2]), nil),
		chromedp.Reload(),
		chromedp.Poll(`document.getElementById('progress') && document.getElementById('progress').textContent !== ''`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate(`({
			progress: document.getElementById('progress').textContent,
			reqStatus: document.getElementById('req-status').textContent,
			doneCount: document.querySelectorAll('.f.done').length,
			lastCount: document.querySelectorAll('.f.last').length
		})`, &nonBool),
	)
	if nonBool.Progress != "0 of 3 copied" || nonBool.ReqStatus != "1 required left:" || nonBool.DoneCount != 0 || nonBool.LastCount != 0 {
		t.Fatalf("non-boolean restored marks should not be accepted: %+v", nonBool)
	}
}
