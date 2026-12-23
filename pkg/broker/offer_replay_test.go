package broker

import (
	"context"
	"encoding/json"
	"github.com/qiangli/yoke/pkg/coopauth"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func remoteFixture(t *testing.T, run OfferRunner) (Options, OfferRecord) {
	t.Helper()
	opts := Options{OffersDir: t.TempDir(), Token: testToken}
	o := OfferRecord{Name: "sample", SSOSecret: "fixture", Definition: json.RawMessage(`{"name":"sample","class":"tool","unit":"call"}`)}
	if err := SaveOffer(opts.OffersDir, o); err != nil {
		t.Fatal(err)
	}
	offerRunner.Lock()
	old := offerRunner.run
	offerRunner.run = run
	offerRunner.Unlock()
	t.Cleanup(func() { RegisterOfferRunner(old) })
	return opts, o
}

func remotePost(b *Broker, o OfferRecord, relation, body string) *httptest.ResponseRecorder {
	r := signedOfferAt("POST", "/offers/sample", o.Name, o.SSOSecret, relation, time.Now())
	r.Body = io.NopCloser(strings.NewReader(body))
	w := httptest.NewRecorder()
	b.ServeHTTP(w, r)
	return w
}
func TestRemoteVerifiedCaller(t *testing.T) {
	for _, rel := range []string{coopauth.RelOwner, coopauth.RelMember} {
		called := false
		opts, o := remoteFixture(t, func(ctx context.Context, _ OfferRecord, args map[string]any) (json.RawMessage, any, error) {
			called = true
			caller, ok := coopauth.CallerFromOffer(ctx)
			if !ok || caller.Relation != rel || caller.User != "member@example.test" {
				t.Fatal("lost verified actor")
			}
			return json.RawMessage(`{}`), nil, nil
		})
		b, err := New(t.Context(), opts)
		if err != nil {
			t.Fatal(err)
		}
		w := remotePost(b, o, rel, `{"args":{"principal":"someone-else","origin":"another"}}`)
		if w.Code != 200 || !called {
			t.Fatal(w.Code, w.Body.String())
		}
	}
}
func TestRemoteRequestID(t *testing.T) {
	var calls atomic.Int32
	opts, o := remoteFixture(t, func(context.Context, OfferRecord, map[string]any) (json.RawMessage, any, error) {
		calls.Add(1)
		return json.RawMessage(`{"ok":true}`), nil, nil
	})
	now := time.Now()
	opts.Now = func() time.Time { return now }
	restart := func() *Broker {
		b, err := New(t.Context(), opts)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	b := restart()
	const body = `{"request_id":"job","args":{}}`
	results := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { results <- remotePost(b, o, coopauth.RelOwner, body) }()
	}
	a, c := <-results, <-results
	if a.Code != 200 || c.Code != 200 || a.Body.String() != c.Body.String() || calls.Load() != 1 {
		t.Fatal("concurrent replay", a.Code, c.Code, calls.Load())
	}
	var units float64
	for _, rec := range b.audit.snapshot() {
		units += rec.Units
	}
	if units != 1 {
		t.Fatal("metered", units)
	}
	b = restart()
	if w := remotePost(b, o, coopauth.RelOwner, body); w.Body.String() != a.Body.String() || calls.Load() != 1 {
		t.Fatal("restart replay")
	}
	if w := remotePost(b, o, coopauth.RelOwner, `{"request_id":"job","args":{"count":2}}`); w.Code != 409 {
		t.Fatal("changed input", w.Code)
	}
	if w := remotePost(b, o, coopauth.RelMember, body); w.Code != 200 || calls.Load() != 2 {
		t.Fatal("relation scope")
	}
	now = now.Add(24 * time.Hour)
	if w := remotePost(b, o, coopauth.RelOwner, body); w.Code != 200 || calls.Load() != 3 {
		t.Fatal("expiry")
	}
	// Simulate interruption after reservation, before writing a result.
	func() {
		defer func() {
			if recover() != "interrupted" {
				t.Fatal("expected interrupted run")
			}
		}()
		b.replayOffer(httptest.NewRecorder(), opts.OffersDir, o, peerAuthorization{}, "lost", nil, func(http.ResponseWriter) { panic("interrupted") })
	}()
	w := httptest.NewRecorder()
	restart().replayOffer(w, opts.OffersDir, o, peerAuthorization{}, "lost", nil, func(http.ResponseWriter) { t.Fatal("repeated an unknown effect") })
	if w.Code != 503 || strings.TrimSpace(w.Body.String()) != "unknown" {
		t.Fatal("expected unknown")
	}
}
