package weave

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/hostauth"
)

func hostedAnswerPair(q *TodayAnswerRequest) (Event, gatewayDirective) {
	id := uuid.New()
	id[6] = 0x80
	id[7] = 0x74
	d := gatewayDirective{TaskID: id.String(), IdempotencyKey: id.String(), Verb: "run", Host: sessionHostName()}
	d.Args.Tool = "today_answer"
	d.Args.Answer = q
	raw, _ := json.Marshal(map[string]any{
		"verb":            d.Verb,
		"task_id":         d.TaskID,
		"idempotency_key": d.IdempotencyKey,
		"host":            d.Host,
		"args": map[string]any{
			"tool":   "today_answer",
			"answer": q,
		},
	})
	return Event{
		Kind:    "directive",
		Created: time.Now(),
		Author:  "paired",
		ID:      uuid.NewSHA1(uuid.NameSpaceURL, []byte("cloudbox:mcp:directive:paired:"+d.TaskID)).String(),
		Detail:  raw,
	}, d
}

func TestTodayAnswerClosedChannel(t *testing.T) {
	isolateGateway(t)
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	t.Setenv("BASHY_ASK_DIR", t.TempDir())
	t.Setenv(ask.PersonProofEnv, "none") // a service has no terminal
	t.Setenv("BASHY_AGENT", "")
	t.Setenv("BASHY_AGENT_ID", "")
	t.Setenv("WEAVE_AGENT", "")
	t.Setenv("BASHY_PRINCIPAL", "")
	dir := filepath.Join(config, "outpost")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agent.json"), []byte(`{"cloudbox":{"owner_email":"paired"}}`), 0600); err != nil {
		t.Fatal(err)
	}

	human, err := hostauth.CurrentUser()
	if err != nil || human == "" {
		t.Fatalf("CurrentUser: %v", err)
	}
	t.Setenv("USER", human)

	req, err := ask.RaiseNeed(ask.NeedSpec{
		Kind:    ask.NeedApproval,
		Title:   "Approve sprint release?",
		Options: []ask.ApprovalOption{{ID: "yes", Name: "Approve release"}, {ID: "no", Name: "Hold"}},
		Risk:    []string{"deploy"},
		Key:     "today-answer-test-1",
	})
	if err != nil {
		t.Fatalf("RaiseNeed: %v", err)
	}

	// 1. Rejection matrix for forged/malformed directives.
	baseQ := &TodayAnswerRequest{
		Op:         "confirm",
		RequestID:  req.ID,
		Verdict:    ask.VerdictAllow,
		OptionID:   "yes",
		Digest:     ask.NeedDigest(req),
		ExpiresAt:  time.Now().UTC().Add(5 * time.Minute).Format(time.RFC3339),
		ProposedBy: "Claude",
	}
	for i := range 9 {
		ev, d := hostedAnswerPair(baseQ)
		owner := "paired"
		switch i {
		case 0:
			owner = "stranger"
		case 1:
			ev.ID = uuid.NewString() // forged event ID
		case 2:
			d.TaskID = uuid.NewString() // non-UUIDv8 0x74 (ordinary run task ID)
		case 3:
			d.Args.Argv = []string{"approve", "allow", req.ID}
		case 4:
			d.Args.Answer = &TodayAnswerRequest{Op: "other", RequestID: req.ID}
		case 5:
			ev.Created = time.Now().Add(-time.Minute) // stale directive
		case 6:
			d.Args.Answer = nil
		case 7:
			d.Verb = "approve"
		case 8:
			// Extra field in raw JSON args envelope must be rejected.
			ev.Detail = []byte(`{"verb":"run","task_id":"` + d.TaskID + `","idempotency_key":"` + d.TaskID + `","host":"` + d.Host + `","args":{"tool":"today_answer","answer":{"op":"inspect","request_id":"` + req.ID + `"},"extra":true}}`)
		}
		if validTodayAnswerDirective(ev, d, owner) {
			t.Fatalf("case %d: forged today_answer directive unexpectedly accepted", i)
		}
	}

	// 2. Inspect returns live request and digest without answering.
	inspectEv, inspectD := hostedAnswerPair(&TodayAnswerRequest{Op: "inspect", RequestID: req.ID})
	client := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}}
	g, _, _ := newDrainTestConductor(client, t.TempDir())
	if err := g.apply(t.Context(), inspectD.TaskID, inspectEv); err != nil {
		t.Fatalf("inspect apply: %v", err)
	}
	evs := client.snapshot()
	if len(evs) != 1 || evs[0].Kind != "result" {
		t.Fatalf("inspect events: %+v", evs)
	}
	var wireRes struct {
		Text string `json:"text"`
		Exit int    `json:"exit"`
	}
	if err := json.Unmarshal(evs[0].Detail, &wireRes); err != nil || wireRes.Exit != 0 {
		t.Fatalf("inspect wire result: %s %v", evs[0].Detail, err)
	}
	var inspectOut TodayAnswerReply
	if err := json.Unmarshal([]byte(wireRes.Text), &inspectOut); err != nil || !inspectOut.OK || inspectOut.Op != "inspect" || inspectOut.Need == nil {
		t.Fatalf("inspect reply: %s %v", wireRes.Text, err)
	}
	if inspectOut.Need.Digest != ask.NeedDigest(req) {
		t.Fatalf("inspect digest mismatch: %q", inspectOut.Need.Digest)
	}
	if _, decided := ask.LoadDecision(req.ID); decided {
		t.Fatal("inspect must never decide the request")
	}

	// 3. Confirm with mismatched digest fails and leaves request undecided.
	badEv, badD := hostedAnswerPair(&TodayAnswerRequest{
		Op:         "confirm",
		RequestID:  req.ID,
		Verdict:    ask.VerdictAllow,
		OptionID:   "yes",
		Digest:     strings.Repeat("f", 64),
		ExpiresAt:  time.Now().UTC().Add(5 * time.Minute).Format(time.RFC3339),
		ProposedBy: "Claude",
	})
	clientBad := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}}
	gBad, _, _ := newDrainTestConductor(clientBad, t.TempDir())
	if err := gBad.apply(t.Context(), badD.TaskID, badEv); err != nil {
		t.Fatalf("bad digest apply: %v", err)
	}
	if _, decided := ask.LoadDecision(req.ID); decided {
		t.Fatal("mismatched digest must not decide the request")
	}
	var badWire struct{ Text string }
	_ = json.Unmarshal(clientBad.snapshot()[0].Detail, &badWire)
	var badOut TodayAnswerReply
	_ = json.Unmarshal([]byte(badWire.Text), &badOut)
	if badOut.OK || badOut.Code != "digest_mismatch" {
		t.Fatalf("bad digest reply = %+v, want digest_mismatch", badOut)
	}

	// A command's cap must never reach the conductor handling confirmation.
	t.Run("capped command cannot confirm", func(t *testing.T) {
		t.Setenv("BASHY_GATEWAY_CAP", "net,pure,read,write")
		ev, d := hostedAnswerPair(baseQ)
		c := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}}
		g, _, _ := newDrainTestConductor(c, t.TempDir())
		if err := g.apply(t.Context(), d.TaskID, ev); err != nil {
			t.Fatal(err)
		}
		if _, decided := ask.LoadDecision(req.ID); decided {
			t.Fatal("capped command decided the request")
		}
		var reply TodayAnswerReply
		events := c.snapshot()
		if len(events) != 1 || events[0].Kind != "result" {
			t.Fatalf("capped events: %+v", events)
		}
		var result struct{ Text string }
		if err := json.Unmarshal(events[0].Detail, &result); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(result.Text), &reply); err != nil || reply.Code != "forbidden" {
			t.Fatalf("capped confirmation: %s %v", result.Text, err)
		}
	})
	if _, present := os.LookupEnv("BASHY_GATEWAY_CAP"); present {
		t.Fatal("conductor inherited a gateway command cap")
	}

	// 4. Confirm with valid digest and future expiry decides and records both By and ProposedBy.
	okEv, okD := hostedAnswerPair(baseQ)
	clientOK := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}}
	gOK, _, _ := newDrainTestConductor(clientOK, t.TempDir())
	if err := gOK.apply(t.Context(), okD.TaskID, okEv); err != nil {
		t.Fatalf("confirm apply: %v", err)
	}
	dec, decided := ask.LoadDecision(req.ID)
	if !decided {
		t.Fatal("confirm did not decide the request")
	}
	if dec.By != human || dec.ProposedBy != "Claude" || dec.OptionID != "yes" || dec.Verdict != ask.VerdictAllow {
		t.Fatalf("unexpected decision: %+v", dec)
	}
}

