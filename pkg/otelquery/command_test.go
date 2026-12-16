package otelquery

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGuessedQueryAndSummary(t *testing.T) {
	var gotPath, gotQuery, gotLimit string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.Query().Get("query")
		gotLimit = r.URL.Query().Get("limit")
		w.Header().Set("Content-Type", "application/json")
		// REAL VictoriaTraces schema (copied from a live store): span named value.<name>,
		// event attributes buried under event:event_attr:<name>:<index>, service under
		// resource_attr:. The previous fixture used flat names the store never emits, so it
		// passed against a schema that does not exist and the verb returned 0 in production.
		w.Write([]byte(`[
{"trace_id":"t1","span_id":"s1","name":"value.context_tokens","resource_attr:service.name":"ycode","event:event_name:0":"value","event:event_attr:value.name:0":"context_tokens","event:event_attr:value.amount:0":"123","event:event_attr:value.source:0":"estimate"},
{"trace_id":"t2","span_id":"s2","name":"value.price","resource_attr:service.name":"ycode","event:event_name:0":"value","event:event_attr:value.name:0":"price","event:event_attr:value.amount:0":"1.2","event:event_attr:value.source:0":"GUESS-default-rate"},
{"trace_id":"t3","span_id":"s3","name":"value.context_tokens","resource_attr:service.name":"bashy","event:event_name:0":"value","event:event_attr:value.name:0":"context_tokens","event:event_attr:value.amount:0":"99","event:event_attr:value.source:0":"estimate"},
{"trace_id":"t4","span_id":"s4","name":"value.context_tokens","resource_attr:service.name":"ycode","event:event_name:0":"value","event:event_attr:value.name:0":"context_tokens","event:event_attr:value.amount:0":"456","event:event_attr:value.source:0":"estimate"}
]`))
	}))
	defer srv.Close()
	c := NewClient(srv.URL)
	env, err := c.Guessed(t.Context(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/traces/select/logsql/query" {
		t.Fatalf("path = %q", gotPath)
	}
	// The store buries value.source at event:event_attr:value.source:0, which LogsQL cannot
	// filter by the bare name -- so the verb selects by span name and filters guesses in code.
	if gotQuery != "name:value.*" {
		t.Fatalf("query = %q, want name:value.* (a span-name filter that the real store matches)", gotQuery)
	}
	if gotLimit != "201" {
		t.Fatalf("limit = %q", gotLimit)
	}
	// GROUPING IS WHAT MAKES THE OUTPUT BOUNDED. Without it this verb returns a data dump,
	// which is the bug the whole feature exists to avoid: an agent must read every byte you
	// hand it.
	//
	// The key is (source, value_name, SERVICE) — deliberately including the service, because
	// "ycode's context gate is running on an estimate" and "bashy's is" are DIFFERENT FACTS.
	// Merging them across services would hide exactly what you need to know.
	//
	// This test asserted Count==2 against a fixture with no two rows from the same service,
	// so it never passed and never exercised grouping. The fixture now has two ycode
	// estimates (t1, t4), which must collapse to one item with Count 2.
	if env.TotalMatches != 4 {
		t.Fatalf("TotalMatches = %d, want 4 (the raw row count)", env.TotalMatches)
	}
	if len(env.Items) != 3 {
		t.Fatalf("got %d items, want 3 — 4 rows must group to 3 distinct (source,name,service) keys:\n%+v",
			len(env.Items), env.Items)
	}

	var ycodeEstimates *SummaryItem
	for i := range env.Items {
		if env.Items[i].Source == "estimate" && env.Items[i].Service == "ycode" {
			ycodeEstimates = &env.Items[i]
		}
	}
	if ycodeEstimates == nil {
		t.Fatalf("no grouped item for (estimate, ycode):\n%+v", env.Items)
	}
	if ycodeEstimates.Count != 2 {
		t.Errorf("(estimate, ycode) has Count %d, want 2 — the two ycode estimates did not "+
			"group, so this verb returns raw rows instead of a summary", ycodeEstimates.Count)
	}
	if !strings.Contains(ycodeEstimates.Key, "estimate") || !strings.Contains(ycodeEstimates.Key, "ycode") {
		t.Errorf("key = %q — it must name both the SOURCE and the SERVICE, or the reader "+
			"cannot tell who is guessing", ycodeEstimates.Key)
	}
}

