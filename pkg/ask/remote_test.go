package ask

import (
	"errors"
	"strings"
	"testing"
)

var testRemotePolicy = RemotePolicy{Approvers: []string{"qiangli"}}

func remoteDirective(r Request, mutate ...func(*RemoteDirective)) RemoteDirective {
	d := RemoteDirective{
		ID: "dir-1", Approval: r.ID, Host: "hostA", Token: r.Approval.Token,
		Verdict: VerdictAllow, By: "person:qiangli@hostB", TraceID: "trace-1",
	}
	for _, m := range mutate {
		m(&d)
	}
	return d
}

// A directive from an allowed person carrying the exact token settles the
// approval once, through Decide, and a resume on the owner host redeems it
// exactly as a local allow.
func TestApplyRemoteSettlesOnceWithTheSameToken(t *testing.T) {
	isolateApprovals(t)
	argv := []string{"make", "deploy"}
	r, err := Raise(ApprovalSpec{Source: SourceConfirm, Session: "card-a", Argv: argv})
	if err != nil {
		t.Fatal(err)
	}
	rc, err := ApplyRemote(remoteDirective(r), testRemotePolicy)
	if err != nil || !rc.Applied() || rc.Decision == nil || rc.Decision.Via != ViaRemote || rc.Token != r.Approval.Token || rc.TraceID != "trace-1" {
		t.Fatalf("apply: rc=%+v err=%v", rc, err)
	}
	if !strings.Contains(rc.Decision.By, "person:qiangli@hostB") {
		t.Fatalf("decision must name the remote approver, got %q", rc.Decision.By)
	}
	d, ok := Resolve(SourceConfirm, r.Approval.Token, "card-a", argv)
	if !ok || !d.Allowed() {
		t.Fatalf("the owner's resume must redeem the remote allow: %+v %v", d, ok)
	}
	var remote bool
	for _, e := range approvalEvents(t) {
		if e.Topic == "remote" && strings.Contains(e.Body, "dir-1") && strings.Contains(e.Body, "trace-1") {
			remote = true
		}
	}
	if !remote {
		t.Fatal("an applied remote directive must leave a room event carrying its id and trace")
	}

	// Replay: the same directive (or any other) cannot settle it again.
	rc, err = ApplyRemote(remoteDirective(r), testRemotePolicy)
	if !errors.Is(err, ErrRemoteRejected) || rc.Applied() || !strings.Contains(rc.Reason, "already been decided") {
		t.Fatalf("replay must be rejected: rc=%+v err=%v", rc, err)
	}
	rc, err = ApplyRemote(remoteDirective(r, func(d *RemoteDirective) { d.ID = "dir-2"; d.Verdict = VerdictDeny }), testRemotePolicy)
	if err == nil || rc.Applied() {
		t.Fatalf("a second directive must not overturn the first: rc=%+v", rc)
	}
	if got, _ := LoadDecision(r.ID); got.Verdict != VerdictAllow {
		t.Fatalf("decision changed under replay: %+v", got)
	}
}