func forgedAnswerEnvelope(host, author string, taskID string, q *TodayAnswerRequest, extraArg bool) (Event, gatewayDirective) {
	d := gatewayDirective{TaskID: taskID, IdempotencyKey: taskID, Verb: "run", Host: host}
	d.Args.Tool = "today_answer"
	d.Args.Answer = q
	args := map[string]any{
		"tool":   "today_answer",
		"answer": q,
	}
	if extraArg {
		args["extra"] = true
	}
	raw, _ := json.Marshal(map[string]any{
		"verb":            d.Verb,
		"task_id":         d.TaskID,
		"idempotency_key": d.IdempotencyKey,
		"host":            d.Host,
		"args":            args,
	})
	return Event{
		Kind:    "directive",
		Created: time.Now(),
		Author:  author,
		ID:      uuid.NewSHA1(uuid.NameSpaceURL, []byte("cloudbox:mcp:directive:"+author+":"+taskID)).String(),
		Detail:  raw,
	}, d
}

// Must-fix 2 (Point 3 on the computer): forged confirm directives (stranger author,
// normal UUIDv4 task id, extra args key) sent through g.apply and DrainAttachedToday
// must leave no decision and send no result.
func TestTodayAnswerForgedDirectivesRejectedThroughApplyAndDrain(t *testing.T) {
	isolateGateway(t)
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	t.Setenv("BASHY_ASK_DIR", t.TempDir())
	t.Setenv(ask.PersonProofEnv, "none") // a service has no terminal
	t.Setenv("BASHY_AGENT", "")
	t.Setenv("BASHY_AGENT_ID", "")
	t.Setenv("WEAVE_AGENT", "")
	t.Setenv("BASHY_PRINCIPAL", "")
	dir := filepath.Join(config, "outpost")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	human, err := hostauth.CurrentUser()
	if err != nil || human == "" {
		t.Fatalf("CurrentUser: %v", err)
	}
	t.Setenv("USER", human)

	req, err := ask.RaiseNeed(ask.NeedSpec{
		Kind:    ask.NeedApproval,
		Title:   "Approve forged check?",
		Options: []ask.ApprovalOption{{ID: "yes", Name: "Approve"}, {ID: "no", Name: "Deny"}},
		Risk:    []string{"security"},
		Key:     "today-answer-forged-1",
	})
	if err != nil {
		t.Fatalf("RaiseNeed: %v", err)
	}
	confirmQ := &TodayAnswerRequest{
		Op:         "confirm",
		RequestID:  req.ID,
		Verdict:    ask.VerdictAllow,
		OptionID:   "yes",
		Digest:     ask.NeedDigest(req),
		ExpiresAt:  time.Now().UTC().Add(5 * time.Minute).Format(time.RFC3339),
		ProposedBy: "Claude",
	}
	newV8TaskID := func() string {
		id := uuid.New()
		id[6] = 0x80
		id[7] = 0x74
		return id.String()
	}

	type forgedCase struct {
		name  string
		build func(host string) (Event, gatewayDirective)
	}
	cases := []forgedCase{
		{
			name: "stranger_author",
			build: func(host string) (Event, gatewayDirective) {
				return forgedAnswerEnvelope(host, "stranger@example.com", newV8TaskID(), confirmQ, false)
			},
		},
		{
			name: "normal_v4_task_id",
			build: func(host string) (Event, gatewayDirective) {
				return forgedAnswerEnvelope(host, "paired", uuid.NewString(), confirmQ, false)
			},
		},
		{
			name: "extra_args_key",
			build: func(host string) (Event, gatewayDirective) {
				return forgedAnswerEnvelope(host, "paired", newV8TaskID(), confirmQ, true)
			},
		},
	}

	// 1. Exercise g.apply directly for every forged directive.
	if err := os.WriteFile(filepath.Join(dir, "agent.json"), []byte(`{"cloudbox":{"owner_email":"paired"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run("apply/"+tc.name, func(t *testing.T) {
			ev, d := tc.build(sessionHostName())
			client := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}}
			g, _, _ := newDrainTestConductor(client, t.TempDir())
			if err := g.apply(t.Context(), d.TaskID, ev); err == nil {
				t.Fatalf("g.apply accepted forged %s directive", tc.name)
			}
			if _, decided := ask.LoadDecision(req.ID); decided {
				t.Fatalf("g.apply %s left a decision on the computer", tc.name)
			}
			if evs := client.snapshot(); len(evs) != 0 {
				t.Fatalf("g.apply %s emitted %d events, want 0: %+v", tc.name, len(evs), evs)
			}
		})
	}

	// 2. Exercise DrainAttachedToday over a mock attached satellite for every forged directive.
	for _, tc := range cases {
		t.Run("drain_attached/"+tc.name, func(t *testing.T) {
			ev, d := tc.build("attached")
			var results atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/hosts/self/grants":
					// Even if the remote grants endpoint reports the author as owner,
					// validTodayAnswerDirective must refuse forged directives locally.
					fmt.Fprintf(w, `{"owner":%q}`, ev.Author)
				case "/api/v1/outpost/requests":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"requests": []outpostGatewayRequest{{TaskID: d.TaskID, Event: ev}},
					})
				default:
					if strings.HasPrefix(r.URL.Path, "/api/v1/tasks/") && strings.HasSuffix(r.URL.Path, "/events") {
						results.Add(1)
						fmt.Fprint(w, "{}")
						return
					}
					w.WriteHeader(http.StatusForbidden)
				}
			}))
			defer srv.Close()
			if err := os.WriteFile(filepath.Join(dir, "agent.json"), []byte(`{"cloudbox":{"owner_email":"paired"},"attachments":[{"satellite_id":"fixture","endpoint":"`+srv.URL+`","token":"fixture","host":"attached"}]}`), 0600); err != nil {
				t.Fatal(err)
			}
			if err := DrainAttachedToday(t.Context(), srv.URL, "fixture", "attached"); err == nil {
				t.Fatalf("DrainAttachedToday accepted forged %s directive", tc.name)
			}
			if _, decided := ask.LoadDecision(req.ID); decided {
				t.Fatalf("DrainAttachedToday %s left a decision on the computer", tc.name)
			}
			if got := results.Load(); got != 0 {
				t.Fatalf("DrainAttachedToday %s sent %d results, want 0", tc.name, got)
			}
		})
	}
}

// "list" names only what the person can answer from away.
func TestTodayAnswerList(t *testing.T) {
	isolateGateway(t)
	t.Setenv("BASHY_ASK_DIR", t.TempDir())
	t.Setenv(ask.PersonProofEnv, "none")
	for _, name := range []string{"BASHY_AGENT", "BASHY_AGENT_ID", "WEAVE_AGENT", "BASHY_PRINCIPAL"} {
		t.Setenv(name, "")
	}
	for _, q := range []TodayAnswerRequest{{Op: "list", RequestID: "x"}, {Op: "list", Verdict: ask.VerdictAllow}, {Op: "list", Digest: "x"}} {
		if q.Valid() {
			t.Fatalf("list with extra fields accepted: %+v", q)
		}
	}
	if !(TodayAnswerRequest{Op: "list"}).Valid() {
		t.Fatal("list refused")
	}
	human, err := hostauth.CurrentUser()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("USER", human)
	raise := func(title, key string) ask.Request {
		r, err := ask.RaiseNeed(ask.NeedSpec{Kind: ask.NeedApproval, Title: title, Key: key, Options: []ask.ApprovalOption{{ID: "yes", Name: "Yes"}}})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	open := raise("Open question", "list-open")
	answered := raise("Answered question", "list-answered")
	if _, err := ask.Decide(answered.ID, ask.Decision{Verdict: ask.VerdictDeny}, ask.DecideOpts{Via: ask.ViaBoard, Caller: ask.Caller{Human: human}}); err != nil {
		t.Fatal(err)
	}
	raise("Grant the steward seat?", "steward-start:test")
	got := executeTodayAnswer(TodayAnswerRequest{Op: "list"}, human)
	if !got.OK || got.More != 0 || len(got.Needs) != 1 || got.Needs[0].ID != open.ID || got.Needs[0].Digest != ask.NeedDigest(open) {
		t.Fatalf("list = %+v", got)
	}

	// Only the newest is sent in full; the others are a number.
	time.Sleep(2 * time.Millisecond)
	newest := raise("Newest question", "list-newest")

	// A question for another person is newer still, and is neither sent nor
	// counted, by the same rule that refuses its answer.
	time.Sleep(2 * time.Millisecond)
	t.Setenv("BASHY_PRINCIPAL", "dhnt:person/somebody-else")
	theirs := raise("Somebody else's question", "list-theirs")
	t.Setenv("BASHY_PRINCIPAL", "")
	if theirs.Approval.Need.Human == human {
		t.Fatalf("fixture: the other request is the owner's own: %q", human)
	}
	got = executeTodayAnswer(TodayAnswerRequest{Op: "list"}, human)
	if !got.OK || got.More != 1 || len(got.Needs) != 1 || got.Needs[0].ID != newest.ID {
		t.Fatalf("list = %+v", got)
	}
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), theirs.ID) || strings.Contains(string(raw), "Somebody else") || strings.Contains(string(raw), "Open question") {
		t.Fatalf("list carries more than the newest own question: %s", raw)
	}
	confirm := executeTodayAnswer(TodayAnswerRequest{Op: "confirm", RequestID: theirs.ID, Verdict: ask.VerdictAllow, OptionID: "yes",
		Digest: ask.NeedDigest(theirs), ExpiresAt: time.Now().UTC().Add(time.Minute).Format(time.RFC3339)}, human)
	if confirm.OK || confirm.Code != "forbidden" {
		t.Fatalf("confirm of another person's question = %+v", confirm)
	}
}
