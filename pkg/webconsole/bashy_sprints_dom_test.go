// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/qiangli/yoke/pkg/board"
)

// The Sprint page says that something is hidden and where to show it, and the
// Settings button there does it.
func TestDOMBashySprintsSettingFromThePage(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	stubBoardWith(t, func() *board.Board { return &board.Board{BashyHidden: boardOptions().HideBashy} })
	base, ctx, errs := domEnv(t, Options{})
	const hidden = `document.getElementById("bd-scope").textContent.includes("own sprints are hidden")`
	pressed := func(v string) chromedp.Action {
		return chromedp.WaitVisible(`#bashy-sprints-seg button[data-bashy-val="`+v+`"][aria-pressed="true"]`, chromedp.ByQuery)
	}
	var still bool
	if err := chromedp.Run(ctx,
		chromedp.Navigate(base+"/sprint/"), chromedp.Poll(hidden, nil),
		chromedp.Navigate(base+"/"), chromedp.Click("#settings-btn", chromedp.ByQuery), pressed("hide"),
		chromedp.Click(`#bashy-sprints-seg button[data-bashy-val="show"]`, chromedp.ByQuery), pressed("show"),
		chromedp.Navigate(base+"/sprint/"), chromedp.Poll(`document.getElementById("bd-scope").textContent !== ""`, nil),
		chromedp.Evaluate(hidden, &still),
	); err != nil {
		t.Fatal(err)
	}
	if still {
		t.Error("the page still says bashy's sprints are hidden after Show")
	}
	assertNoJSErrors(t, "bashy sprints setting", errs())
}
