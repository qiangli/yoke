// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/board"
)

// The readings gauges.yaml yields on a real host: five percentages, four
// counts and seven lights. Three lights are raised, so lights are drawn
// beside the dials as they are on a busy day.
func gaugeRecords() []board.Gauge {
	v := func(n float64) *float64 { return &n }
	return []board.Gauge{
		{ID: "utilization", Cue: "speed", Label: "Agents", Value: v(0), Unit: "%", Level: "ok", Text: "0 / 72 busy", Detail: "utilization", Command: "bashy steward dashboard --expand utilization"},
		{ID: "cpu", Cue: "revs", Label: "CPU", Value: v(45.4), Unit: "%", Level: "ok", Text: "Load [8.17 5.25 4.28]", Detail: "resources", Command: "bashy resources system --json"},
		{ID: "memory", Cue: "temperature", Label: "Memory free", Value: v(63), Unit: "%", Level: "ok", Text: "22.7GiB free", Detail: "resources", Command: "bashy resources system --json"},
		{ID: "disk", Cue: "disk", Label: "Disk free", Value: v(81.5), Unit: "%", Level: "ok", Text: "1.5TiB free", Detail: "resources", Command: "bashy resources system --json"},
		{ID: "fuel", Cue: "fuel", Label: "Quota left", Value: v(82), Unit: "%", Level: "ok", Text: "Reset Dec 26 18:01", Detail: "quota", Command: "bashy model quota --json"},
		{ID: "resources", Cue: "alarm", Label: "Resources", Value: v(0), Level: "ok", Detail: "resources", Command: "bashy resources system --json"},
		{ID: "throttled", Cue: "alarm", Label: "Throttled accounts", Value: v(0), Level: "ok", Detail: "quota", Command: "bashy model quota --refresh"},
		{ID: "review", Cue: "review", Label: "Waiting for review", Value: v(13), Level: "notice", Text: "oldest 234m", Detail: "work", Command: "bashy sprint accept N STORY"},
		{ID: "blocked", Cue: "alarm", Label: "Blocked", Value: v(0), Level: "ok", Detail: "work", Command: "bashy sprint wait N --for blocked"},
		{ID: "decisions", Cue: "decisions", Label: "Decisions", Value: v(1), Level: "alert", Text: "oldest 15m", Detail: "needs", Command: "bashy approve allow|deny ID"},
		{ID: "failed", Cue: "alarm", Label: "Failed commands · last hour", Value: v(3), Level: "warning", Detail: "trip", Command: "bashy otel failed"},
		{ID: "duties", Cue: "alarm", Label: "Failed duties", Value: v(2), Level: "warning", Detail: "steward", Command: "bashy steward duties --json"},
		{ID: "runs", Cue: "alarm", Label: "Blocked or stale runs", Value: v(1), Level: "warning", Detail: "runs", Command: "bashy weave doctor"},
		{ID: "ready", Cue: "ready", Label: "Ready for test", Value: v(0), Level: "warning", Detail: "ready", Command: "bashy sprint ready --json"},
		{ID: "flat-tire", Cue: "flat-tire", Label: "Stalled sessions", Value: v(1), Level: "alert", Text: "oldest 10m", Detail: "sessions", Command: "bashy steward dashboard --expand sessions"},
		{ID: "odometer", Cue: "odometer", Label: "Closed today", Value: v(43), Level: "ok", Text: "Model cost unavailable", Detail: "trip", Command: "bashy todo list --all"},
	}
}

type tile struct {
	ID, Label, Reading, Aria, Title, Color, Fill string
	Graphics                                     int
	Left, Right, Top, Bottom, Baseline           float64
}

type light struct {
	ID       string
	Graphics int
	Icon     bool
}

// What the page laid out, read off the rendered boxes.
type layout struct {
	Dials   []tile
	Lights  []light
	Left    float64 // inside edges of the instrument frame
	Right   float64
	Summary []string // the #bd-summary labels
	Wider   bool     // the part itself runs past the window
}