func TestApplyRemoteFailsClosed(t *testing.T) {
	isolateApprovals(t)
	r, err := Raise(ApprovalSpec{Source: SourceConfirm, Argv: []string{"rm", "x"}})
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(*RemoteDirective){
		"token mismatch":  func(d *RemoteDirective) { d.Token = "00000000" },
		"no token":        func(d *RemoteDirective) { d.Token = "" },
		"prefix id":       func(d *RemoteDirective) { d.Approval = r.ID[:8] },
		"traversal id":    func(d *RemoteDirective) { d.Approval = "../../etc" },
		"unknown id":      func(d *RemoteDirective) { d.Approval = strings.Repeat("0", 32) },
		"agent approver":  func(d *RemoteDirective) { d.By = "plinth@hostB" },
		"other person":    func(d *RemoteDirective) { d.By = "person:mallory@hostB" },
		"hostless seat":   func(d *RemoteDirective) { d.By = "person:qiangli" },
		"bad verdict":     func(d *RemoteDirective) { d.Verdict = "maybe" },
		"no directive id": func(d *RemoteDirective) { d.ID = "" },
	}
	for name, m := range cases {
		rc, err := ApplyRemote(remoteDirective(r, m), testRemotePolicy)
		if !errors.Is(err, ErrRemoteRejected) || rc.Applied() || rc.Status != RemoteRejected || rc.Reason == "" {
			t.Errorf("%s: want a rejected receipt, got rc=%+v err=%v", name, rc, err)
		}
	}
	if _, err := ApplyRemote(remoteDirective(r), RemotePolicy{}); err == nil {
		t.Error("an empty policy must admit nobody")
	}
	if _, ok := LoadDecision(r.ID); ok {
		t.Fatal("a rejected directive must not decide the approval")
	}
	// A full seat in the policy admits that seat only.
	seat := RemotePolicy{Approvers: []string{"person:qiangli@hostB"}}
	if _, err := ApplyRemote(remoteDirective(r, func(d *RemoteDirective) { d.By = "person:qiangli@hostC" }), seat); err == nil {
		t.Error("a seat policy must not admit the same name on another host")
	}
	if rc, err := ApplyRemote(remoteDirective(r, func(d *RemoteDirective) { d.Verdict = VerdictDeny }), seat); err != nil || rc.Decision.Verdict != VerdictDeny {
		t.Fatalf("seat policy deny: rc=%+v err=%v", rc, err)
	}
}

// A remote person's verdict on a needs request is the person's decision even
// when the process applying it was launched by an agent (BASHY_INSTANCE set):
// the local identity says who ran the hub, not who answered. Sprint 791 K2
// regression: the chain route attributed it to the local agent and refused.
func TestApplyRemoteNeedFromAgentLaunchedProcess(t *testing.T) {
	isolateNeeds(t)
	t.Setenv("BASHY_PRINCIPAL", "qiangli")
	r, err := RaiseNeed(NeedSpec{Kind: "approval", Title: "Connect the calendar?"})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASHY_INSTANCE", "11111111-1111-4111-8111-111111111111")
	rc, err := ApplyRemote(remoteDirective(r), testRemotePolicy)
	if err != nil || !rc.Applied() || rc.Decision == nil || !rc.Decision.Allowed() {
		t.Fatalf("remote allow from an agent-launched process: rc=%+v err=%v", rc, err)
	}
}

