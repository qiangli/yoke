package meet

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/ask"
)

func TestDirectorDecisionOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name, kind, identity, answer, verdict string
		modelErr                              bool
		noDelegation                          bool
		calls                                 uint64
	}{
		{name: "allow", kind: ask.NeedDecision, identity: "genie", answer: `{"verdict":"allow","reason":"Within scope."}`, verdict: ask.VerdictAllow, calls: 1},
		{name: "deny", kind: ask.NeedDecision, identity: "genie", answer: `{"verdict":"deny","reason":"Outside policy."}`, verdict: ask.VerdictDeny, calls: 1},
		{name: "unparseable", kind: ask.NeedDecision, identity: "genie", answer: "yes go ahead", calls: 1},
		{name: "empty", kind: ask.NeedDecision, identity: "genie", calls: 1},
		{name: "missing verdict", kind: ask.NeedDecision, identity: "genie", answer: `{"reason":"Looks fine."}`, calls: 1},
		{name: "unknown verdict", kind: ask.NeedDecision, identity: "genie", answer: `{"verdict":"maybe","reason":"Unsure."}`, calls: 1},
		{name: "hedged", kind: ask.NeedDecision, identity: "genie", answer: `{"verdict":"allow","reason":"Only if the owner agrees."}`, calls: 1},
		{name: "failed call with allow text", kind: ask.NeedDecision, identity: "genie", answer: `{"verdict":"allow","reason":"Within scope."}`, modelErr: true, calls: 1},
		{name: "missing identity", kind: ask.NeedDecision},
		{name: "wrong identity", kind: ask.NeedDecision, identity: "someone-else"},
		{name: "information", kind: ask.NeedInfo, identity: "genie", answer: `{"verdict":"allow","reason":"Use the cache if offline."}`, verdict: ask.VerdictAllow, calls: 1},
		{name: "information without delegation", kind: ask.NeedInfo, identity: "genie", noDelegation: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			directorTestRoom(t, "peer-profile@contact", "work")
			directorTestDelegation(t)
			cmd := NewDirectorCmd()
			cmd.SetOut(io.Discard)
			cmd.SetArgs([]string{"--identity", tc.identity, "--json"})
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			cfg, err := loadDirectorConfig()
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Identity != tc.identity {
				t.Fatalf("identity = %q", cfg.Identity)
			}
			request := raiseDirectorNeed(t, ask.NeedSpec{Kind: tc.kind, Title: "May this work proceed?"})
			if tc.noDelegation {
				if err := os.Remove(filepath.Join(os.Getenv("BASHY_ASK_DIR"), "delegation.json")); err != nil {
					t.Fatal(err)
				}
			}
			oldModel, oldResume := directorRunModel, directorResumeHarness
			t.Cleanup(func() { directorRunModel, directorResumeHarness = oldModel, oldResume })
			var calls uint64
			resumes := 0
			directorRunModel = func(_ context.Context, model, prompt string) (string, error) {
				calls++
				if !strings.Contains(prompt, "JSON") || model != cfg.Model {
					t.Fatalf("model contract: %q %q", model, prompt)
				}
				if tc.modelErr {
					return tc.answer, errors.New("model unavailable")
				}
				return tc.answer, nil
			}
			directorResumeHarness = func(context.Context, string, directorHarnessTurn, string) error { resumes++; return nil }
			got, err := answerDirectorRequests(t.Context(), cfg, directorHarnessTurn{}, nil, "room", "peer")
			if tc.identity != "genie" {
				if !errors.Is(err, errDirectorNotSteward) || calls != 0 || resumes != 0 {
					t.Fatalf("invalid identity acted: err=%v calls=%d resumes=%d", err, calls, resumes)
				}
				after, findErr := ask.Find(request.ID)
				if findErr != nil || after.Approval.Need.CurrentLink != request.Approval.Need.CurrentLink {
					t.Fatalf("refusal moved request: %+v %v", after, findErr)
				}
				dir, _ := directorDir()
				if _, statErr := os.Stat(filepath.Join(dir, "record.jsonl")); !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("refusal recorded: %v", statErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			persisted, err := loadDirectorConfig()
			if err != nil {
				t.Fatal(err)
			}
			if calls != tc.calls || got.ModelCalls != tc.calls || persisted.ModelCalls != tc.calls {
				t.Fatalf("calls actual=%d returned=%d persisted=%d want=%d", calls, got.ModelCalls, persisted.ModelCalls, tc.calls)
			}
			decision, decided := ask.LoadDecision(request.ID)
			if tc.verdict != "" {
				if tc.kind == ask.NeedInfo && (decision.Reason != "Use the cache if offline." || decision.Via != ask.ViaDelegate) {
					t.Fatalf("information answer attribution: %+v", decision)
				}
				if !decided || decision.Verdict != tc.verdict || decision.By != tc.identity || decision.OnBehalfOf != "olivia" || resumes != 1 {
					t.Fatalf("decision=%+v decided=%v resumes=%d", decision, decided, resumes)
				}
				return
			}
			if decided || resumes != 0 {
				t.Fatalf("nondecision recorded/resumed: %+v resumes=%d", decision, resumes)
			}
			after, err := ask.Find(request.ID)
			if err != nil {
				t.Fatal(err)
			}
			if after.Approval.Need.CurrentLink == "steward" {
				t.Fatal("request did not forward")
			}
			// All content apart from the chain routing metadata is preserved.
			beforeNeed, afterNeed := *request.Approval.Need, *after.Approval.Need
			if afterNeed.Route != ask.RouteHuman || afterNeed.Delegate != "" {
				t.Fatalf("owner route not synchronized: %+v", afterNeed)
			}
			beforeNeed.Route, beforeNeed.Delegate = afterNeed.Route, afterNeed.Delegate
			beforeNeed.RequestRoute = nil
			afterNeed.RequestRoute = nil
			beforeNeed.OwnerNoticePending = false
			afterNeed.OwnerNoticePending = false
			beforeJSON, _ := json.Marshal(beforeNeed)
			afterJSON, _ := json.Marshal(afterNeed)
			if string(beforeJSON) != string(afterJSON) {
				t.Fatalf("need changed: before=%+v after=%+v", beforeNeed, afterNeed)
			}
			records, err := loadDirectorRecords()
			if err != nil {
				t.Fatal(err)
			}
			if len(records) != 1 || records[0].RequestID != request.ID || records[0].Tool != DirectorForward {
				t.Fatalf("forward record: %+v", records)
			}
			if tc.calls > 0 && records[0].Note != tc.answer {
				t.Fatalf("model note=%q want=%q", records[0].Note, tc.answer)
			}
		})
	}
}

