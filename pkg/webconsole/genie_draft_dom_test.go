// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"

	"github.com/qiangli/yoke/pkg/shape/contain"
)

// TestDOMGenieEditSession drives the edit session (S526.B1h) in a real
// browser. From the wish panel on the live notes app, Start editing opens
// the draft: the bar reads "Editing draft: 0 wishes" with undo and redo
// off. A wish made from the bar's sparkle becomes a step and the page
// shows it in place, outlined; undo from the bar steps back (the live
// heading returns, redo comes on), Ctrl-Shift-Z redoes, Ctrl-Z undoes. A
// refused Save names the failing part and keeps the draft; a second Save
// lands on the live app, one version newer, with no bar left. A second
// session is ended with Cancel (armed on the first click) and the live app
// is unchanged. The live page meanwhile says a draft is open and leads back
// in. No script throws anywhere.
func TestDOMGenieEditSession(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	source := newNotesSource(t)
	notes := Panel{Name: "notes", Label: "Notes", Path: "/notes/", ShapedSource: source,
		Auth: AuthSystem, Source: "registered", Available: true}
	verifier := &switchVerifier{pass: false, detail: "smoke check failed: the heading must keep its text"}
	base, ctx, errs := domEnv(t, Options{Panels: []Panel{notes},
		Shape: ShapeOptions{Home: home, WorkRoot: t.TempDir(), Delegate: &fakeShaper{},
			Verifier: verifier, Activator: &fakeActivator{home: home}}})
	client := &http.Client{Timeout: 10 * time.Second}
	draftState := func() (int, draftView) {
		t.Helper()
		resp, err := client.Get(base + "/api/shape/notes/draft")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var v draftView
		_ = json.NewDecoder(resp.Body).Decode(&v)
		return resp.StatusCode, v
	}

	until := func(expr string) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for {
			var ok bool
			if err := chromedp.Run(ctx, chromedp.Evaluate(expr, &ok)); err != nil {
				t.Fatal(err)
			}
			if ok {
				return
			}
			if time.Now().After(deadline) {
				var bar string
				_ = chromedp.Run(ctx, chromedp.Evaluate(`((document.querySelector('.bgn-bar') || {}).textContent || '') + ' @ ' + location.href + ' draft=' + localStorage.getItem('bashy.genie.draft')`, &bar))
				t.Fatalf("never true: %s (bar %q; js errors %q)", expr, bar, errs())
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	text := func(expr string) string {
		t.Helper()
		var s string
		if err := chromedp.Run(ctx, chromedp.Evaluate(expr, &s)); err != nil {
			t.Fatal(err)
		}
		return s
	}
	key := func(k string, shift bool) {
		t.Helper()
		sh := "false"
		if shift {
			sh = "true"
		}
		if err := chromedp.Run(ctx, chromedp.Evaluate(`document.body.dispatchEvent(new KeyboardEvent('keydown', {key: '`+k+`', code: 'KeyZ', ctrlKey: true, shiftKey: `+sh+`, bubbles: true, cancelable: true})); true`, nil)); err != nil {
			t.Fatal(err)
		}
	}
	live := base + "/notes/"
	draft := base + "/shape/notes/draft/"
	const bar = `document.querySelector('[data-bgn-draft]')`

	// Start editing from the wish panel on the live app.
	if err := chromedp.Run(ctx, chromedp.Navigate(live), chromedp.WaitVisible(`[data-bashy-genie-btn="live"]`),
		chromedp.Click(`[data-bashy-genie-btn="live"]`), chromedp.WaitVisible(`[data-bgn-edit] .bgn-b`)); err != nil {
		t.Fatal(err)
	}
	if got := text(`document.querySelector('[data-bgn-edit] .bgn-b').textContent`); got != "Start editing" {
		t.Errorf("edit button = %q", got)
	}
	if err := chromedp.Run(ctx, chromedp.Click(`[data-bgn-edit] .bgn-b`), chromedp.WaitVisible(`[data-bgn-draft]`)); err != nil {
		t.Fatal(err)
	}
	until(`location.href === ` + jsonString(draft))
	until(bar + `.querySelector('.bgn-count').textContent === 'Editing draft: 0 wishes'`)
	var undoOff, redoOff, saveOff, inBar, fixed bool
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(bar+`.querySelector('.bgn-b[aria-label^="Undo"]').disabled`, &undoOff),
		chromedp.Evaluate(bar+`.querySelector('.bgn-b[aria-label^="Redo"]').disabled`, &redoOff),
		chromedp.Evaluate(bar+`.querySelector('.bgn-b[aria-label^="Save"]').disabled`, &saveOff),
		chromedp.Evaluate(`!!document.querySelector('[data-bgn-draft] [data-bashy-genie-btn="draft"]:not([aria-disabled])')`, &inBar),
		chromedp.Evaluate(`getComputedStyle(`+bar+`).position === 'fixed'`, &fixed),
	); err != nil {
		t.Fatal(err)
	}
	if !undoOff || !redoOff || !saveOff || !inBar || !fixed {
		t.Errorf("fresh bar: undo off=%v redo off=%v save off=%v sparkle in bar=%v fixed=%v", undoOff, redoOff, saveOff, inBar, fixed)
	}
	for _, want := range []string{"Cancel", "Save"} {
		if !strings.Contains(text(bar+`.textContent`), want) {
			t.Errorf("bar lacks %q: %q", want, text(bar+`.textContent`))
		}
	}
	if got := text(`document.querySelector('h1').textContent`); got != "Notes" {
		t.Errorf("the fresh draft is not the active version: h1 %q", got)
	}

	// A wish from the bar's sparkle: a step, shown in place and outlined.
	if err := chromedp.Run(ctx, chromedp.Click(`[data-bgn-draft] [data-bashy-genie-btn="draft"]`), chromedp.WaitVisible(`[data-bashy-genie-panel] textarea`),
		chromedp.SendKeys(`[data-bashy-genie-panel] textarea`, "show the newest note first"),
		chromedp.Click(`[data-bashy-genie-panel] .bgn-b.bgn-p`)); err != nil {
		t.Fatal(err)
	}
	until(bar + `.querySelector('.bgn-count').textContent === 'Editing draft: 1 wish' && document.querySelector('h1') && document.querySelector('h1').textContent.includes('newest first')`)
	until(`!!document.querySelector('h1.bgn-changed')`)
	until(bar + `.querySelector('.bgn-sum').textContent.includes('differs from your current version')`)
	if got := text(bar + `.querySelector('.bgn-wish').textContent`); got != "show the newest note first" {
		t.Errorf("bar wish = %q", got)
	}
	if code, v := draftState(); code != http.StatusOK || v.Wishes != 1 {
		t.Fatalf("draft after a wish = %d %+v", code, v)
	}

	// Undo from the bar: the heading is the live one again, redo is on.
	if err := chromedp.Run(ctx, chromedp.Click(`[data-bgn-draft] .bgn-b[aria-label^="Undo"]`)); err != nil {
		t.Fatal(err)
	}
	until(bar + `.querySelector('.bgn-count').textContent === 'Editing draft: 0 wishes' && document.querySelector('h1') && document.querySelector('h1').textContent === 'Notes'`)
	until(`!` + bar + `.querySelector('.bgn-b[aria-label^="Redo"]').disabled`)
	if !strings.Contains(text(bar+`.querySelector('.bgn-sum').textContent`), "Undone: 1 wish") {
		t.Errorf("undone note missing: %q", text(bar+`.querySelector('.bgn-sum').textContent`))
	}
	// Ctrl-Shift-Z redoes, Ctrl-Z undoes.
	key("Z", true)
	until(bar + `.querySelector('.bgn-count').textContent === 'Editing draft: 1 wish' && document.querySelector('h1').textContent.includes('newest first')`)
	key("z", false)
	until(bar + `.querySelector('.bgn-count').textContent === 'Editing draft: 0 wishes'`)
	key("Z", true)
	until(bar + `.querySelector('.bgn-count').textContent === 'Editing draft: 1 wish'`)

	// The live page says a draft is open and leads back in.
	if err := chromedp.Run(ctx, chromedp.Navigate(live), chromedp.WaitVisible(`[data-bgn-draft-note]`)); err != nil {
		t.Fatal(err)
	}
	if got := text(`document.querySelector('[data-bgn-draft-note]').textContent`); !strings.Contains(got, "This is your current version") || !strings.Contains(got, "1 wish") {
		t.Errorf("draft note: %q", got)
	}
	if err := chromedp.Run(ctx, chromedp.Click(`[data-bgn-draft-note] .bgn-p`), chromedp.WaitVisible(`[data-bgn-draft]`)); err != nil {
		t.Fatal(err)
	}
	until(`location.href === ` + jsonString(draft) + ` && ` + bar + `.querySelector('.bgn-count').textContent === 'Editing draft: 1 wish'`)

	// Save: the trusted verifier refuses; the bar says why, the draft stays.
	if err := chromedp.Run(ctx, chromedp.Click(`[data-bgn-draft] .bgn-b[aria-label^="Save"]`)); err != nil {
		t.Fatal(err)
	}
	until(bar + `.querySelector('.bgn-alert').textContent.includes('Not saved: smoke check failed: the heading must keep its text')`)
	until(`location.href === ` + jsonString(draft))
	if code, v := draftState(); code != http.StatusOK || v.Wishes != 1 {
		t.Fatalf("draft after a refused save = %d %+v", code, v)
	}
	// Save again: verified, activated, the live app shows the change, no
	// bar is left, the draft is gone.
	verifier.mu.Lock()
	verifier.pass = true
	verifier.mu.Unlock()
	if err := chromedp.Run(ctx, chromedp.Click(`[data-bgn-draft] .bgn-b[aria-label^="Save"]`)); err != nil {
		t.Fatal(err)
	}
	until(`location.href === ` + jsonString(live) + ` && document.querySelector('h1') && document.querySelector('h1').textContent.includes('newest first')`)
	until(`!!document.querySelector('[data-bashy-genie-btn="live"]')`)
	if text(`document.querySelector('[data-bgn-draft], [data-bgn-draft-note]') ? 'bar' : ''`) != "" {
		t.Error("an editing bar is left on the live page after Save")
	}
	if code, _ := draftState(); code != http.StatusNotFound {
		t.Errorf("draft after Save = %d, want 404", code)
	}
	if verifier.count() != 2 {
		t.Errorf("verifier ran %d times, want 2 (once per Save)", verifier.count())
	}

	// A second session ends with Cancel: armed on the first click, done on
	// the second; the live app is unchanged.
	liveBefore := text(`document.documentElement.outerHTML`)
	if err := chromedp.Run(ctx, chromedp.Click(`[data-bashy-genie-btn="live"]`), chromedp.WaitVisible(`[data-bgn-edit] .bgn-b`),
		chromedp.Click(`[data-bgn-edit] .bgn-b`), chromedp.WaitVisible(`[data-bgn-draft]`)); err != nil {
		t.Fatal(err)
	}
	until(`location.href === ` + jsonString(draft))
	if err := chromedp.Run(ctx, chromedp.Click(`[data-bgn-draft] [data-bashy-genie-btn="draft"]`), chromedp.WaitVisible(`[data-bashy-genie-panel] textarea`),
		chromedp.SendKeys(`[data-bashy-genie-panel] textarea`, "add an export button"),
		chromedp.Click(`[data-bashy-genie-panel] .bgn-b.bgn-p`)); err != nil {
		t.Fatal(err)
	}
	until(bar + `.querySelector('.bgn-count').textContent === 'Editing draft: 1 wish'`)
	if err := chromedp.Run(ctx, chromedp.Click(`[data-bgn-draft] .bgn-danger`)); err != nil {
		t.Fatal(err)
	}
	until(bar + `.querySelector('.bgn-danger').textContent.includes('discard')`)
	if err := chromedp.Run(ctx, chromedp.Click(`[data-bgn-draft] .bgn-danger`)); err != nil {
		t.Fatal(err)
	}
	until(`location.href === ` + jsonString(live) + ` && !!document.querySelector('[data-bashy-genie-btn="live"]')`)
	if got := text(`document.documentElement.outerHTML`); got != liveBefore {
		t.Error("the live page changed after Cancel")
	}
	if code, _ := draftState(); code != http.StatusNotFound {
		t.Errorf("draft after Cancel = %d, want 404", code)
	}
	assertNoJSErrors(t, "edit session", errs())
}

// headingShaper is a wish that changes the heading and nothing else: the
// unit the page calls stays as it was.
type headingShaper struct{}

func (headingShaper) Delegate(_ context.Context, req DelegateRequest) (DelegateResult, error) {
	index := filepath.Join(req.Dir, "public", "index.html")
	b, err := os.ReadFile(index)
	if err != nil {
		return DelegateResult{}, err
	}
	b = bytes.Replace(b, []byte("<h1>Notes</h1>"), []byte("<h1>Notes <em>newest first</em></h1>"), 1)
	if err := os.WriteFile(index, b, 0o644); err != nil {
		return DelegateResult{}, err
	}
	return DelegateResult{Agent: "codex:fake-shaper", Identity: "genie-delegate:codex-fake", Receipt: "r-1",
		Output: "Changed the heading.\n\nCOVERED:\n- updated heading\n"}, nil
}

// TestDOMDraftFailingUnitLeavesBarUsable: a unit that fails on a draft page
// is the draft's error, not the active version's, so the page does not
// open the "Something broke" repair dialog there. That dialog covers the
// whole page, the editing bar included: it used to appear once the draft
// page was swapped in place after a wish (the app's script then calls its
// unit through the component's wrapped fetch), and a click on Undo landed
// on the dialog instead of the button.
func TestDOMDraftFailingUnitLeavesBarUsable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	source := newNotesSource(t)
	commitFile(t, source, "api/list.md", "# list\n\n```bsh\necho draft-unit-marker >&2\nexit 3\n```\n")
	notes := Panel{Name: "notes", Label: "Notes", Path: "/notes/", ShapedSource: source,
		Auth: AuthSystem, Source: "registered", Available: true}
	base, ctx, errs := domEnv(t, Options{Panels: []Panel{notes},
		Shape: ShapeOptions{Home: home, WorkRoot: t.TempDir(), Delegate: headingShaper{},
			Runner: []string{"/bin/sh"}, Level: contain.LevelProcess,
			Verifier: &switchVerifier{pass: true}, Activator: &fakeActivator{home: home}}})
	until := func(expr string) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for {
			var ok bool
			if err := chromedp.Run(ctx, chromedp.Evaluate(expr, &ok)); err != nil {
				t.Fatal(err)
			}
			if ok {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("never true: %s (js errors %q)", expr, errs())
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	const bar = `document.querySelector('[data-bgn-draft]')`
	const undo = bar + `.querySelector('.bgn-b[aria-label^="Undo"]')`

	if err := chromedp.Run(ctx, chromedp.Navigate(base+"/notes/"), chromedp.WaitVisible(`[data-bashy-genie-btn="live"]`)); err != nil {
		t.Fatal(err)
	}
	// On the live page the same failure does open the dialog; it is put
	// away before the edit session starts.
	if err := chromedp.Run(ctx, chromedp.Evaluate(`fetch('api/list').then((r) => r.status)`, nil),
		chromedp.WaitVisible(`[data-bgn-repair] .bgn-b`), chromedp.Click(`[data-bgn-repair] .bgn-b`),
		chromedp.Click(`[data-bashy-genie-btn="live"]`), chromedp.WaitVisible(`[data-bgn-edit] .bgn-b`),
		chromedp.Click(`[data-bgn-edit] .bgn-b`), chromedp.WaitVisible(`[data-bgn-draft]`)); err != nil {
		t.Fatal(err)
	}
	until(`location.href === ` + jsonString(base+"/shape/notes/draft/"))
	until(bar + `.querySelector('.bgn-count').textContent === 'Editing draft: 0 wishes'`)
	if err := chromedp.Run(ctx, chromedp.Click(`[data-bgn-draft] [data-bashy-genie-btn="draft"]`), chromedp.WaitVisible(`[data-bashy-genie-panel] textarea`),
		chromedp.SendKeys(`[data-bashy-genie-panel] textarea`, "say newest first in the heading"),
		chromedp.Click(`[data-bashy-genie-panel] .bgn-b.bgn-p`)); err != nil {
		t.Fatal(err)
	}
	until(bar + `.querySelector('.bgn-count').textContent === 'Editing draft: 1 wish' && document.querySelector('h1') && document.querySelector('h1').textContent.includes('newest first')`)
	until(`!` + undo + `.disabled`)

	// The draft's unit fails, through the component's fetch, and the answer
	// has been read: nothing lies over the bar.
	var status int
	if err := chromedp.Run(ctx, chromedp.Evaluate(`fetch('api/list').then((r) => r.text().then(() => new Promise((done) => setTimeout(() => done(r.status), 300))))`, &status,
		func(p *runtime.EvaluateParams) *runtime.EvaluateParams { return p.WithAwaitPromise(true) })); err != nil {
		t.Fatal(err)
	}
	if status != http.StatusInternalServerError {
		t.Fatalf("the draft's failing unit answered %d, want 500", status)
	}
	var dialog, onTop bool
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`[...document.querySelectorAll('[data-bgn-repair]')].some((o) => !o.hidden)`, &dialog),
		chromedp.Evaluate(`(() => { const u = `+undo+`, r = u.getBoundingClientRect(); return document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2) === u; })()`, &onTop),
	); err != nil {
		t.Fatal(err)
	}
	if dialog || !onTop {
		t.Errorf("after a failing unit on the draft page: repair dialog shown=%v, Undo on top=%v; want no dialog and Undo reachable", dialog, onTop)
	}
	// A real click on Undo takes the wish back.
	if err := chromedp.Run(ctx, chromedp.Click(`[data-bgn-draft] .bgn-b[aria-label^="Undo"]`)); err != nil {
		t.Fatal(err)
	}
	until(bar + `.querySelector('.bgn-count').textContent === 'Editing draft: 0 wishes' && document.querySelector('h1') && document.querySelector('h1').textContent === 'Notes'`)
	if e := errs(); len(e) > 0 {
		t.Errorf("js errors: %q", e)
	}
}