func TestBoundsQueryAndSummary(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("query") != "name:bound.*" {
			t.Fatalf("query = %q, want name:bound.*", r.URL.Query().Get("query"))
		}
		w.Write([]byte(`[
{"trace_id":"t1","name":"bound.rate_limit","span_attr:bound.was_hit":"true","event:event_attr:bound.kind:0":"rate_limit","event:event_attr:bound.limit:0":"90","event:event_attr:bound.actual:0":"130"},
{"trace_id":"t2","name":"bound.rate_limit","span_attr:bound.was_hit":"true","event:event_attr:bound.kind:0":"rate_limit","event:event_attr:bound.limit:0":"90","event:event_attr:bound.actual:0":"100"},
{"trace_id":"t3","name":"bound.bytes","span_attr:bound.was_hit":"true","event:event_attr:bound.kind:0":"bytes","event:event_attr:bound.limit:0":"1000","event:event_attr:bound.actual:0":"1200"}
]`))
	}))
	defer srv.Close()
	env, err := NewClient(srv.URL).Bounds(t.Context(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if env.TotalMatches != 3 || len(env.Items) != 3 {
		t.Fatalf("bad bounds: %+v", env)
	}
}

func TestFailedGroupsIdenticalFailures(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[
{"trace_id":"t1","name":"exec go test","status_code":"2","span_attr:cmd.name":"go test","span_attr:cmd.exit_code":"1","span_attr:cmd.cwd":"/repo","span_attr:agent.principal":"codex","duration":"100000"},
{"trace_id":"t2","name":"exec go test","status_code":"2","span_attr:cmd.name":"go test","span_attr:cmd.exit_code":"1","span_attr:cmd.cwd":"/repo","span_attr:agent.principal":"codex","duration":"90000"},
{"trace_id":"t3","name":"exec go vet","status_code":"0","span_attr:cmd.name":"go vet","span_attr:cmd.exit_code":"0","span_attr:cmd.cwd":"/repo"}
]`))
	}))
	defer srv.Close()
	env, err := NewClient(srv.URL).Failed(t.Context(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if env.TotalMatches != 3 || len(env.Items) != 1 || env.Items[0].Count != 2 {
		t.Fatalf("bad failed summary: %+v", env)
	}
}

func TestCostSumsTokenUseFromSpans(t *testing.T) {
	var gotPath, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.Query().Get("query")
		w.Header().Set("Content-Type", "application/json")
		// REAL VictoriaTraces schema: usage attributes buried under span_attr:,
		// service under resource_attr:. Two cligw call spans for one model and
		// one turn span with no usage, which must not count.
		w.Write([]byte(`[
{"trace_id":"t1","span_id":"s1","name":"cligw gpt-test","resource_attr:service.name":"bashy","span_attr:gen_ai.request.model":"gpt-test","span_attr:gen_ai.usage.input_tokens":"100","span_attr:gen_ai.usage.output_tokens":"50","span_attr:bashy.gen_ai.cost.usd":"0.01","span_attr:bashy.gen_ai.pricing_known":"true"},
{"trace_id":"t1","span_id":"s2","name":"gen_ai.turn","resource_attr:service.name":"bashy"},
{"trace_id":"t2","span_id":"s3","name":"chat gpt-test","resource_attr:service.name":"bashy","span_attr:gen_ai.response.model":"gpt-test","span_attr:gen_ai.usage.input_tokens":"200","span_attr:gen_ai.usage.output_tokens":"100","span_attr:bashy.gen_ai.cost.usd":"0.03","span_attr:bashy.gen_ai.pricing_known":"true"},
{"trace_id":"t3","span_id":"s4","name":"cligw other-model","resource_attr:service.name":"bashy","span_attr:gen_ai.request.model":"other-model","span_attr:gen_ai.usage.input_tokens":"10","span_attr:gen_ai.usage.output_tokens":"5","span_attr:bashy.gen_ai.pricing_known":"false"}
]`))
	}))
	defer srv.Close()
	env, err := NewClient(srv.URL).Cost(t.Context(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/traces/select/logsql/query" {
		t.Fatalf("path = %q, want the trace store, not metrics", gotPath)
	}
	if !strings.Contains(gotQuery, "cligw") || !strings.Contains(gotQuery, "chat") {
		t.Fatalf("query = %q, want a span-name selector covering call spans", gotQuery)
	}
	if env.TotalMatches != 4 {
		t.Fatalf("TotalMatches = %d, want 4 (raw row count)", env.TotalMatches)
	}
	if len(env.Items) != 2 {
		t.Fatalf("items = %d, want 2 (one per model)", len(env.Items))
	}
	// gpt-test: (100+50)+(200+100) tokens, 0.01+0.03 cost, 2 runs.
	if env.Items[0].Model != "gpt-test" || env.Items[0].Tokens != 450 {
		t.Fatalf("first item = %+v, want gpt-test with 450 tokens", env.Items[0])
	}
	if env.Items[0].CostUSD != 0.04 || env.Items[0].Count != 2 {
		t.Fatalf("gpt-test cost/count = %v/%d, want 0.04/2", env.Items[0].CostUSD, env.Items[0].Count)
	}
}

func TestCostSuspectQuery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`[
{"trace_id":"t1","span_id":"s1","name":"cligw gpt-test","span_attr:gen_ai.request.model":"gpt-test","span_attr:gen_ai.usage.input_tokens":"100","span_attr:gen_ai.usage.output_tokens":"50","span_attr:bashy.gen_ai.cost.usd":"0.01","span_attr:bashy.gen_ai.pricing_known":"true"},
{"trace_id":"t3","span_id":"s4","name":"cligw other-model","span_attr:gen_ai.request.model":"other-model","span_attr:gen_ai.usage.input_tokens":"10","span_attr:gen_ai.usage.output_tokens":"5","span_attr:bashy.gen_ai.pricing_known":"false"}
]`))
	}))
	defer srv.Close()
	env, err := NewClient(srv.URL).Cost(t.Context(), Options{Suspect: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(env.Items) != 1 || env.Items[0].Model != "other-model" {
		t.Fatalf("suspect items = %+v, want only pricing-unknown other-model", env.Items)
	}
	if env.Items[0].Tokens != 15 {
		t.Fatalf("suspect tokens = %v, want 15", env.Items[0].Tokens)
	}
}

func TestTraceStore502NamesStoreCauseAndFix(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	_, err := NewClient(srv.URL).Failed(t.Context(), Options{})
	if err == nil {
		t.Fatal("want an error, got nil")
	}
	msg := err.Error()
	for _, want := range []string{
		"the OTel trace store",
		"backend process is down",
		"bashy otel serve",
		"bashy otel query bounds",
	} {
		if !strings.Contains(msg, want) {
			t.Fatalf("error %q misses %q", msg, want)
		}
	}
}

func TestTracesReachableFalseWhenTraceBackendDown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	if NewClient(srv.URL).TracesReachable(t.Context()) {
		t.Fatal("TracesReachable = true against a 502 backend")
	}
}

func TestWhySlowSummarizesTrace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/traces/select/jaeger/api/traces/abc" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		w.Write([]byte(`{"data":[{"spans":[
{"spanID":"s1","operationName":"turn","duration":40000000},
{"spanID":"s2","operationName":"rate wait","duration":50000000,"tags":[{"key":"bound.kind","value":"rate_limit"}]}
]}]}`))
	}))
	defer srv.Close()
	env, err := NewClient(srv.URL).WhySlow(t.Context(), "abc", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if env.Trace.SpanCount != 2 || env.Trace.BoundWaitMS != 50_000 {
		b, _ := json.Marshal(env)
		t.Fatalf("bad trace summary: %s", b)
	}
}
