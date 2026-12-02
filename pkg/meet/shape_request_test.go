package meet

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

const (
	shapeOwner    = "owner@example.test"
	shapeMember   = "member@example.test"
	shapeOutsider = "outsider@example.test"
)

// shapeTestRoom is a shape room owned by shapeOwner with shapeMember seated,
// in an isolated store and claim ledger, with a fleet of one agent.
func shapeTestRoom(t *testing.T) *State {
	t.Helper()
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_COORD_DIR", t.TempDir())
	prevFleet, prevTTL, prevWindow := shapeFleetAgents, ShapeLeaseTTL, ShapeClaimWindow
	shapeFleetAgents = func() []string { return []string{"worker"} }
	t.Cleanup(func() {
		shapeFleetAgents, ShapeLeaseTTL, ShapeClaimWindow = prevFleet, prevTTL, prevWindow
		RegisterShapeClaimKind()
	})
	st, err := ShapeRoom("notepad", shapeOwner, shapeMember)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func shapeTimes(t *testing.T, ttl, window time.Duration) {
	t.Helper()
	ShapeLeaseTTL, ShapeClaimWindow = ttl, window
	RegisterShapeClaimKind()
}

// seen makes a member's client known to the host the way a real one becomes
// known: by calling the room through the gateway.
func shapeSeenBy(t *testing.T, st *State, member string, clients ...string) {
	t.Helper()
	for _, c := range clients {
		if _, err := GatewayRoom(member, c, "id-"+c, "room_brief", st.ID, "", 0); err != nil {
			t.Fatalf("%s room_brief as %s: %v", member, c, err)
		}
	}
}

func shapeCall(t *testing.T, st *State, member, client string, in ShapeHandoff) (*ShapeRequest, error) {
	t.Helper()
	raw, err := GatewayShape(member, client, "id-"+client, st.ID, in)
	if err != nil {
		return nil, err
	}
	var r ShapeRequest
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	return &r, nil
}

func mustShape(t *testing.T, st *State, member, client string, in ShapeHandoff) *ShapeRequest {
	t.Helper()
	r, err := shapeCall(t, st, member, client, in)
	if err != nil {
		t.Fatalf("%s/%s %s: %v", member, client, in.Action, err)
	}
	return r
}

func refused(t *testing.T, err error, want string) {
	t.Helper()
	if !errors.Is(err, ErrShapeRefused) || !strings.Contains(err.Error(), want) {
		t.Fatalf("want a refusal containing %q, got %v", want, err)
	}
}

func shapeTranscript(t *testing.T, st *State) string {
	t.Helper()
	events, err := readRoomTranscript(st.ID)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, e := range events {
		b.WriteString(e.Speaker + " -> " + e.To + ": " + e.Text + "\n")
	}
	return b.String()
}

// The person's own assistant: it is offered because the gateway attributed
// calls to it, it pulls the request through room_brief, claims, posts a
// candidate by reference, and only the person who asked approves.
func TestShapeHandoffToOwnAssistant(t *testing.T) {
	st := shapeTestRoom(t)
	shapeSeenBy(t, st, shapeMember, "dots", "web")

	raw, err := GatewayRoom(shapeMember, "web", "id-web", "room_brief", st.ID, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	var brief struct {
		ForYou  []ShapeRequest `json:"for_you"`
		Yours   []ShapeRequest `json:"yours"`
		Choices []ShapeChoice  `json:"choices"`
	}
	if err := json.Unmarshal(raw, &brief); err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, c := range brief.Choices {
		ids[c.ID] = c.Address
	}
	if ids["assistant:dots"] != "@"+shapeMember+".dots" || ids["assistant:*"] != "@"+shapeMember || ids["fleet:worker"] != "" {
		t.Fatalf("a member's choices are their own clients, never the owner's fleet: %v", ids)
	}

	req := mustShape(t, st, shapeMember, "web", ShapeHandoff{Action: "request", To: "assistant:dots", URL: "https://app.example.test/notes", Title: "Notes", Note: "make the title bigger"})
	if req.State != ShapeOpen || req.From != shapeMember || req.To.Client != "dots" {
		t.Fatalf("request: %+v", req)
	}
	// Another of the member's clients is not the addressee; neither is the
	// owner; an outsider is not in the room at all.
	_, err = shapeCall(t, st, shapeMember, "web", ShapeHandoff{Action: "claim", ID: req.ID})
	refused(t, err, "no such shape request")
	_, err = shapeCall(t, st, shapeOwner, "dots", ShapeHandoff{Action: "claim", ID: req.ID})
	refused(t, err, "no such shape request")
	_, err = shapeCall(t, st, shapeOutsider, "dots", ShapeHandoff{Action: "claim", ID: req.ID})
	refused(t, err, "not a member")

	dots, err := ShapeRequestsFor(st.ID, ShapeParty{Member: shapeMember, Client: "dots"})
	if err != nil || len(dots.ForYou) != 1 || dots.ForYou[0].ID != req.ID || dots.ForYou[0].Note != "make the title bigger" {
		t.Fatalf("the addressed client pulls the request: %+v, %v", dots, err)
	}
	// A candidate before a claim is refused.
	_, err = shapeCall(t, st, shapeMember, "dots", ShapeHandoff{Action: "candidate", ID: req.ID, Candidate: "c1"})
	refused(t, err, "claim it before")

	claimed := mustShape(t, st, shapeMember, "dots", ShapeHandoff{Action: "claim", ID: req.ID})
	if claimed.State != ShapeClaimed || claimed.Claimant.Client != "dots" || claimed.Epoch == 0 || claimed.LeaseUntil == nil {
		t.Fatalf("claim: %+v", claimed)
	}
	// Approval before a candidate is refused.
	_, err = shapeCall(t, st, shapeMember, "web", ShapeHandoff{Action: "approve", ID: req.ID})
	refused(t, err, "no candidate")

	cand := mustShape(t, st, shapeMember, "dots", ShapeHandoff{Action: "candidate", ID: req.ID, Candidate: "c1", Summary: "title set to 2rem"})
	if cand.State != ShapeCandidate || cand.Candidate != "c1" {
		t.Fatalf("candidate: %+v", cand)
	}
	// The person sees it waiting; nobody else may decide.
	mine, err := ShapeRequestsFor(st.ID, ShapeParty{Member: shapeMember, Client: "web"})
	if err != nil || len(mine.Yours) != 1 || mine.Yours[0].State != ShapeCandidate {
		t.Fatalf("the requester's brief: %+v, %v", mine, err)
	}
	_, err = shapeCall(t, st, shapeOwner, "web", ShapeHandoff{Action: "approve", ID: req.ID})
	refused(t, err, "who asked")

	done := mustShape(t, st, shapeMember, "web", ShapeHandoff{Action: "approve", ID: req.ID})
	if done.State != ShapeApproved || done.DecidedAt == nil {
		t.Fatalf("approve: %+v", done)
	}
	_, err = shapeCall(t, st, shapeMember, "dots", ShapeHandoff{Action: "claim", ID: req.ID})
	refused(t, err, "approved")

	text := shapeTranscript(t, st)
	for _, want := range []string{"@" + shapeMember + ".dots please shape this page", "claimed by @" + shapeMember + ".dots", `candidate "c1"`, shapeMember + " approved"} {
		if !strings.Contains(text, want) {
			t.Fatalf("the room does not show %q:\n%s", want, text)
		}
	}
}

// A second claimer is refused while the lease is live. The holder's calls
// renew it; when they stop, the claim lapses back to open, the next claimer
// takes it, and the first holder's late candidate is refused.
func TestShapeClaimLeaseRefusesRenewsAndLapses(t *testing.T) {
	st := shapeTestRoom(t)
	shapeTimes(t, 400*time.Millisecond, time.Minute)
	shapeSeenBy(t, st, shapeMember, "dots", "muse")
	req := mustShape(t, st, shapeMember, "dots", ShapeHandoff{Action: "request", To: "@" + shapeMember})

	first := mustShape(t, st, shapeMember, "dots", ShapeHandoff{Action: "claim", ID: req.ID})
	_, err := shapeCall(t, st, shapeMember, "muse", ShapeHandoff{Action: "claim", ID: req.ID})
	refused(t, err, "already claimed by @"+shapeMember+".dots")

	// Polling room_brief is the heartbeat: the lease outlives its TTL.
	for i := 0; i < 4; i++ {
		time.Sleep(150 * time.Millisecond)
		shapeSeenBy(t, st, shapeMember, "dots")
	}
	renewed := mustShape(t, st, shapeMember, "dots", ShapeHandoff{Action: "claim", ID: req.ID})
	if renewed.State != ShapeClaimed || renewed.Epoch != first.Epoch || !renewed.LeaseUntil.After(*first.LeaseUntil) {
		t.Fatalf("a holder's calls renew its own lease: first %+v, renewed %+v", first, renewed)
	}
	_, err = shapeCall(t, st, shapeMember, "muse", ShapeHandoff{Action: "claim", ID: req.ID})
	refused(t, err, "already claimed")

	time.Sleep(600 * time.Millisecond)
	second := mustShape(t, st, shapeMember, "muse", ShapeHandoff{Action: "claim", ID: req.ID})
	if second.State != ShapeClaimed || second.Claimant.Client != "muse" || second.Epoch == first.Epoch {
		t.Fatalf("a lapsed claim is open to the next claimer under a new epoch: %+v", second)
	}
	_, err = shapeCall(t, st, shapeMember, "dots", ShapeHandoff{Action: "candidate", ID: req.ID, Candidate: "late"})
	refused(t, err, "claim it before")
	if text := shapeTranscript(t, st); !strings.Contains(text, "lapsed; the request is open again") {
		t.Fatalf("the lapse is not in the room:\n%s", text)
	}
}

// Nobody claims: the request expires, the record says so, the room tells the
// person, and a late claim is refused.
func TestShapeRequestUnclaimedExpiresVisibly(t *testing.T) {
	st := shapeTestRoom(t)
	shapeTimes(t, time.Minute, 150*time.Millisecond)
	shapeSeenBy(t, st, shapeMember, "dots")
	req := mustShape(t, st, shapeMember, "dots", ShapeHandoff{Action: "request", To: "assistant:dots"})
	time.Sleep(250 * time.Millisecond)

	got := mustShape(t, st, shapeMember, "dots", ShapeHandoff{Action: "show", ID: req.ID})
	if got.State != ShapeExpired || got.ExpiredAt == nil {
		t.Fatalf("show after the window: %+v", got)
	}
	_, err := shapeCall(t, st, shapeMember, "dots", ShapeHandoff{Action: "claim", ID: req.ID})
	refused(t, err, "expired")
	brief, err := ShapeRequestsFor(st.ID, ShapeParty{Member: shapeMember, Client: "dots"})
	if err != nil || len(brief.ForYou) != 0 || len(brief.Yours) != 1 || brief.Yours[0].State != ShapeExpired {
		t.Fatalf("brief after expiry: %+v, %v", brief, err)
	}
	text := shapeTranscript(t, st)
	if strings.Count(text, "expired: @"+shapeMember+".dots did not claim it in time") != 1 {
		t.Fatalf("the expiry is told to the person exactly once:\n%s", text)
	}
	if !strings.Contains(text, "shape -> "+shapeMember+": ") {
		t.Fatalf("the expiry is addressed to the requester:\n%s", text)
	}
}

// An agent of the person's own fleet, and an agent the owner published, take
// the same path as an assistant: request, claim under a lease, candidate,
// the requester's decision.
func TestShapeHandoffToFleetAndOwnerAgents(t *testing.T) {
	st := shapeTestRoom(t)
	shapeSeenBy(t, st, shapeOwner, "duet")
	shapeSeenBy(t, st, shapeMember, "dots")

	// The owner's picker offers the host's fleet.
	own, err := ShapeChoices(st.ID, shapeOwner)
	if err != nil {
		t.Fatal(err)
	}
	var fleetChoice bool
	for _, c := range own {
		fleetChoice = fleetChoice || (c.ID == "fleet:worker" && c.Group == ShapeGroupFleet && c.Address == "@worker")
	}
	if !fleetChoice {
		t.Fatalf("owner choices: %+v", own)
	}
	worker := ShapeParty{Agent: "worker"}
	req := mustShape(t, st, shapeOwner, "duet", ShapeHandoff{Action: "request", To: "fleet:worker", Note: "tidy the footer"})
	brief, err := ShapeRequestsFor(st.ID, worker)
	if err != nil || len(brief.ForYou) != 1 {
		t.Fatalf("the fleet agent pulls its request: %+v, %v", brief, err)
	}
	if _, err := ShapeRequestClaim(st.ID, req.ID, worker); err != nil {
		t.Fatal(err)
	}
	_, err = ShapeRequestClaim(st.ID, req.ID, ShapeParty{Agent: "other"})
	refused(t, err, "no such shape request")
	if _, err := ShapeRequestCandidate(st.ID, req.ID, worker, "c2", "footer tidied"); err != nil {
		t.Fatal(err)
	}
	if r := mustShape(t, st, shapeOwner, "duet", ShapeHandoff{Action: "deny", ID: req.ID}); r.State != ShapeDenied {
		t.Fatalf("deny: %+v", r)
	}

	// A member is offered the owner's agents only once the owner publishes.
	_, err = shapeCall(t, st, shapeMember, "dots", ShapeHandoff{Action: "request", To: "@worker"})
	refused(t, err, "not one of your agents")
	for _, name := range []string{"@worker", "duet"} {
		if err := ShapePublish(name, true); err != nil {
			t.Fatal(err)
		}
	}
	offered, err := ShapeChoices(st.ID, shapeMember)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, c := range offered {
		got[c.ID] = c.Address
	}
	if got["owner:worker"] != "@worker" || got["owner:duet"] != "@"+shapeOwner+".duet" || got["fleet:worker"] != "" {
		t.Fatalf("member choices after publishing: %v", got)
	}

	// The owner's fleet agent, asked by a member.
	byAgent := mustShape(t, st, shapeMember, "dots", ShapeHandoff{Action: "request", To: "owner:worker"})
	if _, err := ShapeRequestClaim(st.ID, byAgent.ID, worker); err != nil {
		t.Fatal(err)
	}
	if _, err := ShapeRequestCandidate(st.ID, byAgent.ID, worker, "c3", ""); err != nil {
		t.Fatal(err)
	}
	// The owner's own assistant, asked by a member.
	byAssistant := mustShape(t, st, shapeMember, "dots", ShapeHandoff{Action: "request", To: "owner:duet"})
	mustShape(t, st, shapeOwner, "duet", ShapeHandoff{Action: "claim", ID: byAssistant.ID})
	mustShape(t, st, shapeOwner, "duet", ShapeHandoff{Action: "candidate", ID: byAssistant.ID, Candidate: "c4"})
	// The owner shaped it, the member who asked approves it.
	_, err = shapeCall(t, st, shapeOwner, "duet", ShapeHandoff{Action: "approve", ID: byAssistant.ID})
	refused(t, err, "who asked")
	for _, id := range []string{byAgent.ID, byAssistant.ID} {
		if r := mustShape(t, st, shapeMember, "dots", ShapeHandoff{Action: "approve", ID: id}); r.State != ShapeApproved {
			t.Fatalf("approve %s: %+v", id, r)
		}
	}
	if err := ShapePublish("duet", false); err != nil {
		t.Fatal(err)
	}
	_, err = shapeCall(t, st, shapeMember, "dots", ShapeHandoff{Action: "request", To: "owner:duet"})
	refused(t, err, "not one of your agents")
}

// The shape room of a page is found again, not opened twice, and a record
// file name cannot be steered outside the room.
func TestShapeRoomIsStableAndIDsAreConfined(t *testing.T) {
	st := shapeTestRoom(t)
	again, err := ShapeRoom("notepad", shapeOwner, shapeMember)
	if err != nil || again.ID != st.ID || len(again.Observers) != 1 {
		t.Fatalf("second open: %+v, %v", again, err)
	}
	other, err := ShapeRoom("page", shapeOwner, "")
	if err != nil || other.ID == st.ID {
		t.Fatalf("another page shares the room: %+v, %v", other, err)
	}
	dir, _ := shapeRequestsDir(st.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", "../state", "a/b", "x.json"} {
		if _, err := loadShapeRequest(dir, id); !errors.Is(err, ErrShapeRefused) {
			t.Fatalf("id %q: %v", id, err)
		}
	}
}
