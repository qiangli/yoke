package otelquery

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestFlowReportsReviewWaitAndDispatchToMerged(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query().Get("query")
		w.Header().Set("Content-Type", "application/json")
		// Sprint event spans in the live VictoriaTraces schema: custom
		// attributes under span_attr:, one row per lifecycle event.
		w.Write([]byte(`[
{"_time":"2026-12-16T06:00:00Z","name":"dispatch sprint-906","span_attr:cicd.pipeline.run.id":"906","span_attr:cicd.pipeline.action.name":"dispatch","span_attr:cicd.pipeline.task.name":"aaa","span_attr:bashy.seat.worker.name":"w1"},
{"_time":"2026-12-16T06:10:00Z","name":"claim sprint-906","span_attr:cicd.pipeline.run.id":"906","span_attr:cicd.pipeline.action.name":"claim","span_attr:cicd.pipeline.task.name":"aaa"},
{"_time":"2026-12-16T06:20:00Z","name":"submit sprint-906","span_attr:cicd.pipeline.run.id":"906","span_attr:cicd.pipeline.action.name":"submit","span_attr:cicd.pipeline.task.name":"aaa"},
{"_time":"2026-12-16T06:29:00Z","name":"accept sprint-906","span_attr:cicd.pipeline.run.id":"906","span_attr:cicd.pipeline.action.name":"accept","span_attr:cicd.pipeline.task.name":"aaa"},
{"_time":"2026-12-16T06:40:00Z","name":"merge sprint-906","span_attr:cicd.pipeline.run.id":"906","span_attr:cicd.pipeline.action.name":"merge","span_attr:cicd.pipeline.task.name":"aaa"},
{"_time":"2026-12-16T06:05:00Z","name":"dispatch sprint-907","span_attr:cicd.pipeline.run.id":"907","span_attr:cicd.pipeline.action.name":"dispatch","span_attr:cicd.pipeline.task.name":"zzz"},
{"_time":"2026-12-16T06:15:00Z","name":"submit sprint-906","span_attr:cicd.pipeline.run.id":"906","span_attr:cicd.pipeline.action.name":"submit","span_attr:cicd.pipeline.task.name":"bbb"}
]`))
	}))
	defer srv.Close()
	rep, err := NewClient(srv.URL).Flow(t.Context(), "906", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if gotQuery != "name:*sprint-906*" {
		t.Fatalf("query = %q, want a span-name selector for the sprint", gotQuery)
	}
	if len(rep.Stories) != 2 {
		t.Fatalf("stories = %+v, want aaa and bbb only (907 filtered)", rep.Stories)
	}
	aaa := rep.Stories[0]
	if aaa.Story != "aaa" {
		t.Fatalf("first story = %q, want aaa", aaa.Story)
	}
	if aaa.ReviewWait == nil || *aaa.ReviewWait != 9*time.Minute {
		t.Fatalf("review wait = %v, want 9m (submit 06:20 to accept 06:29)", aaa.ReviewWait)
	}
	if aaa.DispatchToMerged == nil || *aaa.DispatchToMerged != 40*time.Minute {
		t.Fatalf("dispatch-to-merged = %v, want 40m (dispatch 06:00 to merge 06:40)", aaa.DispatchToMerged)
	}
	bbb := rep.Stories[1]
	if !bbb.Submitted || bbb.Accepted || bbb.ReviewWait != nil {
		t.Fatalf("bbb = %+v, want submitted, not accepted, no wait", bbb)
	}
}

func TestFlowRequiresSprint(t *testing.T) {
	if _, err := NewClient("http://127.0.0.1:1").Flow(t.Context(), "", time.Hour); err == nil {
		t.Fatal("want an error for an empty sprint id, got nil")
	}
}
