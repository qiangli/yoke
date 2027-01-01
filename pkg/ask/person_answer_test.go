package ask

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// TestPersonAnswerIsThePersonsOwn pins the record that says the person
// answered a needs request themselves: the answer path writes it on each
// checked way, a caller cannot supply it, and no answer given for the person
// carries it.
func TestPersonAnswerIsThePersonsOwn(t *testing.T) {
	isolateNeeds(t)
	ask := func(title string, more ...string) Request {
		t.Helper()
		r, err := Find(raise(t, append([]string{"--kind", "decision", "--title", title, "--option", "yes", "--option", "no"}, more...)...))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	decided := func(r Request) Decision {
		t.Helper()
		d, ok := LoadDecision(r.ID)
		if !ok {
			t.Fatalf("%s: no decision", r.Approval.Need.Title)
		}
		return d
	}
	terminal, page, remote, chat, other, forged := ask("terminal"), ask("page"), ask("remote"), ask("chat"), ask("other way"), ask("forged")
	seat, passed, replaced := ask("seat"), ask("timeout"), ask("replaced")
	if _, _, err := runApprove(t, "delegate", "--to", "deputy", "--kind", "decision"); err != nil {
		t.Fatal(err)
	}
	delegated, overridden := ask("delegated"), ask("overridden")
	seatAssistant(t, "assistant-1")
	human := terminal.Approval.Need.Human
	yes := Decision{Verdict: VerdictAllow, OptionID: "yes"}

	// The person, on each checked way.
	if _, _, err := runApprove(t, "allow", terminal.ID, "--option", "yes"); err != nil {
		t.Fatal(err)
	}
	t.Setenv(PersonProofEnv, "none")
	proposed := yes
	proposed.ProposedBy = "Duet"
	if _, err := Decide(page.ID, proposed, DecideOpts{Via: ViaBoard, Caller: Caller{Human: human}}); err != nil {
		t.Fatal(err)
	}
	if _, err := Decide(remote.ID, yes, DecideOpts{Via: ViaRemote, Caller: Caller{Human: human}}); err != nil {
		t.Fatal(err)
	}
	if _, err := Decide(chat.ID, yes, DecideOpts{Caller: Caller{Channel: "dm"}}); err != nil {
		t.Fatal(err)
	}
	for r, way := range map[*Request]string{&terminal: PersonWayTerminal, &page: PersonWayPage, &remote: PersonWayRemote, &chat: PersonWayChat} {
		d := decided(*r)
		if d.Person == nil || d.Person.Way != way || d.Person.Name != human || !PersonAnswered(*r, d) {
			t.Errorf("%s: person = %+v, want %s on %s", r.Approval.Need.Title, d.Person, human, way)
		}
	}
	if d := decided(page); d.ProposedBy != "Duet" {
		t.Errorf("the assistant that proposed is not kept beside the person: %+v", d)
	}
	out, _, err := runApprove(t, "show", page.ID, "--json")
	if err != nil {
		t.Fatal(err)
	}
	var view struct {
		InPerson bool `json:"answered_in_person"`
		Decision struct {
			Person *PersonAnswer `json:"person"`
		} `json:"decision"`
	}
	if err := json.Unmarshal([]byte(out), &view); err != nil || !view.InPerson || view.Decision.Person == nil || view.Decision.Person.Way != PersonWayPage {
		t.Errorf("show --json does not carry the record: %v\n%s", err, out)
	}
	if text, _, _ := runApprove(t, "show", page.ID); !strings.Contains(text, "in person: "+human+" answered this themselves (page)") {
		t.Errorf("show does not say it:\n%s", text)
	}

	// A way outside the closed set is the person's answer without the record.
	if _, err := Decide(other.ID, yes, DecideOpts{Via: "somewhere", Caller: Caller{Human: human}}); err != nil {
		t.Fatal(err)
	}
	if d := decided(other); d.Person != nil || PersonAnswered(other, d) {
		t.Errorf("an unknown way carries the record: %+v", d.Person)
	}

	// Nobody supplies the record: not the assistant on the person's words,
	// not a delegate, not a pass of bashy's own.
	claim := yes
	claim.Person = &PersonAnswer{Name: human, Way: PersonWayPage}
	claim.By = human
	asAgent(t, "assistant-1")
	if _, err := Decide(seat.ID, claim, DecideOpts{Instruction: "yes, do it"}); err != nil {
		t.Fatal(err)
	}
	asAgent(t, "deputy")
	if _, err := Decide(delegated.ID, Decision{Verdict: VerdictDeny, Person: claim.Person, By: human}, DecideOpts{}); err != nil {
		t.Fatal(err)
	}
	if _, err := Decide(overridden.ID, Decision{Verdict: VerdictDeny}, DecideOpts{}); err != nil {
		t.Fatal(err)
	}
	asAgent(t, "intruder")
	if _, err := Decide(forged.ID, claim, DecideOpts{Via: ViaBoard}); err == nil {
		t.Error("an agent's answer with the record was taken")
	}
	if _, err := Decide(forged.ID, claim, DecideOpts{Caller: Caller{Channel: "dm"}}); err == nil {
		t.Error("an agent's answer through a channel was taken")
	}
	if d, ok := LoadDecision(forged.ID); ok {
		t.Errorf("a decision was recorded for the intruder: %+v", d)
	}
	asHuman(t)
	t.Setenv("BASHY_PRINCIPAL", human)
	DenyUnanswered(passed.ID, "nobody answered")
	for _, r := range []Request{seat, delegated, passed} {
		d := decided(r)
		if d.Person != nil || PersonAnswered(r, d) {
			t.Errorf("%s: an answer given for the person carries the record: %+v by %s via %s", r.Approval.Need.Title, d.Person, d.By, d.Via)
		}
	}
	if v := showNeed(t, seat.ID); v.InPerson {
		t.Error("show reports the assistant's answer as the person's own")
	}

	// The person's override of a delegate's answer is the person's own.
	if _, err := Override(overridden.ID, yes, DecideOpts{Via: ViaBoard, Caller: Caller{Human: human}}); err != nil {
		t.Fatal(err)
	}
	if d := decided(overridden); !PersonAnswered(overridden, d) || d.Overrides == "" {
		t.Errorf("the person's override: %+v", d)
	}

	// So is the override at the command line (hitl A-22, A-28).
	t.Setenv(PersonProofEnv, "")
	if _, _, err := runApprove(t, "allow", delegated.ID, "--option", "no", "--override"); err != nil {
		t.Fatal(err)
	}
	if v := showNeed(t, delegated.ID); !v.InPerson || v.Decision.Person == nil || *v.Decision.Person != (PersonAnswer{Name: human, Way: PersonWayTerminal}) || len(v.Prior) != 1 || v.Prior[0].Person != nil {
		t.Errorf("the override at the command line: in person %v, %+v, prior %+v", v.InPerson, v.Decision.Person, v.Prior)
	}

	// The record counts only inside the time the request was open, for this
	// request, and only while it is whole.
	d := decided(page)
	late := page
	late.Expires = d.At
	if PersonAnswered(late, d) {
		t.Error("an answer at or after the end of the request counts")
	}
	early := page
	early.Created = d.At.Add(time.Second)
	if PersonAnswered(early, d) {
		t.Error("an answer from before the request counts")
	}
	if PersonAnswered(replaced, Decision{Verdict: VerdictAllow, At: time.Now(), Person: &PersonAnswer{Name: "mallory", Way: PersonWayPage}}) {
		t.Error("another person's record counts")
	}
	for _, broken := range []Decision{
		{Verdict: VerdictAllow, At: d.At, Person: &PersonAnswer{Name: human, Way: "board"}},
		{Verdict: VerdictAllow, At: d.At, Person: &PersonAnswer{Name: human, Way: PersonWayPage}, OnBehalfOf: human},
		{Verdict: VerdictAllow, At: d.At, Person: &PersonAnswer{Name: human, Way: PersonWayPage}, Instruction: "yes"},
		{Verdict: VerdictAllow, Person: &PersonAnswer{Name: human, Way: PersonWayPage}},
	} {
		if PersonAnswered(page, broken) {
			t.Errorf("a record that is not whole counts: %+v", broken)
		}
	}
	plain, err := Raise(ApprovalSpec{Source: SourceConfirm, Argv: []string{"make", "deploy"}})
	if err != nil {
		t.Fatal(err)
	}
	if PersonAnswered(plain, d) {
		t.Error("a request that is no needs request counts")
	}
}
