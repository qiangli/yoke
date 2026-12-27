// Package shottest is the fake pages and the row reader that the live and
// solo tests of the full-page capture share (todo 15adb14a9582).
package shottest

import (
	"fmt"
	"image"
	"strings"
)

// Case is one page of numbered 100px rows: Rows of them must be in the
// capture, each once and in order — or, when Refused is set, the capture must
// fail with that text, because its bottom cannot be reached.
type Case struct {
	Name, Body string
	Rows       int
	Refused    string
	// Changing: the page never comes to rest, and the capture must say so.
	Changing bool
}

const (
	shell = `<style>html,body{height:100%;margin:0;overflow:hidden}</style>`
	main  = `<div id="m" style="height:100vh;overflow-y:auto"></div>`
)

// Cases are the layouts a stitched capture got wrong, and its plain ones.
var Cases = []Case{
	{Name: "document", Body: `<style>body{margin:0}</style><div id="m"></div><script>m.innerHTML = rows(30)</script>`, Rows: 30},
	{Name: "main scroller", Body: shell + main + `<script>m.innerHTML = rows(30)</script>`, Rows: 30},
	{Name: "panel in a long page", Body: `<style>body{margin:0}</style><div style="width:50px;height:40px;overflow:auto"><div style="height:100px"></div></div><div id="m"></div>
<script>m.innerHTML = rows(30)</script>`, Rows: 30},
	// Draws the rows for a scroll position a moment after the scroll.
	{Name: "late rendering", Body: shell + `<div id="m" style="height:100vh;overflow-y:auto"><div style="height:3000px;position:relative"><div id="v" style="position:absolute;left:0;right:0"></div></div></div>
<script>const draw = () => { const n = Math.floor(m.scrollTop / 100); v.style.top = n * 100 + 'px'; v.innerHTML = rows(Math.min(30, n + 12), n); };
draw(); m.addEventListener('scroll', () => { v.innerHTML = rows(12); v.style.top = m.scrollTop + 'px'; setTimeout(draw, 60); })</script>`, Rows: 30},
	// A virtual list: placeholders, redrawn all the time, until the rows of a
	// scroll position arrive.
	{Name: "rows after placeholders", Body: shell + `<div id="m" style="height:100vh;overflow-y:auto"><div style="height:3000px;position:relative"><div id="v" style="position:absolute;left:0;right:0"></div></div></div>
<script>let ready = true; const draw = () => { ready = true; const n = Math.floor(m.scrollTop / 100); v.style.top = n * 100 + 'px'; v.innerHTML = rows(Math.min(30, n + 12), n); };
let load = 0; draw(); setInterval(() => { if (!ready) v.innerHTML = '<div style="height:' + m.clientHeight + 'px;background:#ccc"></div>'; }, 50);
m.addEventListener('scroll', () => { ready = false; v.style.top = m.scrollTop + 'px'; clearTimeout(load); load = setTimeout(draw, 600); })</script>`, Rows: 30},
	// Something on the page is animated for good.
	{Name: "endless animation", Body: shell + main + `<div id="a" style="position:absolute;left:0;top:0;width:5px;height:5px"></div>
<script>m.innerHTML = rows(30); let n = 0; setInterval(() => { a.style.opacity = (n++ % 9) / 9; }, 20)</script>`, Rows: 30, Changing: true},
	// Stops only every 400 px, always further down than asked.
	{Name: "snaps forward", Body: shell + main + `<script>m.innerHTML = rows(30);
m.addEventListener('scroll', () => { m.scrollTop = Math.ceil(m.scrollTop / 400) * 400; })</script>`, Rows: 30},
	{Name: "CSS snap", Body: shell + `<div id="m" style="height:100vh;overflow-y:auto;scroll-snap-type:y mandatory"></div><script>
for (let i = 0; i < 30; i += 5) m.innerHTML += '<div style="scroll-snap-align:start">' + rows(i + 5, i) + '</div>'</script>`, Rows: 30},
	// The stops are further apart than the tile is high: rows between them
	// never show.
	{Name: "snaps past rows", Body: shell + main + `<script>m.innerHTML = rows(40); const stop = m.clientHeight + 200;
m.addEventListener('scroll', () => { m.scrollTop = Math.ceil(m.scrollTop / stop) * stop; })</script>`, Refused: "past row"},
	{Name: "page snaps past rows", Body: `<style>body{margin:0}</style><div id="m"></div><div style="width:50px;height:40px;overflow:auto"><div style="height:100px"></div></div>
<script>m.innerHTML = rows(40); const stop = innerHeight + 200;
addEventListener('scroll', () => scrollTo(0, Math.ceil(scrollY / stop) * stop))</script>`, Refused: "past row"},
	// Loads the rest of its rows on the first scroll.
	{Name: "grows on scroll", Body: shell + main + `<script>m.innerHTML = rows(12); let done = false;
m.addEventListener('scroll', () => { if (!done) { done = true; setTimeout(() => { m.innerHTML = rows(30); }, 30); } })</script>`, Rows: 30},
	// The main scroller comes after more small ones than the stitch takes.
	{Name: "ninth scroller", Body: shell + `<div id="s" style="height:30px;display:flex"></div><div id="m" style="height:calc(100vh - 30px);overflow-y:auto"></div>
<script>s.innerHTML = '<div style="width:20px;height:30px;overflow:auto"><div style="height:60px"></div></div>'.repeat(9); m.innerHTML = rows(30)</script>`, Rows: 30},
	{Name: "endless", Body: shell + main + `<script>let n = 12; m.innerHTML = rows(n);
m.addEventListener('scroll', () => { n += 12; m.innerHTML = rows(n); })</script>`, Refused: "grew"},
	{Name: "scroller jumps back", Body: shell + main + `<script>m.innerHTML = rows(18);
m.addEventListener('scroll', () => requestAnimationFrame(() => { m.scrollTop = 0; }))</script>`, Refused: "would not scroll"},
	{Name: "page jumps back", Body: `<style>body{margin:0}</style><div id="m"></div><div style="width:50px;height:40px;overflow:auto"><div style="height:100px"></div></div>
<script>m.innerHTML = rows(18); addEventListener('scroll', () => requestAnimationFrame(() => scrollTo(0, 0)))</script>`, Refused: "refusing"},
	{Name: "nested main scroller", Body: shell + `<div style="height:100vh;overflow:auto"><div style="height:110vh"><div id="m" style="height:90vh;overflow-y:auto"></div></div></div>
<script>m.innerHTML = rows(30)</script>`, Refused: "inside another"},
	{Name: "framed", Body: shell + `<iframe src="/rows" style="border:0;width:100%;height:100vh;display:block"></iframe>`, Refused: "frame"},
	// One capture holds 16384 px; past that Chrome repeats the page's top.
	{Name: "very tall document", Body: `<style>body{margin:0}</style><div id="m"></div><script>m.innerHTML = rows(170)</script>`, Refused: "16384"},
}

