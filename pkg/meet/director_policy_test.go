package meet

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/fleet"
)

// The specification is explicit: 3 callers x 5 needs x 4 owner grants.
// The two model-eligible rows also exercise deny, empty and malformed replies.
func TestDirectorRequestPolicyTable(t *testing.T) {
	rows := []struct {
		caller, need, grant, outcome string
		calls                        uint64
	}{
		{"S", "D", "C", "DECIDED", 1},
		{"S", "D", "0", "FORWARDED", 0},
		{"S", "D", "O", "FORWARDED", 0},
		{"S", "D", "K", "FORWARDED", 0},
		{"S", "DT", "C", "FORWARDED", 0},
		{"S", "DT", "0", "FORWARDED", 0},
		{"S", "DT", "O", "FORWARDED", 0},
		{"S", "DT", "K", "FORWARDED", 0},
		{"S", "Q", "C", "ANSWERED", 1},
		{"S", "Q", "0", "FORWARDED", 0},
		{"S", "Q", "O", "FORWARDED", 0},
		{"S", "Q", "K", "FORWARDED", 0},
		{"S", "QT", "C", "FORWARDED", 0},
		{"S", "QT", "0", "FORWARDED", 0},
		{"S", "QT", "O", "FORWARDED", 0},
		{"S", "QT", "K", "FORWARDED", 0},
		{"S", "X", "C", "SKIPPED", 0},
		{"S", "X", "0", "SKIPPED", 0},
		{"S", "X", "O", "SKIPPED", 0},
		{"S", "X", "K", "SKIPPED", 0},
		{"A", "D", "C", "REFUSED", 0},
		{"A", "D", "0", "REFUSED", 0},
		{"A", "D", "O", "REFUSED", 0},
		{"A", "D", "K", "REFUSED", 0},
		{"A", "DT", "C", "REFUSED", 0},
		{"A", "DT", "0", "REFUSED", 0},
		{"A", "DT", "O", "REFUSED", 0},
		{"A", "DT", "K", "REFUSED", 0},
		{"A", "Q", "C", "REFUSED", 0},
		{"A", "Q", "0", "REFUSED", 0},
		{"A", "Q", "O", "REFUSED", 0},
		{"A", "Q", "K", "REFUSED", 0},
		{"A", "QT", "C", "REFUSED", 0},
		{"A", "QT", "0", "REFUSED", 0},
		{"A", "QT", "O", "REFUSED", 0},
		{"A", "QT", "K", "REFUSED", 0},
		{"A", "X", "C", "REFUSED", 0},
		{"A", "X", "0", "REFUSED", 0},
		{"A", "X", "O", "REFUSED", 0},
		{"A", "X", "K", "REFUSED", 0},
		{"N", "D", "C", "REFUSED", 0},
		{"N", "D", "0", "REFUSED", 0},
		{"N", "D", "O", "REFUSED", 0},
		{"N", "D", "K", "REFUSED", 0},
		{"N", "DT", "C", "REFUSED", 0},
		{"N", "DT", "0", "REFUSED", 0},
		{"N", "DT", "O", "REFUSED", 0},
		{"N", "DT", "K", "REFUSED", 0},
		{"N", "Q", "C", "REFUSED", 0},
		{"N", "Q", "0", "REFUSED", 0},
		{"N", "Q", "O", "REFUSED", 0},
		{"N", "Q", "K", "REFUSED", 0},
		{"N", "QT", "C", "REFUSED", 0},
		{"N", "QT", "0", "REFUSED", 0},
		{"N", "QT", "O", "REFUSED", 0},
		{"N", "QT", "K", "REFUSED", 0},
		{"N", "X", "C", "REFUSED", 0},
		{"N", "X", "0", "REFUSED", 0},
		{"N", "X", "O", "REFUSED", 0},
		{"N", "X", "K", "REFUSED", 0},
	}
	if len(rows) != 60 {
		t.Fatalf("policy has %d rows, want 60", len(rows))
	}
	seen := map[string]bool{}
	for _, row := range rows {
		name := row.caller + "/" + row.need + "/" + row.grant
		if seen[name] {
			t.Fatalf("duplicate row %s", name)
		}
		seen[name] = true
		t.Run(name, func(t *testing.T) {
			replies := []struct{ name, text, outcome, verdict, reason string }{
				{"allow", `{"verdict":"allow","reason":"Use fixture A."}`, row.outcome, ask.VerdictAllow, "Use fixture A."},
			}
			if row.calls == 1 {
				replies = append(replies,
					struct{ name, text, outcome, verdict, reason string }{"empty", "", "FORWARDED", "", ""},
					struct{ name, text, outcome, verdict, reason string }{"unparseable", "model cannot answer", "FORWARDED", "", ""},
				)
				denyOutcome, verdict, reason := "DECIDED", ask.VerdictDeny, "Outside policy."
				if row.need == "Q" {
					denyOutcome, verdict, reason = "FORWARDED", "", ""
				}
				replies = append(replies, struct{ name, text, outcome, verdict, reason string }{"deny", `{"verdict":"deny","reason":"Outside policy."}`, denyOutcome, verdict, reason})
			}
			for _, reply := range replies {
				t.Run(reply.name, func(t *testing.T) {
					directorTestRoom(t, "peer-profile@contact", "work")
					directorTestDelegation(t)
					for _, key := range append(fleet.MarkerEnvs(), "BASHY_AGENT_ID", "WEAVE_AGENT", "BASHY_INSTANCE") {
						t.Setenv(key, "")
					}
					cfg, err := loadDirectorConfig()
					if err != nil {
						t.Fatal(err)
					}
					cfg.Identity = "genie"
					if _, err := writeDirectorConfig(cfg); err != nil {
						t.Fatal(err)
					}
					spec := ask.NeedSpec{Kind: ask.NeedDecision, Title: "Which fixture?", Sprint: "794"}
					if row.need == "Q" || row.need == "QT" {
						spec.Kind = ask.NeedInfo
					}
					if row.need == "DT" || row.need == "QT" {
						spec.Risk = []string{"review"}
					}
					request := raiseDirectorNeed(t, spec)
					if request.Approval.Need.CurrentLink != "steward" {
						t.Fatalf("fixture not at steward: %+v", request.Approval.Need)
					}
					if row.need == "X" {
						if err := ask.ForwardNeed(request.ID); err != nil {
							t.Fatal(err)
						}
					}
					// Compare the persisted route on both sides (JSON drops Go's
					// process-local monotonic clock metadata).
					request, err = ask.Find(request.ID)
					if err != nil {
						t.Fatal(err)
					}
					before := *request.Approval.Need.RequestRoute
					wantBefore := "steward"
					if row.need == "X" {
						wantBefore = "owner"
					}
					if before.CurrentLink != wantBefore {
						t.Fatalf("before link = %s, want %s", before.CurrentLink, wantBefore)
					}

					delegation, ok := ask.LoadDelegation()
					if !ok {
						t.Fatal("missing fixture delegation")
					}
					delegation.Sprints = []string{"794"}
					if row.grant == "O" {
						delegation.To = "another-agent"
					}
					if row.grant == "K" {
						delegation.Kinds = []string{ask.NeedApproval}
					}
					path := filepath.Join(os.Getenv("BASHY_ASK_DIR"), "delegation.json")
					if row.grant == "0" {
						if err := os.Remove(path); err != nil {
							t.Fatal(err)
						}
					} else {
						data, err := json.Marshal(delegation)
						if err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(path, data, 0600); err != nil {
							t.Fatal(err)
						}
					}
					switch row.caller {
					case "A":
						t.Setenv("BASHY_AGENT", "another-agent")
						t.Setenv("BASHY_PRINCIPAL", "dhnt:agent/another-agent@olivia")
					case "N":
						t.Setenv("BASHY_AGENT", "")
						t.Setenv("BASHY_PRINCIPAL", "dhnt:person/olivia")
					}

					oldModel, oldResume := directorRunModel, directorResumeHarness
					t.Cleanup(func() { directorRunModel, directorResumeHarness = oldModel, oldResume })
					var calls uint64
					resumes := 0
					directorRunModel = func(context.Context, string, string) (string, error) { calls++; return reply.text, nil }
					directorResumeHarness = func(context.Context, string, directorHarnessTurn, string) error { resumes++; return nil }
					got, err := answerDirectorRequests(t.Context(), cfg, directorHarnessTurn{}, nil, "room", "peer")
					if reply.outcome == "REFUSED" {
						if !errors.Is(err, errDirectorNotSteward) || !strings.Contains(err.Error(), "caller does not hold the steward link") || !strings.Contains(err.Error(), directorDefaultDelegationCommand) {
							t.Fatalf("refusal lacks cause/fix: %v", err)
						}
					} else if err != nil {
						t.Fatal(err)
					}
					persisted, err := loadDirectorConfig()
					if err != nil {
						t.Fatal(err)
					}
					if calls != row.calls || got.ModelCalls != row.calls || persisted.ModelCalls != row.calls {
						t.Fatalf("model_calls actual/returned/persisted = %d/%d/%d, want %d", calls, got.ModelCalls, persisted.ModelCalls, row.calls)
					}
					after, err := ask.Find(request.ID)
					if err != nil {
						t.Fatal(err)
					}
					route := *after.Approval.Need.RequestRoute
					if reply.outcome == "FORWARDED" {
						// One climb lands at owner; the vacant assistant is audited
						// as skipped, not as a second landed climb.
						if route.CurrentLink != "owner" || route.Holder != "olivia" || len(route.Hops) != len(before.Hops)+2 {
							t.Fatalf("expected one climb: before=%+v after=%+v", before, route)
						}
						added := route.Hops[len(before.Hops):]
						if !reflect.DeepEqual(route.Hops[:len(before.Hops)], before.Hops) || added[0].Link != "assistant" || added[0].Why != "skipped-vacant" || added[1].Link != "owner" || added[1].Why != "climbed-timeout" {
							t.Fatalf("unexpected climb audit: %+v", route.Hops)
						}
					} else if !reflect.DeepEqual(before, route) {
						t.Fatalf("unexpected climb: before=%+v after=%+v", before, route)
					}
					decision, decided := ask.LoadDecision(request.ID)
					wantDecision := reply.outcome == "DECIDED" || reply.outcome == "ANSWERED"
					if decided != wantDecision {
						t.Fatalf("%s: decision=%+v present=%v", reply.outcome, decision, decided)
					}
					if wantDecision {
						if decision.Verdict != reply.verdict || decision.Reason != reply.reason || decision.By != cfg.Identity || decision.OnBehalfOf != "olivia" || decision.Via != ask.ViaDelegate || resumes != 1 {
							t.Fatalf("decision=%+v resumes=%d", decision, resumes)
						}
					} else if resumes != 0 {
						t.Fatalf("unexpected resume: %d", resumes)
					}
					records, err := loadDirectorRecords()
					if err != nil {
						t.Fatal(err)
					}
					if reply.outcome == "REFUSED" || reply.outcome == "SKIPPED" {
						if len(records) != 0 {
							t.Fatalf("%s recorded: %+v", reply.outcome, records)
						}
						return
					}
					if len(records) != 1 {
						t.Fatalf("records=%+v", records)
					}
					rec := records[0]
					tool, cause := DirectorAnswerRequest, "answered-request"
					if reply.outcome == "FORWARDED" {
						tool, cause = DirectorForward, "forwarded-request"
					}
					if rec.SchemaVersion != directorSchema || rec.At.IsZero() || rec.RequestID != request.ID || rec.Room != "room" || rec.From != "peer" || rec.Harness != cfg.Harness || rec.Model != cfg.Model || rec.ModelCalls != row.calls || rec.Tool != tool || rec.Outcome != cause || rec.Cause != cause || rec.MessageID != "" || rec.TaskSHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(spec.Title))) {
						t.Fatalf("unexpected record: %+v", rec)
					}
					if reply.outcome == "FORWARDED" {
						if row.calls == 1 {
							if rec.Note != reply.text {
								t.Fatalf("model note=%q want=%q", rec.Note, reply.text)
							}
						} else if rec.Note == "" || !strings.Contains(rec.Note, directorDefaultDelegationCommand) {
							t.Fatalf("forward lacks reason/grant command: %+v", rec)
						}
					} else if rec.Note != "" {
						t.Fatalf("unexpected note: %q", rec.Note)
					}
				})
			}
		})
	}
}
