//go:build verifydom

package webconsole

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/gorilla/websocket"

	"github.com/qiangli/yoke/pkg/hostguard"
)

// A real browser holds the other half of the rule: a foreign page cannot add
// the relay's headers, so RelayedOrigin is not open to it. The page tries every
// way it has, first from another site, then under a name turned to this server.
func TestDOMForeignPageCannotReachTheConsole(t *testing.T) {
	var mu sync.Mutex
	var reached []string
	guarded := httptest.NewServer(hostguard.Wrap(guardOptions(nil), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reached = append(reached, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if r.Header.Get("Upgrade") != "" {
			if c, err := (&websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}).Upgrade(w, r, nil); err == nil {
				c.Close()
			}
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html><title>own</title>"))
	})))
	defer guarded.Close()
	outside := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html><title>outside</title>"))
	}))
	defer outside.Close()
	port := guarded.URL[strings.LastIndex(guarded.URL, ":")+1:]
	outsidePort := outside.URL[strings.LastIndex(outside.URL, ":")+1:]

	alloc, stop := chromedp.NewExecAllocator(context.Background(), append(browserOpts(t),
		chromedp.Flag("host-resolver-rules", "MAP outside.example 127.0.0.1"))...)
	defer stop()
	ctx, cancel := chromedp.NewContext(alloc)
	defer cancel()
	ctx, cancelTime := context.WithTimeout(ctx, 90*time.Second)
	defer cancelTime()

	const attack = `(async (base) => {
  const marks = {'X-Forwarded-Host': location.host, 'X-Forwarded-Prefix': '/x', 'X-Forwarded-Proto': 'http'};
  const out = {};
  const get = async (name, path, init) => {
    try { const r = await fetch(base + path, init); out[name] = r.type + ' ' + r.status; } catch (e) { out[name] = 'failed'; }
  };
  await get('marked write', '/a1', {method: 'POST', headers: marks, body: 'x'});
  await get('marked write, no-cors', '/a2', {method: 'POST', mode: 'no-cors', headers: marks, body: 'x'});
  await get('plain write', '/a3', {method: 'POST', mode: 'no-cors', headers: {'Content-Type': 'text/plain'}, body: 'x'});
  await get('plain write, no referrer', '/a4', {method: 'POST', mode: 'no-cors', referrerPolicy: 'no-referrer', body: 'x'});
  navigator.sendBeacon(base + '/a5', 'x');
  await new Promise(done => {
    const ws = new WebSocket(base.replace('http', 'ws') + '/ws');
    ws.onopen = () => { out.socket = 'open'; done(); };
    ws.onerror = () => { out.socket = 'failed'; done(); };
  });
  await new Promise(done => setTimeout(done, 300));
  return JSON.stringify(out);
})`
	run := func(page, base string) map[string]string {
		t.Helper()
		mu.Lock()
		reached = nil
		mu.Unlock()
		var got string
		if err := chromedp.Run(ctx, chromedp.Navigate(page), chromedp.Evaluate(attack+`("`+base+`")`, &got, func(p *runtime.EvaluateParams) *runtime.EvaluateParams { return p.WithAwaitPromise(true) })); err != nil {
			t.Fatalf("%s: %v", page, err)
		}
		out := map[string]string{}
		if err := json.Unmarshal([]byte(got), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	for _, c := range []struct{ name, page, base string }{
		{"other site", "http://outside.example:" + outsidePort + "/", guarded.URL},
		{"other server here", outside.URL + "/", guarded.URL},
		{"turned name", "http://outside.example:" + port + "/", "http://outside.example:" + port},
	} {
		out := run(c.page, c.base)
		mu.Lock()
		if len(reached) != 0 || out["socket"] != "failed" {
			t.Errorf("%s: reached the server %v, page saw %v", c.name, reached, out)
		}
		mu.Unlock()
		t.Logf("%s: %v", c.name, out)
	}
	out := run("http://localhost:"+port+"/", "http://localhost:"+port)
	mu.Lock()
	defer mu.Unlock()
	if out["socket"] != "open" || len(reached) < 6 {
		t.Errorf("our own page: reached %v, saw %v", reached, out)
	}
}