// Page is a case's HTML; the path /rows must serve Page(Cases[0]).
func Page(c Case) string {
	return `<!doctype html><title>` + c.Name + `</title><script>
function rows(n, from = 0) {
  let s = '';
  for (let i = from; i < n; i++) s += '<div style="height:100px;background:rgb(' + (10 + i) + ',200,50)"></div>';
  return s;
}</script>` + c.Body
}

// Said reports how the reply to a finished capture differs from what c asks
// for: the note that the page kept changing, in content and data, or none.
func Said(c Case, content, data string) error {
	if in := strings.Contains(content, "kept changing"); in != c.Changing || strings.Contains(data, `"changing":true`) != c.Changing {
		return fmt.Errorf("content %q, data %s: want the note that the page kept changing: %t", content, data, c.Changing)
	}
	return nil
}

// Check reads the numbered rows down the middle of img and reports how they
// differ from 0..n-1, each once and 100px high at scale 1.
func Check(img image.Image, n int) error {
	b := img.Bounds()
	x := b.Min.X + b.Dx()/2
	var got []string
	last, run := -1, 0
	flush := func() {
		if last >= 0 {
			got = append(got, fmt.Sprintf("%d:%d", last, run))
		}
	}
	for y := b.Min.Y; y < b.Max.Y; y++ {
		r, g, bl, _ := img.At(x, y).RGBA()
		row := -1
		if g>>8 == 200 && bl>>8 == 50 {
			row = int(r>>8) - 10
		}
		if row != last {
			flush()
			last, run = row, 0
		}
		run++
	}
	flush()
	want := make([]string, n)
	for i := range want {
		want[i] = fmt.Sprintf("%d:100", i)
	}
	if g, w := strings.Join(got, " "), strings.Join(want, " "); g != w {
		return fmt.Errorf("rows (number:height) are\n%s\nwant 0..%d once each, 100px high", g, n-1)
	}
	return nil
}
