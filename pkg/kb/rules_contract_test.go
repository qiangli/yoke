package kb_test

// Contract cases for story c6bc7a418b40 (part 1) — approval-rule pages
// (type: rule or rule_key) stay out of kb search, list, doctor and agent
// context while `kb show` still displays them and says what they are, and
// existing rule readers keep working without deleting any file.
// The prose contract lives in bashy at shapeware/kb/rules.md.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/qiangli/yoke/mcp"
	"github.com/qiangli/yoke/pkg/kb"
	"github.com/qiangli/yoke/pkg/recall"
)

func seedRulesStore(t *testing.T, dir string) (keyFull, slugFull, slugTypeOnly, slugKeyOnly, slugKnowledge string) {
	t.Helper()
	keyFull = strings.Repeat("b", 64)
	slugFull = "approval-rule-" + keyFull
	slugTypeOnly = "legacy-approval-rule"
	slugKeyOnly = "keyed-approval-rule"
	slugKnowledge = "deploy-checklist"

	store := kb.Open(dir)
	// 1. Standard approval rule (type: rule + rule_key), missing description,
	//    unlinked candidate, dangling [[missing-ref]] link — would trigger
	//    multiple doctor warnings if treated as knowledge.
	if err := store.Write(&kb.Page{
		Slug:        slugFull,
		Type:        kb.TypeRule,
		RuleKey:     keyFull,
		RuleVerdict: "allow",
		Title:       "Allow deploy checklist command on prod",
		Status:      kb.StatusValidated,
		Body:        "yes: owner approved deploy checklist\n\nSee [[nonexistent-target]].\n",
	}, "approval-rule"); err != nil {
		t.Fatal(err)
	}
	// 2. type: rule page without rule_key.
	if err := store.Write(&kb.Page{
		Slug:   slugTypeOnly,
		Type:   kb.TypeRule,
		Title:  "Legacy rule for deploy checklist",
		Status: kb.StatusCandidate,
		Body:   "no: legacy rule denies deploy checklist\n",
	}, "approval-rule"); err != nil {
		t.Fatal(err)
	}
	// 3. Page carrying rule_key with a non-rule type.
	if err := store.Write(&kb.Page{
		Slug:    slugKeyOnly,
		Type:    kb.TypeFact,
		RuleKey: "approve:deploy-checklist",
		Title:   "Keyed approval rule for deploy checklist",
		Status:  kb.StatusValidated,
		Body:    "allow deploy checklist\n",
	}, "approval-rule"); err != nil {
		t.Fatal(err)
	}
	// 4. Genuine knowledge page matching the same query terms.
	if err := store.Write(&kb.Page{
		Slug:        slugKnowledge,
		Type:        kb.TypeRunbook,
		Title:       "Deploy checklist",
		Description: "WHEN running the deploy checklist before a release",
		Tags:        []string{"deploy", "checklist"},
		Status:      kb.StatusValidated,
		Body:        "Run the release tests before shipping.\n",
	}, "add"); err != nil {
		t.Fatal(err)
	}
	return
}