const statsLayoutProbe = `(() => {
  const stats = document.querySelector("bashy-stats");
  const px = n => Math.round(n * 10) / 10;
  const graphics = g => g.querySelectorAll("svg,img,canvas").length;
  const box = stats.querySelector(".instruments").getBoundingClientRect();
  const dials = [...stats.querySelectorAll(".instruments > bashy-gauge")].map(g => {
    const r = g.getBoundingClientRect(), svg = g.querySelector("svg[data-gauge]"), s = svg.getBoundingClientRect();
    return {id: svg.dataset.gauge, label: g.querySelector("strong").textContent, reading: svg.textContent,
      graphics: graphics(g), aria: svg.getAttribute("aria-label") || "", title: g.querySelector("button").title,
      color: getComputedStyle(g).color, fill: getComputedStyle(svg.querySelector("text")).fill,
      left: px(r.left), right: px(r.right), top: px(r.top), bottom: px(r.bottom),
      // The reading's baseline: y=67 of the 80-unit box, from the tile's top.
      baseline: px(s.top + s.height * 67 / 80 - r.top)};
  });
  const lights = [...stats.querySelectorAll(":scope > div:not(.instruments) > bashy-gauge")].map(g => ({
    id: g.querySelector("[data-light]").dataset.light, graphics: graphics(g), icon: !!g.querySelector("svg.icon")}));
  return JSON.stringify({dials, lights, left: px(box.left + 1), right: px(box.right - 1),
    summary: [...document.querySelectorAll("#bd-summary .bd-stat .k")].map(n => n.textContent),
    wider: document.querySelector("bashy-stats").getBoundingClientRect().right > window.innerWidth + 1});
})()`