// The negative half of the test above: deciding as the need's person is only
// for a directive the remote policy admitted. A directive from someone the
// policy does not admit is refused and records nothing, also when the applying
// process was launched by an agent and holds a delegation.
func TestApplyRemoteNeedRefusesUnadmittedFromAgentLaunchedProcess(t *testing.T) {
	isolateNeeds(t)
	t.Setenv("BASHY_PRINCIPAL", "qiangli")
	if _, err := SetDelegation(Delegation{To: "steward-agent", AllowRisk: []string{"deploy"}}); err != nil {
		t.Fatal(err)
	}
	r, err := RaiseNeed(NeedSpec{Kind: "approval", Title: "Deploy?", Risk: []string{"deploy"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASHY_INSTANCE", "11111111-1111-4111-8111-111111111111")
	t.Setenv("BASHY_AGENT", "steward-agent")
	for _, by := range []string{"person:mallory@hostB", "mallory", "steward-agent", ""} {
		rc, err := ApplyRemote(remoteDirective(r, func(d *RemoteDirective) { d.By = by }), testRemotePolicy)
		if err == nil || rc.Applied() {
			t.Fatalf("unadmitted approver %q must be refused: rc=%+v", by, rc)
		}
	}
	if _, decided := LoadDecision(r.ID); decided {
		t.Fatal("a refused directive must record no decision")
	}
}

// A remote verdict on a needs request comes from that request's own person:
// a different person the policy admits is refused and records nothing, and an
// accepted verdict keeps the remote seat as By (Sprint 791 K7 finding 1.1).
func TestApplyRemoteNeedOnlyFromItsOwnPerson(t *testing.T) {
	isolateNeeds(t)
	t.Setenv("BASHY_PRINCIPAL", "alice")
	r, err := RaiseNeed(NeedSpec{Kind: "approval", Title: "Ship it?"})
	if err != nil {
		t.Fatal(err)
	}
	pol := RemotePolicy{Approvers: []string{"bob", "alice"}}
	rc, err := ApplyRemote(remoteDirective(r, func(d *RemoteDirective) { d.By = "person:bob@host-b" }), pol)
	if err == nil || rc.Applied() {
		t.Fatalf("bob settled alice's request: rc=%+v", rc)
	}
	if _, decided := LoadDecision(r.ID); decided {
		t.Fatal("a refused remote verdict was recorded")
	}
	rc, err = ApplyRemote(remoteDirective(r, func(d *RemoteDirective) { d.By = "person:alice@host-b"; d.ID = "dir-2" }), pol)
	if err != nil || !rc.Applied() || !strings.Contains(rc.Decision.By, "person:alice@host-b") {
		t.Fatalf("alice's own remote verdict: rc=%+v err=%v", rc, err)
	}
}

// A person known by email answers from elsewhere only as that whole email. The
// local part alone, another domain, or a seat whose proven account is someone
// else is refused and records nothing; a plain name keeps its rule. Allow and
// deny are checked alike.
func TestApplyRemoteNeedPersonByEmail(t *testing.T) {
	const email = "operator@example.test"
	cases := []struct {
		name, human, by, urn string
		want                 bool
	}{
		{"email", email, "person:" + email, "", true},
		{"email in other case", email, "person:Operator@Example.test", "", true},
		{"email with its proven account", email, "person:" + email, email, true},
		{"email seat of another account", email, "person:" + email, "bob@example.test", false},
		{"same local part, other domain", email, "person:operator@other.test", "", false},
		{"local part at a host", email, "person:operator@host-b", email, false},
		{"longer domain", email, "person:operator@example.test.evil", "", false},
		{"second at sign", email, "person:operator@example.test@host-b", "", false},
		{"path prefix", email, "person:evil/" + email, "", false},
		{"domain prefix", email, `person:evil\` + email, "", false},
		{"bare local part", email, "person:operator", "", false},
		{"no person prefix", email, email, "", false},
		{"other person", email, "person:mallory@example.test", "", false},
		{"plain name at a host", "operator", "person:operator@host-b", "", true},
		{"plain name with an account", "operator", "person:operator@host-b", email, true},
		{"plain name, other person", "operator", "person:mallory@host-b", "", false},
	}
	for _, tc := range cases {
		for _, verdict := range []string{VerdictAllow, VerdictDeny} {
			t.Run(tc.name+"/"+verdict, func(t *testing.T) {
				isolateNeeds(t)
				t.Setenv("BASHY_PRINCIPAL", "")
				t.Setenv("USER", tc.human)
				t.Setenv("LOGNAME", tc.human)
				r, err := RaiseNeed(NeedSpec{Kind: "approval", Title: "Add the app?"})
				if err != nil {
					t.Fatal(err)
				}
				if r.Approval.Need.Human != tc.human {
					t.Fatalf("setup: the request is for %q, want %q", r.Approval.Need.Human, tc.human)
				}
				rc, err := ApplyRemote(remoteDirective(r, func(d *RemoteDirective) {
					d.By, d.ByURN, d.Verdict = tc.by, tc.urn, verdict
				}), RemotePolicy{Approvers: []string{tc.by}})
				got, decided := LoadDecision(r.ID)
				if !tc.want {
					if !errors.Is(err, ErrRemoteRejected) || rc.Applied() || decided {
						t.Fatalf("must be refused and record nothing: rc=%+v err=%v decided=%v", rc, err, decided)
					}
					return
				}
				if err != nil || !rc.Applied() || !decided || got.Verdict != verdict || got.Via != ViaRemote ||
					got.OnBehalfOf != "" || !strings.Contains(got.By, tc.by) {
					t.Fatalf("own verdict: rc=%+v err=%v decision=%+v", rc, err, got)
				}
			})
		}
	}
}