func TestRulesR01HiddenFromSearchDiagnoseAndMCP(t *testing.T) {
	root := isolate(t)
	dir := filepath.Join(root, "host-kb")
	_, slugFull, slugTypeOnly, slugKeyOnly, slugKnowledge := seedRulesStore(t, dir)

	// Text search (lexical, auto, --all, --why).
	for _, args := range [][]string{
		{"search", "deploy", "checklist", "--mode", "lexical", "--k", "10"},
		{"search", "deploy", "checklist", "--mode", "auto", "--k", "10"},
		{"search", "deploy", "checklist", "--mode", "lexical", "--all", "--why", "--k", "10"},
		{"search", "--mode", "lexical", "--k", "10"},
	} {
		out := mustRun(t, dir, args...)
		for _, hidden := range []string{slugFull, slugTypeOnly, slugKeyOnly} {
			if strings.Contains(out, hidden) {
				t.Errorf("kb %s leaked approval rule %s:\n%s", strings.Join(args, " "), hidden, out)
			}
		}
		if !strings.Contains(out, slugKnowledge) {
			t.Errorf("kb %s missing real knowledge page %s:\n%s", strings.Join(args, " "), slugKnowledge, out)
		}
	}

	// JSON search and Diagnose counts (Total must count only knowledge pages).
	out := mustRun(t, dir, "search", "unmatchedtermxyz", "--mode", "lexical", "--json")
	var env struct {
		Pages  []struct{ Slug string } `json:"pages"`
		Report struct {
			Total    int `json:"total"`
			Eligible int `json:"eligible"`
		} `json:"report"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("parse search --json: %v\n%s", err, out)
	}
	if len(env.Pages) != 0 {
		t.Fatalf("expected 0 hits, got %+v", env.Pages)
	}
	if env.Report.Total != 1 || env.Report.Eligible != 1 {
		t.Fatalf("diagnose counts = total:%d eligible:%d, want 1/1 (approval rules excluded)", env.Report.Total, env.Report.Eligible)
	}

	// Real MCP kb_search call over in-memory transport.
	server, err := mcp.BuildServer("kb-rules-test", "0.0.1", mcp.Options{
		Registered: func() []mcp.RegisteredCommand { return []mcp.RegisteredCommand{kb.MCPSearchCommand()} },
	})
	if err != nil {
		t.Fatalf("BuildServer: %v", err)
	}
	cTrans, sTrans := mcpsdk.NewInMemoryTransports()
	ctx := context.Background()
	ss, err := server.Connect(ctx, sTrans, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "0.0.1"}, nil)
	cs, err := client.Connect(ctx, cTrans, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	res, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{
		Name: "kb_search",
		Arguments: map[string]any{
			"query": "deploy checklist",
			"dir":   dir,
			"mode":  "lexical",
			"k":     10,
		},
	})
	if err != nil {
		t.Fatalf("MCP kb_search: %v", err)
	}
	if res.IsError || len(res.Content) == 0 {
		t.Fatalf("MCP kb_search failed: %+v", res)
	}
	tc, ok := res.Content[0].(*mcpsdk.TextContent)
	if !ok {
		t.Fatalf("unexpected MCP content type %T", res.Content[0])
	}
	for _, hidden := range []string{slugFull, slugTypeOnly, slugKeyOnly} {
		if strings.Contains(tc.Text, hidden) {
			t.Errorf("MCP kb_search leaked approval rule %s:\n%s", hidden, tc.Text)
		}
	}
	if !strings.Contains(tc.Text, slugKnowledge) {
		t.Errorf("MCP kb_search missing knowledge page %s:\n%s", slugKnowledge, tc.Text)
	}
}

func TestRulesR02HiddenFromListAndIndex(t *testing.T) {
	root := isolate(t)
	dir := filepath.Join(root, "host-kb")
	_, slugFull, slugTypeOnly, slugKeyOnly, slugKnowledge := seedRulesStore(t, dir)

	// kb list (text)
	listText := mustRun(t, dir, "list")
	for _, hidden := range []string{slugFull, slugTypeOnly, slugKeyOnly} {
		if strings.Contains(listText, hidden) {
			t.Errorf("kb list leaked approval rule %s:\n%s", hidden, listText)
		}
	}
	if !strings.Contains(listText, slugKnowledge) {
		t.Errorf("kb list missing knowledge page %s:\n%s", slugKnowledge, listText)
	}

	// kb list --json
	listJSON := mustRun(t, dir, "list", "--json")
	var env struct {
		Pages []struct{ Slug string } `json:"pages"`
	}
	if err := json.Unmarshal([]byte(listJSON), &env); err != nil {
		t.Fatalf("parse list --json: %v\n%s", err, listJSON)
	}
	if len(env.Pages) != 1 || env.Pages[0].Slug != slugKnowledge {
		t.Fatalf("kb list --json pages = %+v, want only %s", env.Pages, slugKnowledge)
	}

	// index.md
	mustRun(t, dir, "index")
	idxBytes, err := os.ReadFile(filepath.Join(dir, "index.md"))
	if err != nil {
		t.Fatal(err)
	}
	idx := string(idxBytes)
	for _, hidden := range []string{slugFull, slugTypeOnly, slugKeyOnly} {
		if strings.Contains(idx, hidden) {
			t.Errorf("index.md leaked approval rule %s:\n%s", hidden, idx)
		}
	}
	if !strings.Contains(idx, slugKnowledge) || !strings.Contains(idx, "1 page(s)") {
		t.Errorf("index.md should list only the 1 knowledge page:\n%s", idx)
	}
}

func TestRulesR03HiddenFromDoctorAndReconcile(t *testing.T) {
	root := isolate(t)
	dir := filepath.Join(root, "host-kb")
	_, slugFull, slugTypeOnly, slugKeyOnly, _ := seedRulesStore(t, dir)

	// kb doctor --json must be completely clean despite all 3 rule pages
	// having missing descriptions, dangling links, and unlinked candidates.
	docJSON := mustRun(t, dir, "doctor", "--json")
	var rep kb.DoctorReport
	if err := json.Unmarshal([]byte(docJSON), &rep); err != nil {
		t.Fatalf("parse doctor --json: %v\n%s", err, docJSON)
	}
	if !rep.Clean() {
		t.Fatalf("kb doctor reported issues from approval rules: %+v", rep)
	}
	docText := mustRun(t, dir, "doctor")
	if !strings.Contains(docText, "no issues found") {
		t.Fatalf("kb doctor text = %q, want no issues found", docText)
	}
	for _, hidden := range []string{slugFull, slugTypeOnly, slugKeyOnly} {
		if strings.Contains(docText, hidden) || strings.Contains(docJSON, hidden) {
			t.Errorf("kb doctor mentioned approval rule %s", hidden)
		}
	}

	// NearDuplicate / kb add must not be blocked by an approval rule with the same title.
	_, errOut, err := runKB(t, dir, "add",
		"--type", "lesson",
		"--title", "Allow deploy checklist command on prod",
		"--description", "WHEN deploying to prod using the checklist",
		"--body", "Documented prod deploy steps.",
	)
	if err != nil {
		t.Fatalf("kb add blocked by approval rule: %v\nstderr: %s", err, errOut)
	}
}

func TestRulesR04HiddenFromRecallAndAgentContext(t *testing.T) {
	root := isolate(t)
	dir := filepath.Join(root, "host-kb")
	_, slugFull, slugTypeOnly, slugKeyOnly, slugKnowledge := seedRulesStore(t, dir)

	// Add a link from the knowledge page to a rule page to verify multi-hop
	// walks never pull an approval rule into context either.
	store := kb.Open(dir)
	kp, err := store.Load(slugKnowledge)
	if err != nil {
		t.Fatal(err)
	}
	kp.Body += "\nRelated: [[" + slugFull + "]]\n"
	if err := store.Write(kp, "update"); err != nil {
		t.Fatal(err)
	}

	hostReader := recall.HostRing{Store: store, Path: dir}
	q := recall.Query{Text: "deploy checklist prod", K: 10, Hops: 2}

	rres := recall.Recall(q, hostReader)
	for _, h := range rres.Hits {
		for _, hidden := range []string{slugFull, slugTypeOnly, slugKeyOnly} {
			if strings.Contains(h.ID, hidden) {
				t.Errorf("recall.Recall leaked approval rule %s: %+v", hidden, h)
			}
		}
	}
	if len(rres.Hits) != 1 || rres.Hits[0].ID != "kb:"+slugKnowledge {
		t.Fatalf("recall.Recall hits = %+v, want only kb:%s", rres.Hits, slugKnowledge)
	}

	cres := recall.Context(q, hostReader)
	for _, b := range cres.Blocks {
		for _, hidden := range []string{slugFull, slugTypeOnly, slugKeyOnly} {
			if strings.Contains(b.Ref, hidden) {
				t.Errorf("recall.Context leaked approval rule %s: %+v", hidden, b)
			}
		}
	}
	if len(cres.Blocks) != 1 || cres.Blocks[0].Ref != "kb:"+slugKnowledge {
		t.Fatalf("recall.Context blocks = %+v, want only kb:%s", cres.Blocks, slugKnowledge)
	}

	t.Setenv(recall.EnvKnowledge, "on")
	preamble := recall.Preamble("deploy checklist prod", hostReader)
	for _, hidden := range []string{"(kb:" + slugFull + ")", "(kb:" + slugTypeOnly + ")", "(kb:" + slugKeyOnly + ")", "Allow deploy checklist command on prod", "Legacy rule for deploy checklist", "Keyed approval rule"} {
		if strings.Contains(preamble, hidden) {
			t.Errorf("recall.Preamble leaked approval rule %q:\n%s", hidden, preamble)
		}
	}
	if !strings.Contains(preamble, slugKnowledge) {
		t.Errorf("recall.Preamble missing knowledge page %s:\n%s", slugKnowledge, preamble)
	}
}

func TestRulesR05ShowStillDisplaysAndExplainsApprovalRules(t *testing.T) {
	root := isolate(t)
	dir := filepath.Join(root, "host-kb")
	keyFull, slugFull, slugTypeOnly, _, slugKnowledge := seedRulesStore(t, dir)

	// 1. Text mode by bare slug: stdout is the raw page, stderr says what it is.
	out, errOut, err := runKB(t, dir, "show", slugFull)
	if err != nil {
		t.Fatalf("kb show %s: %v\nstderr: %s", slugFull, err, errOut)
	}
	if !strings.HasPrefix(out, "---\n") || !strings.Contains(out, "rule_key: "+keyFull) {
		t.Fatalf("kb show stdout should remain raw page bytes, got:\n%s", out)
	}
	if !strings.Contains(errOut, "approval rule") || !strings.Contains(errOut, keyFull) {
		t.Fatalf("kb show stderr should say it is an approval rule with rule_key, got:\n%s", errOut)
	}

	// 2. Text mode for type: rule without rule_key.
	out2, errOut2, err := runKB(t, dir, "show", slugTypeOnly)
	if err != nil {
		t.Fatalf("kb show %s: %v", slugTypeOnly, err)
	}
	if !strings.HasPrefix(out2, "---\n") || !strings.Contains(errOut2, "approval rule") {
		t.Fatalf("kb show %s unexpected output: stdout=%q stderr=%q", slugTypeOnly, out2, errOut2)
	}

	// 3. JSON mode by bare slug and by kb:<slug> ref.
	for _, target := range []string{slugFull, "kb:" + slugFull} {
		jout, jerr, err := runKB(t, dir, "show", target, "--json")
		if err != nil {
			t.Fatalf("kb show %s --json: %v\nstderr: %s", target, err, jerr)
		}
		var env kb.ShowEnvelope
		if err := json.Unmarshal([]byte(jout), &env); err != nil {
			t.Fatalf("parse show --json for %s: %v\n%s", target, err, jout)
		}
		if env.Outcome != string(kb.OutcomeFound) || !env.ApprovalRule || env.RuleKey != keyFull || !strings.Contains(env.Note, "approval rule") {
			t.Fatalf("kb show %s --json = %+v, want found + approval_rule + rule_key + note", target, env)
		}
		if !strings.Contains(env.Content, "owner approved deploy checklist") {
			t.Fatalf("kb show %s --json content missing rule body: %q", target, env.Content)
		}
	}

	// 4. Showing an approval rule must NOT record an open in reads.jsonl.
	if hist := kb.Open(dir).UseHistory(); hist[slugFull] != nil || hist[slugTypeOnly] != nil {
		t.Fatalf("showing approval rules recorded opens in reads.jsonl: %+v", hist)
	}

	// 5. Ordinary knowledge page JSON must omit approval-rule fields.
	kout, _, err := runKB(t, dir, "show", slugKnowledge, "--json")
	if err != nil {
		t.Fatalf("kb show %s --json: %v", slugKnowledge, err)
	}
	if strings.Contains(kout, `"approval_rule"`) || strings.Contains(kout, `"rule_key"`) {
		t.Fatalf("ordinary page JSON should omit approval-rule fields:\n%s", kout)
	}
}

func TestRulesR06RuleReadersKeepWorkingAndNothingDeleted(t *testing.T) {
	root := isolate(t)
	dir := filepath.Join(root, "host-kb")
	keyFull, slugFull, slugTypeOnly, slugKeyOnly, _ := seedRulesStore(t, dir)

	// Run all knowledge read surfaces first.
	mustRun(t, dir, "search", "deploy", "--mode", "lexical")
	mustRun(t, dir, "list")
	mustRun(t, dir, "doctor")
	mustRun(t, dir, "index")

	// Every rule file is still on disk.
	store := kb.Open(dir)
	for _, slug := range []string{slugFull, slugTypeOnly, slugKeyOnly} {
		if _, err := os.Stat(store.PagePath(slug)); err != nil {
			t.Fatalf("rule page %s missing on disk: %v", slug, err)
		}
	}

	// kb.FindRule still resolves the validated rule.
	found, err := kb.FindRule("", keyFull)
	if err != nil || found == nil || found.Slug != slugFull {
		t.Fatalf("FindRule(%s) = (%+v, %v), want %s", keyFull, found, err, slugFull)
	}

	// kb.UpdateRule still creates and updates a new rule in the host store.
	newKey := strings.Repeat("c", 64)
	if err := kb.UpdateRule("", newKey, func(p *kb.Page, draft bool) (bool, error) {
		if !draft {
			t.Fatal("expected draft=true for new rule")
		}
		p.Title = "Allow widget check"
		p.Status = kb.StatusValidated
		p.Body = "yes: approved\n"
		return true, nil
	}); err != nil {
		t.Fatalf("UpdateRule: %v", err)
	}
	got, err := kb.FindRule("", newKey)
	if err != nil || got == nil || got.RuleKey != newKey {
		t.Fatalf("FindRule(%s) = (%+v, %v)", newKey, got, err)
	}
	// And the newly written rule is immediately hidden from kb list.
	if listOut := mustRun(t, dir, "list"); strings.Contains(listOut, newKey) {
		t.Fatalf("newly written approval rule leaked into kb list:\n%s", listOut)
	}
}

func TestReviewDoctorKeepsRuleLinkTargets(t *testing.T) {
	rule := &kb.Page{Slug: "approval-rule-fixture", Type: kb.TypeRule, Status: kb.StatusValidated, Title: "Synthetic rule"}
	page := &kb.Page{Slug: "lesson-fixture", Type: kb.TypeLesson, Status: kb.StatusValidated, Title: "Synthetic lesson", Body: "See [[kb:approval-rule-fixture]]."}
	rep := kb.Doctor([]*kb.Page{rule, page}, nil, nil, false)
	if len(rep.Dangling) != 0 {
		t.Fatalf("existing rule is reported dangling: %+v", rep.Dangling)
	}
}

func TestRulesR03DoctorKeepsRuleLinkTargetsFromKBAndTodo(t *testing.T) {
	root := isolate(t)
	repoRoot := filepath.Join(root, "repo")
	repoKB := filepath.Join(repoRoot, kb.RepoSub)
	repoTodo := filepath.Join(repoRoot, "docs", "todo")
	if err := os.MkdirAll(filepath.Join(repoRoot, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(repoTodo, 0o755); err != nil {
		t.Fatal(err)
	}

	store := kb.OpenRepo(repoKB)
	ruleSlug := "approval-rule-link-target"
	if err := store.Write(&kb.Page{
		Slug:        ruleSlug,
		Type:        kb.TypeRule,
		RuleKey:     strings.Repeat("e", 64),
		RuleVerdict: "allow",
		Title:       "Allow release check",
		Status:      kb.StatusCandidate,
		Body:        "yes: approved\n\nSee [[rule-only-missing-target]].\n",
	}, "approval-rule"); err != nil {
		t.Fatal(err)
	}
	if err := store.Write(&kb.Page{
		Slug:        "release-lesson",
		Type:        kb.TypeLesson,
		Title:       "Release lesson",
		Description: "WHEN checking release rules",
		Status:      kb.StatusValidated,
		Body:        "Policy lives at [[kb:" + ruleSlug + "]] and [[" + ruleSlug + "]].\n",
	}, "add"); err != nil {
		t.Fatal(err)
	}
	todoFile := filepath.Join(repoTodo, "abcd1234-review-rule.md")
	todoContent := "---\nid: abcd1234\ntitle: Review approval rule\nstatus: open\n---\n\nApplies to [[kb:" + ruleSlug + "]].\n"
	if err := os.WriteFile(todoFile, []byte(todoContent), 0o644); err != nil {
		t.Fatal(err)
	}

	// Direct kb.Doctor check with both kb and todo links to the rule.
	pages, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	todoNodes, err := kb.TodoNodesFromDir(repoTodo)
	if err != nil {
		t.Fatal(err)
	}
	directRep := kb.Doctor(pages, store, todoNodes, true)
	if !directRep.Clean() {
		t.Fatalf("kb.Doctor reported issues for valid rule targets: %+v", directRep)
	}

	// CLI `kb doctor --json` and `kb doctor` (text) check.
	docJSON := mustRun(t, repoKB, "doctor", "--json")
	var cliRep kb.DoctorReport
	if err := json.Unmarshal([]byte(docJSON), &cliRep); err != nil {
		t.Fatalf("parse doctor --json: %v\n%s", err, docJSON)
	}
	if !cliRep.Clean() {
		t.Fatalf("kb doctor --json reported issues for valid rule targets: %+v", cliRep)
	}
	docText := mustRun(t, repoKB, "doctor")
	if !strings.Contains(docText, "no issues found") {
		t.Fatalf("kb doctor text = %q, want no issues found", docText)
	}
	if strings.Contains(docText, ruleSlug) || strings.Contains(docJSON, ruleSlug) {
		t.Fatalf("kb doctor leaked rule page into report output: text=%q json=%q", docText, docJSON)
	}

	// A genuine dangling link from a todo still gets flagged.
	brokenTodo := filepath.Join(repoTodo, "ef567890-broken-link.md")
	brokenContent := "---\nid: ef567890\ntitle: Broken link todo\nstatus: open\n---\n\nSee [[kb:does-not-exist-rule]].\n"
	if err := os.WriteFile(brokenTodo, []byte(brokenContent), 0o644); err != nil {
		t.Fatal(err)
	}
	docJSON2 := mustRun(t, repoKB, "doctor", "--json")
	var cliRep2 kb.DoctorReport
	if err := json.Unmarshal([]byte(docJSON2), &cliRep2); err != nil {
		t.Fatalf("parse doctor --json 2: %v\n%s", err, docJSON2)
	}
	if len(cliRep2.Dangling) != 1 || cliRep2.Dangling[0].From != "todo:ef567890" || cliRep2.Dangling[0].Target != "kb:does-not-exist-rule" {
		t.Fatalf("expected only broken todo link dangling, got %+v", cliRep2.Dangling)
	}
}
