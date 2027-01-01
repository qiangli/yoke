package todo

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/kb"
)

func runTodoCLI(t *testing.T, repoRoot, stdin string, args ...string) (string, string, error) {
	t.Helper()
	cmd := NewTodoCmd()
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetArgs(append([]string{"--base-dir", repoRoot}, args...))
	err := cmd.Execute()
	return out.String(), errOut.String(), err
}

func TestTodoDoneOffersKBConfirmOnceAndRespectsPerson(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", filepath.Join(tmp, "home"))
	t.Setenv("BASHY_HOME", filepath.Join(tmp, "bashy-home"))
	t.Setenv("BASHY_KB_DIR", filepath.Join(tmp, "host-kb"))
	t.Setenv("YCODE_DATA_DIR", "")

	repoRoot := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(filepath.Join(repoRoot, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	repoKB := filepath.Join(repoRoot, kb.RepoSub)
	store := kb.OpenRepo(repoKB)

	origInteractive := kb.IsInteractiveInput
	t.Cleanup(func() { kb.IsInteractiveInput = origInteractive })

	// 1. Non-interactive `todo done` offers once and confirms nothing automatically.
	if err := store.Write(&kb.Page{
		Slug: "build-tip", Type: kb.TypeLesson, Title: "Build tip",
		Description: "WHEN building the repo", Status: kb.StatusCandidate, Body: "Use -p 2.",
	}, "add"); err != nil {
		t.Fatal(err)
	}
	out, _, err := runTodoCLI(t, repoRoot, "", "add", "First story")
	if err != nil {
		t.Fatalf("todo add: %v", err)
	}
	id1 := strings.Fields(out)[1]

	// Open page during story via kb show.
	showCmd := kb.NewKBCmd()
	showCmd.SetOut(io.Discard)
	showCmd.SetErr(io.Discard)
	showCmd.SetArgs([]string{"--dir", repoKB, "show", "build-tip"})
	if err := showCmd.Execute(); err != nil {
		t.Fatalf("kb show: %v", err)
	}

	kb.IsInteractiveInput = func(io.Reader) bool { return false }
	t.Setenv(ask.PersonProofEnv, "")
	doneOut, _, err := runTodoCLI(t, repoRoot, "y\n", "done", id1)
	if err != nil {
		t.Fatalf("todo done: %v", err)
	}
	if !strings.Contains(doneOut, "build-tip") || !strings.Contains(doneOut, "bashy kb confirm build-tip") {
		t.Fatalf("todo done output missing confirm offer:\n%s", doneOut)
	}
	p, err := store.Load("build-tip")
	if err != nil {
		t.Fatal(err)
	}
	if kb.Confirmed(p) || p.Status != kb.StatusCandidate {
		t.Fatalf("non-interactive todo done must not confirm page: status=%s confirmed=%v", p.Status, kb.Confirmed(p))
	}

	// 2. Interactive `todo done` under proven person answering "y" confirms the page.
	if err := store.Write(&kb.Page{
		Slug: "person-tip", Type: kb.TypeLesson, Title: "Person tip",
		Description: "WHEN confirming interactively", Status: kb.StatusCandidate, Body: "Works cleanly.",
	}, "add"); err != nil {
		t.Fatal(err)
	}
	out2, _, err := runTodoCLI(t, repoRoot, "", "add", "Second story")
	if err != nil {
		t.Fatalf("todo add 2: %v", err)
	}
	id2 := strings.Fields(out2)[1]
	store.RecordOpen("person-tip")

	kb.IsInteractiveInput = func(io.Reader) bool { return true }
	t.Setenv(ask.PersonProofEnv, "")
	doneOut2, _, err := runTodoCLI(t, repoRoot, "y\n", "done", id2)
	if err != nil {
		t.Fatalf("todo done 2: %v", err)
	}
	if !strings.Contains(doneOut2, "confirmed person-tip") {
		t.Fatalf("interactive person todo done did not confirm:\n%s", doneOut2)
	}
	p2, _ := store.Load("person-tip")
	if !kb.Confirmed(p2) {
		t.Fatalf("expected person-tip confirmed, got status=%s evidence=%q", p2.Status, p2.Evidence)
	}

	// 3. Interactive `todo status <id> done` under non-person answering "y" MUST NOT confirm.
	if err := store.Write(&kb.Page{
		Slug: "agent-tip", Type: kb.TypeLesson, Title: "Agent tip",
		Description: "WHEN agent finishes", Status: kb.StatusCandidate, Body: "Still candidate.",
	}, "add"); err != nil {
		t.Fatal(err)
	}
	out3, _, err := runTodoCLI(t, repoRoot, "", "add", "Third story")
	if err != nil {
		t.Fatalf("todo add 3: %v", err)
	}
	id3 := strings.Fields(out3)[1]
	store.RecordOpen("agent-tip")

	kb.IsInteractiveInput = func(io.Reader) bool { return true }
	t.Setenv(ask.PersonProofEnv, "none")
	doneOut3, _, err := runTodoCLI(t, repoRoot, "y\n", "status", id3, "done")
	if err != nil {
		t.Fatalf("todo status done: %v", err)
	}
	if !strings.Contains(doneOut3, "agent-tip") || !strings.Contains(doneOut3, "only a person can confirm") {
		t.Fatalf("non-person todo status done output unexpected:\n%s", doneOut3)
	}
	p3, _ := store.Load("agent-tip")
	if kb.Confirmed(p3) || p3.Status != kb.StatusCandidate {
		t.Fatalf("non-person must not confirm agent-tip: status=%s confirmed=%v", p3.Status, kb.Confirmed(p3))
	}

	// 4. Closing as wontfix must NOT offer confirmation.
	if err := store.Write(&kb.Page{
		Slug: "wontfix-tip", Type: kb.TypeLesson, Title: "Wontfix tip",
		Description: "WHEN abandoned", Status: kb.StatusCandidate, Body: "Not delivered.",
	}, "add"); err != nil {
		t.Fatal(err)
	}
	out4, _, err := runTodoCLI(t, repoRoot, "", "add", "Abandoned story")
	if err != nil {
		t.Fatalf("todo add 4: %v", err)
	}
	id4 := strings.Fields(out4)[1]
	store.RecordOpen("wontfix-tip")

	t.Setenv(ask.PersonProofEnv, "")
	wontfixOut, _, err := runTodoCLI(t, repoRoot, "y\n", "status", id4, "wontfix", "--reason", "not needed")
	if err != nil {
		t.Fatalf("todo status wontfix: %v", err)
	}
	if strings.Contains(wontfixOut, "wontfix-tip") || strings.Contains(wontfixOut, "confirm") {
		t.Fatalf("wontfix should not offer kb confirm:\n%s", wontfixOut)
	}

	// 5. If the shown page changes before confirmation, it is not confirmed,
	//    a plain sentence says so, and the story stays done.
	if err := store.Write(&kb.Page{
		Slug: "changed-tip", Type: kb.TypeLesson, Title: "Changed tip",
		Description: "WHEN text changes", Status: kb.StatusCandidate, Body: "Original body.",
	}, "add"); err != nil {
		t.Fatal(err)
	}
	out5, _, err := runTodoCLI(t, repoRoot, "", "add", "Fifth story")
	if err != nil {
		t.Fatalf("todo add 5: %v", err)
	}
	id5 := strings.Fields(out5)[1]
	store.RecordOpen("changed-tip")

	kb.IsInteractiveInput = func(io.Reader) bool { return true }
	t.Setenv(ask.PersonProofEnv, "")
	cmd := NewTodoCmd()
	var out5Buf, err5Buf bytes.Buffer
	cmd.SetOut(&out5Buf)
	cmd.SetErr(&err5Buf)
	cmd.SetIn(&changingConfirmReader{onRead: func() {
		p, err := store.Load("changed-tip")
		if err != nil {
			t.Fatal(err)
		}
		p.Body = "Different body."
		if err := store.Write(p, "update"); err != nil {
			t.Fatal(err)
		}
	}})
	cmd.SetArgs([]string{"--base-dir", repoRoot, "done", id5})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("todo done 5 should succeed and keep story done: %v", err)
	}
	if !strings.Contains(out5Buf.String(), "was not confirmed") {
		t.Fatalf("expected plain explanation on stdout, got:\n%s", out5Buf.String())
	}
	p5, err := store.Load("changed-tip")
	if err != nil {
		t.Fatal(err)
	}
	if kb.Confirmed(p5) || p5.Status != kb.StatusCandidate {
		t.Fatalf("changed page must not be confirmed: status=%s confirmed=%v", p5.Status, kb.Confirmed(p5))
	}
	showOut5, _, err := runTodoCLI(t, repoRoot, "", "show", id5)
	if err != nil {
		t.Fatalf("todo show 5: %v", err)
	}
	if !strings.Contains(showOut5, "done") {
		t.Fatalf("story did not stay done:\n%s", showOut5)
	}
}

type changingConfirmReader struct {
	onRead func()
	done   bool
}

func (r *changingConfirmReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, io.EOF
	}
	r.done = true
	r.onRead()
	return copy(p, []byte("y\n")), nil
}
