package kb_test

// Contract cases for story c6bc7a418b40 (part 2) — at the end of a story,
// offer once to confirm the kb pages that were opened and helped (from
// reads.jsonl); nothing is confirmed by itself, and only a person's
// confirmation counts as a person's.
// The prose contract lives in bashy at shapeware/kb/confirm-offer.md.

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/kb"
)

func writeConfirmPage(t *testing.T, store *kb.Store, p *kb.Page) {
	t.Helper()
	if err := store.Write(p, "add"); err != nil {
		t.Fatalf("write %s: %v", p.Slug, err)
	}
}

func appendRawReadLine(t *testing.T, dir string, rec map[string]any) {
	t.Helper()
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, "reads.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
}

func TestConfirmOfferC01OpenedAndHelpedSelection(t *testing.T) {
	root := isolate(t)
	repoRoot := filepath.Join(root, "repo")
	repoKB := filepath.Join(repoRoot, kb.RepoSub)
	hostKB := filepath.Join(root, "host-kb")
	if err := os.MkdirAll(filepath.Join(repoRoot, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	repoStore := kb.OpenRepo(repoKB)
	hostStore := kb.Open(hostKB)

	// 1. Live candidate in repo store — opened during the story -> SHOULD be offered.
	writeConfirmPage(t, repoStore, &kb.Page{
		Slug: "repo-helped", Type: kb.TypeLesson, Title: "Repo lesson that helped",
		Description: "WHEN working in this repo", Status: kb.StatusCandidate, Body: "Use the fast flag.",
	})
	// 2. Live candidate in host store — opened during the story -> SHOULD be offered.
	writeConfirmPage(t, hostStore, &kb.Page{
		Slug: "host-helped", Type: kb.TypeGotcha, Title: "Host gotcha that helped",
		Description: "WHEN building on this Mac", Status: kb.StatusCandidate, Body: "Set GOMAXPROCS=4.",
	})
	// 3. Unopened candidate -> MUST NOT be offered.
	writeConfirmPage(t, repoStore, &kb.Page{
		Slug: "never-opened", Type: kb.TypeLesson, Title: "Never opened",
		Description: "WHEN something else", Status: kb.StatusCandidate, Body: "Unused.",
	})
	// 4. Opened BEFORE the story started -> MUST NOT be offered.
	writeConfirmPage(t, repoStore, &kb.Page{
		Slug: "opened-before", Type: kb.TypeLesson, Title: "Opened before story",
		Description: "WHEN earlier", Status: kb.StatusCandidate, Body: "Old open.",
	})
	// 5. Opened during story, then marked helped=false -> MUST NOT be offered.
	writeConfirmPage(t, repoStore, &kb.Page{
		Slug: "not-helpful", Type: kb.TypeLesson, Title: "Did not help",
		Description: "WHEN misleading", Status: kb.StatusCandidate, Body: "Wrong lead.",
	})
	// 6. Already confirmed by a person -> MUST NOT be offered.
	writeConfirmPage(t, repoStore, &kb.Page{
		Slug: "already-confirmed", Type: kb.TypeLesson, Title: "Already confirmed",
		Description: "WHEN confirmed", Status: kb.StatusCandidate, Body: "Solid.",
	})
	t.Setenv(ask.PersonProofEnv, "")
	if _, err := kb.ConfirmPage(repoStore, "already-confirmed"); err != nil {
		t.Fatalf("ConfirmPage: %v", err)
	}
	// 7. Superseded page -> MUST NOT be offered.
	writeConfirmPage(t, repoStore, &kb.Page{
		Slug: "superseded-page", Type: kb.TypeLesson, Title: "Old way",
		Description: "WHEN old", Status: kb.StatusSuperseded, Body: "Replaced.",
	})
	// 8. Forgotten page -> MUST NOT be offered.
	writeConfirmPage(t, repoStore, &kb.Page{
		Slug: "forgotten-page", Type: kb.TypeLesson, Title: "Forgotten",
		Description: "WHEN forgotten", Status: kb.StatusCandidate, Body: "Gone.",
	})
	mustRun(t, repoKB, "forget", "forgotten-page", "--reason", "obsolete")
	// 9. Approval rule page -> MUST NOT be offered even if present in reads.jsonl.
	writeConfirmPage(t, hostStore, &kb.Page{
		Slug: "approval-rule-xyz", Type: kb.TypeRule, RuleKey: strings.Repeat("d", 64),
		Title: "Approve rm", Status: kb.StatusCandidate, Body: "no: do not delete",
	})

	storyStart := time.Now().UTC().Add(-2 * time.Minute)
	// Pre-story open (10 minutes before storyStart).
	appendRawReadLine(t, repoKB, map[string]any{
		"op": "open", "slug": "opened-before", "at": storyStart.Add(-10 * time.Minute),
	})
	// Opens during story via kb show (and raw line for rule to prove filter).
	mustRun(t, repoKB, "show", "repo-helped")
	mustRun(t, hostKB, "show", "host-helped")
	mustRun(t, repoKB, "show", "not-helpful")
	repoStore.RecordOpenFeedback("not-helpful", false)
	mustRun(t, repoKB, "show", "already-confirmed")
	mustRun(t, repoKB, "show", "superseded-page")
	appendRawReadLine(t, repoKB, map[string]any{
		"op": "open", "slug": "forgotten-page", "at": time.Now().UTC(),
	})
	appendRawReadLine(t, hostKB, map[string]any{
		"op": "open", "slug": "approval-rule-xyz", "at": time.Now().UTC(),
	})

	cands := kb.CollectConfirmCandidates(kb.StoryConfirmOptions{
		StoryID: "story-1",
		Since:   storyStart,
		RepoDir: repoRoot,
		HostDir: hostKB,
	})
	if len(cands) != 2 {
		t.Fatalf("got %d candidates (%+v), want 2 (repo-helped, host-helped)", len(cands), cands)
	}
	if cands[0].Page.Slug != "repo-helped" || cands[0].Ring != "repo" || cands[0].ConfirmCmd != "bashy kb confirm repo-helped" {
		t.Fatalf("cand[0] = %+v, want repo-helped (repo)", cands[0])
	}
	if cands[1].Page.Slug != "host-helped" || cands[1].Ring != "host" || cands[1].ConfirmCmd != "bashy kb --user confirm host-helped" {
		t.Fatalf("cand[1] = %+v, want host-helped (host)", cands[1])
	}
}

func TestConfirmOfferC02OfferedOnceAndActivationUntouched(t *testing.T) {
	root := isolate(t)
	dir := filepath.Join(root, "host-kb")
	store := kb.Open(dir)
	writeConfirmPage(t, store, &kb.Page{
		Slug: "once-page", Type: kb.TypeLesson, Title: "Offer me once",
		Description: "WHEN testing offer once", Status: kb.StatusCandidate, Body: "Initial body.",
	})
	storyStart := time.Now().UTC().Add(-1 * time.Minute)
	// Open the same page three times during story 1.
	mustRun(t, dir, "show", "once-page")
	mustRun(t, dir, "show", "once-page")
	mustRun(t, dir, "show", "once-page")

	beforeUse := store.UseHistory()["once-page"]
	beforeObs := store.ObservedFrom()
	if beforeUse == nil || beforeUse.N != 3 {
		t.Fatalf("expected 3 opens before offer, got %+v", beforeUse)
	}

	var out bytes.Buffer
	res1 := kb.OfferStoryConfirm(kb.StoryConfirmOptions{
		StoryID: "story-1",
		Since:   storyStart,
		HostDir: dir,
		Out:     &out,
	})
	if len(res1.Offered) != 1 || res1.Offered[0].Page.Slug != "once-page" {
		t.Fatalf("first offer = %+v, want once-page", res1.Offered)
	}
	if len(res1.Confirmed) != 0 {
		t.Fatalf("non-interactive offer must not confirm anything: %+v", res1.Confirmed)
	}

	// Offering again for the same story must produce nothing.
	out.Reset()
	res2 := kb.OfferStoryConfirm(kb.StoryConfirmOptions{
		StoryID: "story-1",
		Since:   storyStart,
		HostDir: dir,
		Out:     &out,
	})
	if len(res2.Offered) != 0 || out.Len() != 0 {
		t.Fatalf("second offer for same story should be empty, got offered=%d out=%q", len(res2.Offered), out.String())
	}

	// Opening the same unchanged page in a later story must NOT nag again.
	story2Start := time.Now().UTC()
	mustRun(t, dir, "show", "once-page")
	res3 := kb.OfferStoryConfirm(kb.StoryConfirmOptions{
		StoryID: "story-2",
		Since:   story2Start,
		HostDir: dir,
		Out:     &out,
	})
	if len(res3.Offered) != 0 || out.Len() != 0 {
		t.Fatalf("unchanged page should not be re-offered in story-2, got offered=%d out=%q", len(res3.Offered), out.String())
	}

	// UseHistory must ignore op:"offer" records (4 opens total: 3 + 1).
	afterUse := store.UseHistory()["once-page"]
	if afterUse == nil || afterUse.N != 4 {
		t.Fatalf("UseHistory counted offer records: got N=%v, want 4", afterUse)
	}
	if !store.ObservedFrom().Equal(beforeObs) {
		t.Fatalf("ObservedFrom shifted after offer: got %v, want %v", store.ObservedFrom(), beforeObs)
	}

	// Updating the page text and opening it again in story 3 permits one fresh offer.
	mustRun(t, dir, "update", "once-page", "--body", "Revised body with better steps.")
	story3Start := time.Now().UTC()
	mustRun(t, dir, "show", "once-page")
	res4 := kb.OfferStoryConfirm(kb.StoryConfirmOptions{
		StoryID: "story-3",
		Since:   story3Start,
		HostDir: dir,
		Out:     &out,
	})
	if len(res4.Offered) != 1 || res4.Offered[0].Page.Slug != "once-page" {
		t.Fatalf("updated page opened in story-3 should be offered once, got %+v", res4.Offered)
	}
}

func TestConfirmOfferC03NothingConfirmedByItself(t *testing.T) {
	root := isolate(t)
	dir := filepath.Join(root, "host-kb")
	store := kb.Open(dir)
	t.Setenv(ask.PersonProofEnv, "")

	for _, tc := range []struct {
		slug        string
		interactive bool
		input       string
	}{
		{"non-interactive", false, "y\n"},
		{"default-empty", true, "\n"},
		{"explicit-no", true, "n\n"},
		{"eof-input", true, ""},
	} {
		writeConfirmPage(t, store, &kb.Page{
			Slug: tc.slug, Type: kb.TypeLesson, Title: "Title " + tc.slug,
			Description: "WHEN " + tc.slug, Status: kb.StatusCandidate, Body: "Body.",
		})
		start := time.Now().UTC().Add(-time.Second)
		mustRun(t, dir, "show", tc.slug)
		var out bytes.Buffer
		res := kb.OfferStoryConfirm(kb.StoryConfirmOptions{
			StoryID:     "story-" + tc.slug,
			Since:       start,
			HostDir:     dir,
			Interactive: tc.interactive,
			In:          strings.NewReader(tc.input),
			Out:         &out,
		})
		if len(res.Offered) != 1 {
			t.Fatalf("%s: expected 1 offered page, got %d", tc.slug, len(res.Offered))
		}
		if len(res.Confirmed) != 0 {
			t.Fatalf("%s: confirmed %v unexpectedly", tc.slug, res.Confirmed)
		}
		p, err := store.Load(tc.slug)
		if err != nil {
			t.Fatal(err)
		}
		if p.Status != kb.StatusCandidate || kb.Confirmed(p) {
			t.Fatalf("%s: page mutated to status=%s confirmed=%v", tc.slug, p.Status, kb.Confirmed(p))
		}
	}

	// Multi-page selective confirmation: pick only one slug by name.
	writeConfirmPage(t, store, &kb.Page{
		Slug: "pick-alpha", Type: kb.TypeLesson, Title: "Alpha",
		Description: "WHEN alpha", Status: kb.StatusCandidate, Body: "Alpha body.",
	})
	writeConfirmPage(t, store, &kb.Page{
		Slug: "pick-beta", Type: kb.TypeLesson, Title: "Beta",
		Description: "WHEN beta", Status: kb.StatusCandidate, Body: "Beta body.",
	})
	start := time.Now().UTC().Add(-time.Second)
	mustRun(t, dir, "show", "pick-alpha")
	mustRun(t, dir, "show", "pick-beta")
	var out bytes.Buffer
	res := kb.OfferStoryConfirm(kb.StoryConfirmOptions{
		StoryID:     "story-select",
		Since:       start,
		HostDir:     dir,
		Interactive: true,
		In:          strings.NewReader("pick-alpha\n"),
		Out:         &out,
	})
	if len(res.Confirmed) != 1 || res.Confirmed[0] != "pick-alpha" {
		t.Fatalf("selective confirm = %v, want [pick-alpha]", res.Confirmed)
	}
	pa, _ := store.Load("pick-alpha")
	pb, _ := store.Load("pick-beta")
	if !kb.Confirmed(pa) || kb.Confirmed(pb) {
		t.Fatalf("selective confirm state: alpha=%v beta=%v, want true/false", kb.Confirmed(pa), kb.Confirmed(pb))
	}
}

func TestConfirmOfferC04OnlyPersonConfirmationCounts(t *testing.T) {
	root := isolate(t)
	dir := filepath.Join(root, "host-kb")
	store := kb.Open(dir)

	// 1. Agent / non-person (BASHY_ASK_PERSON_PROOF=none): even with Interactive=true
	//    and "y\n" on stdin, NOTHING is confirmed as a person's.
	writeConfirmPage(t, store, &kb.Page{
		Slug: "agent-cannot-confirm", Type: kb.TypeLesson, Title: "Agent closed story",
		Description: "WHEN agent closes", Status: kb.StatusCandidate, Body: "Needs human review.",
	})
	start := time.Now().UTC().Add(-time.Second)
	mustRun(t, dir, "show", "agent-cannot-confirm")

	t.Setenv(ask.PersonProofEnv, "none")
	var out bytes.Buffer
	res := kb.OfferStoryConfirm(kb.StoryConfirmOptions{
		StoryID:     "story-agent",
		Since:       start,
		HostDir:     dir,
		Interactive: true,
		In:          strings.NewReader("y\n"),
		Out:         &out,
	})
	if res.PersonOK || len(res.Confirmed) != 0 {
		t.Fatalf("non-person must not confirm: res=%+v", res)
	}
	if !strings.Contains(out.String(), "only a person can confirm") || !strings.Contains(out.String(), "bashy kb --user confirm agent-cannot-confirm") {
		t.Fatalf("non-person offer output missing guidance:\n%s", out.String())
	}
	p, _ := store.Load("agent-cannot-confirm")
	if p.Status != kb.StatusCandidate || kb.Confirmed(p) || strings.HasPrefix(p.Evidence, "person ") {
		t.Fatalf("non-person mutated page: status=%q evidence=%q confirmed=%v", p.Status, p.Evidence, kb.Confirmed(p))
	}
	// Direct ConfirmPage call under non-person is also refused.
	if _, err := kb.ConfirmPage(store, "agent-cannot-confirm"); err == nil {
		t.Fatal("ConfirmPage succeeded under non-person, want error")
	}

	// 2. Proven person answering "y" confirms the page cleanly.
	writeConfirmPage(t, store, &kb.Page{
		Slug: "person-can-confirm", Type: kb.TypeLesson, Title: "Person closed story",
		Description: "WHEN person closes", Status: kb.StatusCandidate, Body: "Verified by human.",
	})
	start2 := time.Now().UTC().Add(-time.Second)
	mustRun(t, dir, "show", "person-can-confirm")

	t.Setenv(ask.PersonProofEnv, "")
	out.Reset()
	res2 := kb.OfferStoryConfirm(kb.StoryConfirmOptions{
		StoryID:     "story-person",
		Since:       start2,
		HostDir:     dir,
		Interactive: true,
		In:          strings.NewReader("y\n"),
		Out:         &out,
	})
	if !res2.PersonOK || len(res2.Confirmed) != 1 || res2.Confirmed[0] != "person-can-confirm" {
		t.Fatalf("person confirm failed: res=%+v out=%q", res2, out.String())
	}
	p2, _ := store.Load("person-can-confirm")
	if p2.Status != kb.StatusValidated || !kb.Confirmed(p2) || !strings.HasPrefix(p2.Evidence, "person sha256:") {
		t.Fatalf("person confirmed page = status:%q evidence:%q confirmed:%v", p2.Status, p2.Evidence, kb.Confirmed(p2))
	}
}

type reviewChangingReader struct {
	change func()
	done   bool
}

func (r *reviewChangingReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, io.EOF
	}
	r.done = true
	r.change()
	return copy(p, []byte("y\n")), nil
}

func TestReviewOfferRejectsChangedText(t *testing.T) {
	store := kb.Open(t.TempDir())
	old := kb.PersonCheck
	kb.PersonCheck = func() error { return nil }
	defer func() { kb.PersonCheck = old }()
	page := &kb.Page{Slug: "fixture", Type: kb.TypeLesson, Title: "Synthetic lesson", Description: "WHEN testing", Body: "Original reviewed text", Status: kb.StatusCandidate}
	if err := store.Write(page, "add"); err != nil {
		t.Fatal(err)
	}
	store.RecordOpen(page.Slug)
	in := &reviewChangingReader{change: func() {
		p, err := store.Load(page.Slug)
		if err != nil {
			t.Fatal(err)
		}
		p.Body = "Different text never offered"
		if err := store.Write(p, "update"); err != nil {
			t.Fatal(err)
		}
	}}
	var out bytes.Buffer
	result := kb.OfferStoryConfirm(kb.StoryConfirmOptions{
		StoryID:     "fixture-story",
		Since:       time.Now().Add(-time.Minute),
		Stores:      []kb.ConfirmStore{{Ring: "dir", Store: store}},
		Interactive: true,
		In:          in,
		Out:         &out,
	})
	if len(result.Offered) != 1 {
		t.Fatalf("fixture not offered: %+v", result)
	}
	p, err := store.Load(page.Slug)
	if err != nil {
		t.Fatal(err)
	}
	if kb.Confirmed(p) {
		t.Fatalf("changed, unoffered body received person confirmation: body=%q confirmed=%v", p.Body, result.Confirmed)
	}
	if !strings.Contains(out.String(), "was not confirmed") {
		t.Fatalf("expected plain explanation when page text changed, got:\n%s", out.String())
	}
}

func TestConfirmOfferC04ShownTextAndEligibilityRechecked(t *testing.T) {
	root := isolate(t)
	t.Setenv(ask.PersonProofEnv, "")

	t.Run("removed", func(t *testing.T) {
		store := kb.Open(filepath.Join(root, "removed-kb"))
		page := &kb.Page{Slug: "gone-page", Type: kb.TypeLesson, Title: "Gone", Description: "WHEN testing removal", Body: "Initial text", Status: kb.StatusCandidate}
		writeConfirmPage(t, store, page)
		store.RecordOpen(page.Slug)
		in := &reviewChangingReader{change: func() {
			if err := os.Remove(store.PagePath(page.Slug)); err != nil {
				t.Fatal(err)
			}
		}}
		var out bytes.Buffer
		res := kb.OfferStoryConfirm(kb.StoryConfirmOptions{
			StoryID: "story-removed", Since: time.Now().Add(-time.Minute),
			Stores: []kb.ConfirmStore{{Ring: "dir", Store: store}}, Interactive: true, In: in, Out: &out,
		})
		if len(res.Offered) != 1 || len(res.Confirmed) != 0 {
			t.Fatalf("removed page result = %+v", res)
		}
		if _, err := os.Stat(store.PagePath(page.Slug)); !os.IsNotExist(err) {
			t.Fatalf("removed page was recreated: err=%v", err)
		}
		if !strings.Contains(out.String(), "was not confirmed") || !strings.Contains(out.String(), "removed") {
			t.Fatalf("expected plain removal notice, got:\n%s", out.String())
		}
	})

	t.Run("turned-into-rule", func(t *testing.T) {
		store := kb.Open(filepath.Join(root, "rule-kb"))
		page := &kb.Page{Slug: "became-rule", Type: kb.TypeLesson, Title: "Same title", Description: "WHEN same", Body: "Same body", Status: kb.StatusCandidate}
		writeConfirmPage(t, store, page)
		store.RecordOpen(page.Slug)
		in := &reviewChangingReader{change: func() {
			p, err := store.Load(page.Slug)
			if err != nil {
				t.Fatal(err)
			}
			p.Type = kb.TypeRule
			p.RuleKey = strings.Repeat("f", 64)
			if err := store.Write(p, "approval-rule"); err != nil {
				t.Fatal(err)
			}
		}}
		var out bytes.Buffer
		res := kb.OfferStoryConfirm(kb.StoryConfirmOptions{
			StoryID: "story-rule", Since: time.Now().Add(-time.Minute),
			Stores: []kb.ConfirmStore{{Ring: "dir", Store: store}}, Interactive: true, In: in, Out: &out,
		})
		if len(res.Offered) != 1 || len(res.Confirmed) != 0 {
			t.Fatalf("rule page result = %+v", res)
		}
		p, err := store.Load(page.Slug)
		if err != nil {
			t.Fatal(err)
		}
		if kb.Confirmed(p) || p.Status != kb.StatusCandidate {
			t.Fatalf("page turned into rule was confirmed: status=%s confirmed=%v", p.Status, kb.Confirmed(p))
		}
		if !strings.Contains(out.String(), "was not confirmed") || !strings.Contains(out.String(), "approval rule") {
			t.Fatalf("expected plain rule notice, got:\n%s", out.String())
		}
	})

	t.Run("forgotten", func(t *testing.T) {
		store := kb.Open(filepath.Join(root, "forgotten-kb"))
		page := &kb.Page{Slug: "became-forgotten", Type: kb.TypeLesson, Title: "Same title", Description: "WHEN same", Body: "Same body", Status: kb.StatusCandidate}
		writeConfirmPage(t, store, page)
		store.RecordOpen(page.Slug)
		in := &reviewChangingReader{change: func() {
			p, err := store.Load(page.Slug)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.Forget(p, "obsolete", time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
		}}
		var out bytes.Buffer
		res := kb.OfferStoryConfirm(kb.StoryConfirmOptions{
			StoryID: "story-forgotten", Since: time.Now().Add(-time.Minute),
			Stores: []kb.ConfirmStore{{Ring: "dir", Store: store}}, Interactive: true, In: in, Out: &out,
		})
		if len(res.Offered) != 1 || len(res.Confirmed) != 0 {
			t.Fatalf("forgotten page result = %+v", res)
		}
		p, err := store.Load(page.Slug)
		if err != nil {
			t.Fatal(err)
		}
		if kb.Confirmed(p) || p.Status != kb.StatusCandidate {
			t.Fatalf("forgotten page was confirmed: status=%s confirmed=%v", p.Status, kb.Confirmed(p))
		}
		if !strings.Contains(out.String(), "was not confirmed") {
			t.Fatalf("expected plain inactive notice, got:\n%s", out.String())
		}
	})
}
