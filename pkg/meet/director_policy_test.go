package meet

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/qiangli/yoke/pkg/steward"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/fleet"
)

// The original 60 answering-on rows remain explicit. Answering-off, live-seat
// failures and pass-entry rows extend the same table. The two model-eligible
// rows also exercise deny, empty and malformed replies.
func TestDirectorRequestPolicyTable(t *testing.T) {
	type policyRow struct {
		caller, need, grant, outcome string
		calls                        uint64
		answering                    bool
		message, state               string
	}
	rows := []policyRow{
		{"S", "D", "C", "DECIDED", 1, true, "", ""},
		{"S", "D", "0", "FORWARDED", 0, true, "", ""},
		{"S", "D", "O", "FORWARDED", 0, true, "", ""},
		{"S", "D", "K", "FORWARDED", 0, true, "", ""},
		{"S", "DT", "C", "FORWARDED", 0, true, "", ""},
		{"S", "DT", "0", "FORWARDED", 0, true, "", ""},
		{"S", "DT", "O", "FORWARDED", 0, true, "", ""},
		{"S", "DT", "K", "FORWARDED", 0, true, "", ""},
		{"S", "Q", "C", "ANSWERED", 1, true, "", ""},
		{"S", "Q", "0", "FORWARDED", 0, true, "", ""},
		{"S", "Q", "O", "FORWARDED", 0, true, "", ""},
		{"S", "Q", "K", "FORWARDED", 0, true, "", ""},
		{"S", "QT", "C", "FORWARDED", 0, true, "", ""},
		{"S", "QT", "0", "FORWARDED", 0, true, "", ""},
		{"S", "QT", "O", "FORWARDED", 0, true, "", ""},
		{"S", "QT", "K", "FORWARDED", 0, true, "", ""},
		{"S", "X", "C", "SKIPPED", 0, true, "", ""},
		{"S", "X", "0", "SKIPPED", 0, true, "", ""},
		{"S", "X", "O", "SKIPPED", 0, true, "", ""},
		{"S", "X", "K", "SKIPPED", 0, true, "", ""},
		{"A", "D", "C", "REFUSED", 0, true, "", ""},
		{"A", "D", "0", "REFUSED", 0, true, "", ""},
		{"A", "D", "O", "REFUSED", 0, true, "", ""},
		{"A", "D", "K", "REFUSED", 0, true, "", ""},
		{"A", "DT", "C", "REFUSED", 0, true, "", ""},
		{"A", "DT", "0", "REFUSED", 0, true, "", ""},
		{"A", "DT", "O", "REFUSED", 0, true, "", ""},
		{"A", "DT", "K", "REFUSED", 0, true, "", ""},
		{"A", "Q", "C", "REFUSED", 0, true, "", ""},
		{"A", "Q", "0", "REFUSED", 0, true, "", ""},
		{"A", "Q", "O", "REFUSED", 0, true, "", ""},
		{"A", "Q", "K", "REFUSED", 0, true, "", ""},
		{"A", "QT", "C", "REFUSED", 0, true, "", ""},
		{"A", "QT", "0", "REFUSED", 0, true, "", ""},
		{"A", "QT", "O", "REFUSED", 0, true, "", ""},
		{"A", "QT", "K", "REFUSED", 0, true, "", ""},
		{"A", "X", "C", "REFUSED", 0, true, "", ""},
		{"A", "X", "0", "REFUSED", 0, true, "", ""},
		{"A", "X", "O", "REFUSED", 0, true, "", ""},
		{"A", "X", "K", "REFUSED", 0, true, "", ""},
		{"N", "D", "C", "REFUSED", 0, true, "", ""},
		{"N", "D", "0", "REFUSED", 0, true, "", ""},
		{"N", "D", "O", "REFUSED", 0, true, "", ""},
		{"N", "D", "K", "REFUSED", 0, true, "", ""},
		{"N", "DT", "C", "REFUSED", 0, true, "", ""},
		{"N", "DT", "0", "REFUSED", 0, true, "", ""},
		{"N", "DT", "O", "REFUSED", 0, true, "", ""},
		{"N", "DT", "K", "REFUSED", 0, true, "", ""},
		{"N", "Q", "C", "REFUSED", 0, true, "", ""},
		{"N", "Q", "0", "REFUSED", 0, true, "", ""},
		{"N", "Q", "O", "REFUSED", 0, true, "", ""},
		{"N", "Q", "K", "REFUSED", 0, true, "", ""},
		{"N", "QT", "C", "REFUSED", 0, true, "", ""},
		{"N", "QT", "0", "REFUSED", 0, true, "", ""},
		{"N", "QT", "O", "REFUSED", 0, true, "", ""},
		{"N", "QT", "K", "REFUSED", 0, true, "", ""},
		{"N", "X", "C", "REFUSED", 0, true, "", ""},
		{"N", "X", "0", "REFUSED", 0, true, "", ""},
		{"N", "X", "O", "REFUSED", 0, true, "", ""},
		{"N", "X", "K", "REFUSED", 0, true, "", ""},
	}
	if len(rows) != 60 {
		t.Fatalf("policy has %d rows, want 60", len(rows))
	}
	// Keep the original sixty answering-on rows, then exercise the separate
	// off switch and the live-seat variants against exactly the same needs.
	for _, row := range append([]policyRow(nil), rows...) {
		off := row
		off.answering = false
		off.calls = 0
		if off.caller == "S" {
			off.outcome = "FORWARDED"
			if off.need == "X" {
				off.outcome = "SKIPPED"
			}
		}
		rows = append(rows, off)
		if row.caller == "S" {
			for _, caller := range []string{"V-vacant", "V-other", "V-lapsed", "V-unknown", "S-empty", "S-different"} {
				for _, answering := range []bool{false, true} {
					v := row
					v.caller = caller
					v.answering = answering
					v.calls = 0
					v.outcome = "REFUSED"
					rows = append(rows, v)
				}
			}
		}
	}
	for _, caller := range []string{"S", "A", "N", "V-vacant", "V-other", "V-lapsed", "V-unknown", "S-empty", "S-different"} {
		for _, message := range []string{"member", "non-member", "none"} {
			for _, state := range []string{"normal", "cap", "timeout", "error", "zero-needs"} {
				for _, answering := range []bool{false, true} {
					rows = append(rows, policyRow{caller: caller, message: message, state: state, answering: answering})
				}
			}
		}
	}
	seen := map[string]bool{}
	for _, row := range rows {
		name := fmt.Sprintf("%s/%s/%s/answering=%t/%s/%s", row.caller, row.need, row.grant, row.answering, row.message, row.state)
		if seen[name] {
			t.Fatalf("duplicate row %s", name)
		}
		seen[name] = true
		t.Run(name, func(t *testing.T) {
			if row.message != "" {
				testDirectorEntryRow(t, row.caller, row.message, row.state, row.answering)
				return
			}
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
					st := directorTestRoom(t, "peer-profile@contact", "work")
					directorTestDelegation(t)
					for _, key := range append(fleet.MarkerEnvs(), "BASHY_AGENT_ID", "WEAVE_AGENT", "BASHY_INSTANCE") {
						t.Setenv(key, "")
					}
					cfg, err := loadDirectorConfig()
					if err != nil {
						t.Fatal(err)
					}
					cfg.Identity = "genie"
					cfg.Answering = row.answering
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
					if row.need != "X" {
						// Historical request holders never authenticate the pass.
						request.Approval.Need.Holder = "historical-agent"
						data, err := json.Marshal(request)
						if err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(filepath.Join(ask.Dir(), request.ID, "request.json"), data, 0600); err != nil {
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
					setDirectorTableCaller(t, row.caller, &cfg)

					oldModel, oldResume, oldHarness := directorRunModel, directorResumeHarness, directorRunHarness
					starts := 0
					directorRunHarness = func(context.Context, string, string) (directorHarnessTurn, error) {
						starts++
						return directorHarnessTurn{}, nil
					}
					t.Cleanup(func() { directorRunHarness = oldHarness })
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
					if starts != 0 || SeenSeq(st.ID, "genie") != 0 {
						t.Fatalf("request resolution dispatched or moved cursor: %d", starts)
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
					beforeNeed, afterNeed := *request.Approval.Need, *after.Approval.Need
					if reply.outcome == "FORWARDED" {
						if afterNeed.Route != ask.RouteHuman || afterNeed.Delegate != "" {
							t.Fatalf("owner route not synchronized: %+v", afterNeed)
						}
						// Forwarding changes both chain and legacy routing metadata.
						beforeNeed.Route, beforeNeed.Delegate = afterNeed.Route, afterNeed.Delegate
					}
					beforeNeed.RequestRoute, afterNeed.RequestRoute = nil, nil
					beforeNeed.OwnerNoticePending, afterNeed.OwnerNoticePending = false, false
					if !reflect.DeepEqual(beforeNeed, afterNeed) {
						t.Fatalf("request payload changed: before=%+v after=%+v", beforeNeed, afterNeed)
					}
					if reply.outcome == "FORWARDED" {
						// One climb lands at owner; the vacant assistant is audited
						// as skipped, not as a second landed climb.
						if row.need != "X" && (route.CurrentLink != "owner" || route.Holder != "olivia" || len(route.Hops) != len(before.Hops)+2) {
							t.Fatalf("expected one climb: before=%+v after=%+v", before, route)
						}
						added := route.Hops[len(before.Hops):]
						if row.need != "X" && (!reflect.DeepEqual(route.Hops[:len(before.Hops)], before.Hops) || added[0].Link != "assistant" || added[0].Why != "skipped-vacant" || added[1].Link != "owner" || added[1].Why != "climbed-timeout") {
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
						dir, _ := directorDir()
						if _, err := os.Stat(filepath.Join(dir, "record.jsonl")); !errors.Is(err, os.ErrNotExist) {
							t.Fatalf("record file exists: %v", err)
						}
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

func setDirectorTableCaller(t *testing.T, caller string, cfg *DirectorConfig) {
	t.Helper()
	switch caller {
	case "A":
		t.Setenv("BASHY_AGENT", "another-agent")
		t.Setenv("BASHY_PRINCIPAL", "dhnt:agent/another-agent@olivia")
	case "N":
		for _, key := range append(fleet.MarkerEnvs(), "BASHY_AGENT_ID", "BASHY_AGENT", "WEAVE_AGENT", "BASHY_INSTANCE", "BASHY_PRINCIPAL") {
			t.Setenv(key, "")
		}
	case "V-vacant":
		directorTestSeat(t, "", steward.LivenessVacant)
	case "V-other":
		directorTestSeat(t, "another-agent", steward.LivenessLive)
	case "V-lapsed":
		directorTestSeat(t, "genie", steward.LivenessLapsed)
	case "V-unknown":
		directorTestSeat(t, "genie", steward.LivenessUnknown)
	case "S-empty":
		cfg.Identity = ""
	case "S-different":
		cfg.Identity = "another-agent"
	}
	if _, err := writeDirectorConfig(*cfg); err != nil {
		t.Fatal(err)
	}
}

func testDirectorEntryRow(t *testing.T, caller, message, state string, answering bool) {
	t.Helper()
	for _, entry := range []string{"verb", "inbox", "dispatch"} {
		t.Run(entry, func(t *testing.T) {
			speaker := "peer-profile@contact"
			if message == "non-member" {
				speaker = "intruder@contact"
			}
			st := directorTestRoom(t, speaker, "work")
			directorTestDelegation(t)
			cfg, err := loadDirectorConfig()
			if err != nil {
				t.Fatal(err)
			}
			cfg.Answering = answering
			if state == "timeout" {
				cfg.HarnessTimeout = "1ms"
			}
			// Keep a pre-existing request: entry refusal must not climb it, and the
			// dispatch snapshot must leave it alone even on a successful harness turn.
			request := raiseDirectorNeed(t, ask.NeedSpec{Kind: ask.NeedDecision, Title: "Pending before pass"})
			request, err = ask.Find(request.ID)
			if err != nil {
				t.Fatal(err)
			}
			before := *request.Approval.Need.RequestRoute
			if message == "none" {
				if err := MarkSeenThrough(st.ID, "genie", 1); err != nil {
					t.Fatal(err)
				}
			}
			cursor := SeenSeq(st.ID, "genie")
			// An exhausted accounting window is a fixture record, never a pass effect.
			if state == "cap" {
				cfg.StartCap = 1
				if err := recordDirectorAction(cfg, DirectorDispatch{Room: st.ID, Tool: DirectorStartHarness}, "earlier"); err != nil {
					t.Fatal(err)
				}
			}
			setDirectorTableCaller(t, caller, &cfg)
			dir, _ := directorDir()
			recordPath := filepath.Join(dir, "record.jsonl")
			prior, priorErr := os.ReadFile(recordPath)
			oldHarness, oldModel := directorRunHarness, directorRunModel
			t.Cleanup(func() { directorRunHarness, directorRunModel = oldHarness, oldModel })
			starts, calls := 0, 0
			directorRunHarness = func(ctx context.Context, _, _ string) (directorHarnessTurn, error) {
				starts++
				if state == "timeout" {
					<-ctx.Done()
					return directorHarnessTurn{}, ctx.Err()
				}
				if state == "error" {
					return directorHarnessTurn{}, errors.New("fixture launch error")
				}
				return directorHarnessTurn{}, nil
			}
			directorRunModel = func(context.Context, string, string) (string, error) { calls++; return "", nil }
			var results []DirectorDispatch
			switch entry {
			case "verb":
				cmd := newDirectorPassCmd()
				cmd.SetArgs([]string{"--reader", "genie"})
				cmd.SetOut(&strings.Builder{})
				cmd.SetErr(&strings.Builder{})
				err = cmd.Execute()
			case "inbox":
				results, err = DirectorInboxPass(t.Context(), "genie")
			case "dispatch":
				results, err = dispatchContactDirector(t.Context(), st, "genie")
			}
			wantCause, wantOutcome, wantStarts, wantCursor := "", "", 0, cursor
			if caller != "S" {
				wantCause = "not-steward"
			} else if message != "none" {
				if message == "non-member" {
					wantOutcome = "ignored-non-member"
					wantCursor = 1
				} else {
					switch state {
					case "cap":
						wantCause = "start-cap-reached"
						wantOutcome = wantCause
					case "timeout":
						wantCause = "harness-timeout"
						wantOutcome = wantCause
						wantStarts = 1
					case "error":
						wantCause = "harness-start-failed"
						wantOutcome = "failed"
						wantStarts = 1
					default:
						wantOutcome = "started"
						wantStarts = 1
						wantCursor = 1
					}
				}
			}
			if wantCause == "" && err != nil || wantCause != "" && (err == nil || !strings.Contains(err.Error(), "["+wantCause+"]")) {
				t.Fatalf("cause want=%q err=%v results=%+v", wantCause, err, results)
			}
			if caller != "S" && (!errors.Is(err, errDirectorNotSteward) || !strings.Contains(err.Error(), "bashy director --identity")) {
				t.Fatalf("refusal lacks cause/fix: %v", err)
			}
			persisted, e := loadDirectorConfig()
			if e != nil {
				t.Fatal(e)
			}
			if starts != wantStarts || calls != 0 || persisted.ModelCalls != 0 || SeenSeq(st.ID, "genie") != wantCursor {
				t.Fatalf("starts=%d want=%d calls=%d persisted=%d cursor=%d want=%d", starts, wantStarts, calls, persisted.ModelCalls, SeenSeq(st.ID, "genie"), wantCursor)
			}
			after, e := ask.Find(request.ID)
			if e != nil {
				t.Fatal(e)
			}
			if !reflect.DeepEqual(before, *after.Approval.Need.RequestRoute) {
				t.Fatalf("request moved: before=%+v after=%+v", before, after.Approval.Need.RequestRoute)
			}
			data, readErr := os.ReadFile(recordPath)
			if wantOutcome == "" {
				if string(data) != string(prior) || errors.Is(readErr, os.ErrNotExist) != errors.Is(priorErr, os.ErrNotExist) {
					t.Fatalf("record changed: before=%s after=%s err=%v", prior, data, readErr)
				}
				return
			}
			records, e := loadDirectorRecords()
			if e != nil {
				t.Fatal(e)
			}
			wantRecords := 1
			if state == "cap" {
				wantRecords++
			}
			if len(records) != wantRecords {
				t.Fatalf("records=%+v", records)
			}
			rec := records[len(records)-1]
			tool := DirectorStartHarness
			if message == "non-member" {
				tool = DirectorRecord
			}
			cause := ""
			if wantOutcome == "start-cap-reached" || wantOutcome == "harness-timeout" {
				cause = wantOutcome
			}
			if rec.Outcome != wantOutcome || rec.Cause != cause || rec.ModelCalls != 0 || rec.Room != st.ID || rec.From != speaker || rec.MessageID != st.ID+":1" || rec.Harness != cfg.Harness || rec.Model != cfg.Model || rec.Tool != tool || rec.SchemaVersion != directorSchema || rec.At.IsZero() || rec.RequestID != "" || rec.Note != "" || rec.TaskSHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte("work"))) {
				t.Fatalf("record=%+v", rec)
			}
		})
	}
}