func TestDirectorStewardWithoutDelegationForwardsWithoutModelCall(t *testing.T) {
	directorTestRoom(t, "peer-profile@contact", "work")
	directorTestDelegation(t)
	cfg, err := loadDirectorConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Identity = "genie"
	request := raiseDirectorNeed(t, ask.NeedSpec{Kind: ask.NeedInfo, Title: "Which cache?"})
	if err := os.Remove(filepath.Join(os.Getenv("BASHY_ASK_DIR"), "delegation.json")); err != nil {
		t.Fatal(err)
	}
	oldModel, oldResume := directorRunModel, directorResumeHarness
	t.Cleanup(func() { directorRunModel, directorResumeHarness = oldModel, oldResume })
	directorRunModel = func(context.Context, string, string) (string, error) {
		t.Fatal("steward without delegation called the model")
		return "", nil
	}
	directorResumeHarness = func(context.Context, string, directorHarnessTurn, string) error {
		t.Fatal("forward resumed the harness")
		return nil
	}
	got, err := answerDirectorRequests(t.Context(), cfg, directorHarnessTurn{}, nil, "room", "peer")
	if err != nil {
		t.Fatal(err)
	}
	after, err := ask.Find(request.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, decided := ask.LoadDecision(request.ID); decided || after.Approval.Need.CurrentLink == "steward" || got.ModelCalls != 0 {
		t.Fatalf("request=%+v decided=%v model_calls=%d", after, decided, got.ModelCalls)
	}
	records, err := loadDirectorRecords()
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].RequestID != request.ID || records[0].Tool != DirectorForward ||
		!strings.Contains(records[0].Note, "delegation") || !strings.Contains(records[0].Note, directorDefaultDelegationCommand) {
		t.Fatalf("forward note: %+v", records)
	}
}

func TestDirectorRejectsAmbiguousDecisionObjects(t *testing.T) {
	for _, text := range []string{
		`null`, `[]`, `{}`, `{"verdict":"allow"}`, `{"verdict":"allow","reason":null}`,
		`{"verdict":"allow","reason":" "}`, `{"verdict":"ALLOW","reason":"OK"}`,
		`{"verdict":"allow if safe","reason":"OK"}`,
		`{"verdict":"deny","verdict":"allow","reason":"OK"}`,
		`{"verdict":"allow","reason":"OK","uncertain":true}`,
		`{"verdict":"allow","reason":"OK"} {"verdict":"deny","reason":"No"}`,
		"```json\n{\"verdict\":\"allow\",\"reason\":\"OK\"}\n```",
	} {
		if d, ok := parseDirectorDecision(text); ok || d.Verdict != "" {
			t.Errorf("accepted %q: %+v", text, d)
		}
	}
}

// Guard the sole conversion point, so a future fallback cannot silently approve.
func TestDirectorOnlyParserProducesVerdicts(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "director.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	allows, denies, decides := 0, 0, 0
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		ast.Inspect(fn, func(n ast.Node) bool {
			selector, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkg, ok := selector.X.(*ast.Ident)
			if !ok || pkg.Name != "ask" {
				return true
			}
			switch selector.Sel.Name {
			case "VerdictAllow", "VerdictDeny":
				if fn.Name.Name != "parseDirectorDecision" {
					t.Errorf("verdict outside parser in %s", fn.Name.Name)
				}
				if selector.Sel.Name == "VerdictAllow" {
					allows++
				} else {
					denies++
				}
			case "Decide":
				decides++
			}
			return true
		})
	}
	if allows != 1 || denies != 1 || decides != 1 {
		t.Fatalf("allow=%d deny=%d decide=%d", allows, denies, decides)
	}
}