// One image per stat, on the shared part as the sprint board draws it.
//
// Before Sprint 968 a dial or a count carried a 16 px icon above a second
// graphic, a count's figure was shorter than a dial's, so the rows had two
// heights, and nine instruments in a five-column grid left the last cell blank.
// The page also drew cpu, memory and disk a second time under the gauges. None
// of that is in the bytes; it is read here off the laid-out boxes, at a wide
// window, at the narrowest one that still holds five across, and on a phone.
func TestDOMStatsOneImagePerStat(t *testing.T) {
	stubBoard(t)
	base := collectBoardFn
	stubBoardWith(t, func() *board.Board {
		b, _ := base(context.Background())
		b.Gauges = gaugeRecords()
		return b
	})
	url, ctx, errs := domEnv(t, Options{})
	const drawn = `document.querySelectorAll("bashy-stats .instruments > bashy-gauge").length===9`
	near := func(a, b float64) bool { return math.Abs(a-b) <= 1.5 }
	readings := map[string]string{"utilization": "0%", "cpu": "45.4%", "memory": "63%", "disk": "81.5%", "fuel": "82%",
		"decisions": "1", "ready": "0", "flat-tire": "1", "odometer": "43"}
	// Tiles per row: five across and four, until the part is too narrow to
	// hold five, then three across. A short last row shares the width.
	for _, c := range []struct {
		width, height, scale int64
		mobile               bool
		rows                 []int
	}{{1280, 900, 1, false, []int{5, 4}}, {760, 900, 1, false, []int{5, 4}}, {390, 844, 3, true, []int{3, 3, 3}}} {
		var raw string
		if err := chromedp.Run(ctx,
			emulation.SetDeviceMetricsOverride(c.width, c.height, float64(c.scale), c.mobile),
			chromedp.Navigate(url+"/sprint/"),
			chromedp.Poll(drawn, nil, chromedp.WithPollingTimeout(20*time.Second)),
			chromedp.Evaluate(statsLayoutProbe, &raw),
		); err != nil {
			t.Fatalf("%dpx: %v", c.width, err)
		}
		var laid layout
		if err := json.Unmarshal([]byte(raw), &laid); err != nil {
			t.Fatalf("%dpx: %v", c.width, err)
		}
		if laid.Wider {
			t.Errorf("%dpx: the stats run past the window", c.width)
		}

		// One image per stat, and the number is in it.
		if len(laid.Dials) != len(readings) {
			t.Errorf("%dpx: %d dials drawn, want %d", c.width, len(laid.Dials), len(readings))
		}
		for _, d := range laid.Dials {
			if d.Graphics != 1 {
				t.Errorf("%dpx: %s draws %d graphics, want exactly one", c.width, d.ID, d.Graphics)
			}
			if want := readings[d.ID]; d.Reading != want {
				t.Errorf("%dpx: %s reads %q, want %q", c.width, d.ID, d.Reading, want)
			}
			if !strings.HasPrefix(d.Aria, d.Label) || d.Title == "" {
				t.Errorf("%dpx: %s lost its name or its title: aria=%q title=%q", c.width, d.ID, d.Aria, d.Title)
			}
		}
		// A light has no second graphic: its icon is the one image.
		if len(laid.Lights) != 3 {
			t.Errorf("%dpx: %d lights drawn, want the three raised ones", c.width, len(laid.Lights))
		}
		for _, l := range laid.Lights {
			if l.Graphics != 1 || !l.Icon {
				t.Errorf("%dpx: light %s draws %d graphics (icon=%v), want its one icon", c.width, l.ID, l.Graphics, l.Icon)
			}
		}
		// Colour follows the level: on the tile, and on the number of a count,
		// which has no arc to carry it. The figure of an ok count is the plain one.
		color, fill := map[string]string{}, map[string]string{}
		for _, d := range laid.Dials {
			color[d.ID], fill[d.ID] = d.Color, d.Fill
		}
		for _, raised := range []string{"ready", "decisions", "flat-tire"} {
			if color["cpu"] == "" || color[raised] == color["cpu"] {
				t.Errorf("%dpx: %s has the colour of an ok dial: %s", c.width, raised, color[raised])
			}
			if fill["odometer"] == "" || fill[raised] == fill["odometer"] {
				t.Errorf("%dpx: the %s number is drawn in the colour of an ok one: %s", c.width, raised, fill[raised])
			}
		}

		// Rows: one height, one number baseline, filled to both edges.
		var rows [][]tile
		for i, d := range laid.Dials {
			if i == 0 || !near(d.Top, laid.Dials[i-1].Top) {
				rows = append(rows, nil)
			}
			rows[len(rows)-1] = append(rows[len(rows)-1], d)
		}
		var shape []int
		for _, row := range rows {
			shape = append(shape, len(row))
			if !near(row[0].Left, laid.Left) || !near(row[len(row)-1].Right, laid.Right) {
				t.Errorf("%dpx: a row of %d ends at %.1f, want %.1f: a blank cell is left in the row", c.width, len(row), row[len(row)-1].Right, laid.Right)
			}
			for i, d := range row {
				if !near(d.Bottom, row[0].Bottom) {
					t.Errorf("%dpx: %s is %.1f tall and %s %.1f in the same row", c.width, d.ID, d.Bottom-d.Top, row[0].ID, row[0].Bottom-row[0].Top)
				}
				if !near(d.Baseline, laid.Dials[0].Baseline) {
					t.Errorf("%dpx: the %s number sits at %.1f, the %s number at %.1f", c.width, d.ID, d.Baseline, laid.Dials[0].ID, laid.Dials[0].Baseline)
				}
				if i > 0 && (d.Left-row[i-1].Right < 0 || d.Left-row[i-1].Right > 2) {
					t.Errorf("%dpx: %.1fpx between %s and %s, want the 1px line", c.width, d.Left-row[i-1].Right, row[i-1].ID, d.ID)
				}
			}
		}
		first := rows[0][0].Bottom - rows[0][0].Top
		for _, row := range rows[1:] {
			if h := row[0].Bottom - row[0].Top; !near(h, first) {
				t.Errorf("%dpx: a row is %.1f tall and another %.1f", c.width, h, first)
			}
		}
		if !slices.Equal(shape, c.rows) {
			t.Errorf("%dpx: rows of %v, want %v", c.width, shape, c.rows)
		}

		// CPU, memory and disk are said once: by the gauges.
		summary := strings.Join(laid.Summary, " ")
		for _, gone := range []string{"cpu", "memory", "disk"} {
			if strings.Contains(summary, gone) {
				t.Errorf("%dpx: #bd-summary draws %s again: %q", c.width, gone, summary)
			}
		}
		for _, kept := range []string{"sprints", "runs", "needs steward", "in flight", "todos", "median eta"} {
			if !strings.Contains(summary, kept) {
				t.Errorf("%dpx: #bd-summary lost %q: %q", c.width, kept, summary)
			}
		}
	}
	assertNoJSErrors(t, "stats", errs())

	// Light and dark: the figure takes its colour from the theme.
	const figure = `getComputedStyle(document.querySelector("bashy-stats [data-gauge=cpu] text")).fill`
	var darkFill, lightFill string
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`document.documentElement.setAttribute("data-theme","dark"); `+figure, &darkFill),
		chromedp.Evaluate(`document.documentElement.setAttribute("data-theme","light"); `+figure, &lightFill),
	); err != nil {
		t.Fatal(err)
	}
	if darkFill == "" || darkFill == lightFill {
		t.Errorf("the figure has one colour in dark and in light: dark=%q light=%q", darkFill, lightFill)
	}
}
