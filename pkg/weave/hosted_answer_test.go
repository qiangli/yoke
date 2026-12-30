package weave

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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
