package webconsole

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type workChoice struct {
	ID, Name, Goal string
	Number         int
	Main           bool
}

func workBoard(t *testing.T) (http.Handler, *http.Cookie, string, string) {
	t.Helper()
	h, _, owner, path, root := phoneWorkBoard(t)
	return h, owner, path, root
}
func phoneWorkBoard(t *testing.T) (http.Handler, *server, *http.Cookie, string, string) {
	t.Helper()
	h, s, owner, p := setupTeamTestEnv(t)
	if _, err := p.Bind(t.Context(), "yara-tm"); err != nil {
		t.Fatal(err)
	}
	dir := os.Getenv("HOME")
	t.Setenv("TMPDIR", filepath.Join(dir, "tmp"))
	if err := os.MkdirAll(os.TempDir(), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASHY_SPRINT_DIR", dir)
	main, root := filepath.Join(dir, "main"), filepath.Join(os.TempDir(), "scratch")
	for _, r := range []string{main, root} {
		if err := os.MkdirAll(filepath.Join(r, ".git"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(main)
	card := func(number int, column, title, goal, r string) map[string]any {
		roots := []string{r}
		if number == 6 {
			roots = []string{filepath.Join(dir, "gone"), r, main}
		}
		return map[string]any{"id": number, "column": column, "title": title, "primary_goal": goal, "story_roots": roots, "owner": "manager", "reviewer": "reviewer", "lease_epoch": 7}
	}
	cards := []any{card(4, "backlog", "New garden", "Plant herbs", main), card(9, "done", "Old garden", "Closed", root), card(3, "doing", "Short plan", "", main), card(8, "review", "Seeds", "Order them in "+root, root), card(6, "doing", "Orchard", "Plant trees", root), card(7, "backlog", "Gone", "", filepath.Join(dir, "missing"))}
	data, err := json.Marshal(map[string]any{"stories": cards})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "queue.json")
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return h, s, owner, path, root
}
func readWorkChoices(t *testing.T, h http.Handler, owner *http.Cookie) []workChoice {
	t.Helper()
	w := teamReq(h, "GET", "/api/today/chat/projects", "localhost", "http://localhost", "", owner, false)
	var choices []workChoice
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &choices) != nil || strings.Contains(w.Body.String(), os.Getenv("BASHY_SPRINT_DIR")) {
		t.Fatal("invalid response or leaked checkout")
	}
	return choices
}
func TestTodaySprintChoices(t *testing.T) {
	t.Run("from home", testHomeChoices)

	h, owner, _, _ := workBoard(t)
	if w := teamReq(h, "GET", "/api/today/chat/projects", "localhost", "http://localhost", "", nil, false); w.Code != 403 {
		t.Fatal(w.Code)
	}
	choices := readWorkChoices(t, h, owner)
	var numbers []int
	var main bool
	for _, p := range choices {
		if p.Number > 0 {
			numbers = append(numbers, p.Number)
		}
		if p.Number == 0 && p.Name == "scratch" {
			t.Fatal("temporary copy offered for new work")
		}
		main = main || p.Main && p.Name == "main"
	}
	got, _ := json.Marshal(numbers)
	if string(got) != "[6,3,8,7,4]" || choices[0].Name != "Orchard" || choices[0].Goal != "Plant trees" || choices[1].Goal != "" || !main {
		t.Fatal(choices)
	}
}
func TestTodaySprintLaunch(t *testing.T) {
	h, owner, path, root := workBoard(t)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[int]string{}
	for _, p := range readWorkChoices(t, h, owner) {
		ids[p.Number] = p.ID
	}
	if ids[6] == "" || ids[7] == "" {
		t.Fatal("missing sprint choices")
	}
	start := func(id string, want int) string {
		w := teamReq(h, "POST", "/api/today/chat/session", "localhost", "http://localhost", `{"name":"yara-tm","task":"Check soil","sprint":"`+id+`"}`, owner, false)
		if w.Code != want || strings.Contains(w.Body.String(), root) {
			t.Fatalf("start %d: %s", w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	start("unknown", 400)
	if !strings.Contains(start(ids[7], 400), "folder") {
		t.Fatal("missing folder was not explained")
	}
	closed := strings.Replace(string(before), `"column":"doing"`, `"column":"done"`, -1)
	if err = os.WriteFile(path, []byte(closed), 0600); err != nil {
		t.Fatal(err)
	}
	start(ids[6], 400)
	if err = os.WriteFile(path, before, 0600); err != nil {
		t.Fatal(err)
	}
	result := start(ids[6], 201)
	if !strings.Contains(result, "6 · Orchard") || !strings.Contains(result, "bashy sprint show 6") {
		t.Fatal(result)
	}
	p, err := teamPoolOpen(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := p.Sessions()
	real, _ := filepath.EvalSymlinks(root)
	if err != nil || len(sessions) != 1 || sessions[0].Request.Repo != real || sessions[0].Request.Role != "worker" {
		t.Fatal("wrong folder or role", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(before) != string(after) {
		t.Fatal("launch changed the board", err)
	}
}

func testHomeChoices(t *testing.T) {
	h, owner, path, _ := workBoard(t)
	home := os.Getenv("HOME")
	t.Chdir(home)
	first := filepath.Join(home, "a", "demo")
	popular := filepath.Join(home, "b", "demo")
	internal := filepath.Join(os.Getenv("BASHY_HOME"), "src", "hidden")
	temp := filepath.Join(os.TempDir(), "scratch")
	linked := filepath.Join(home, "linked")
	for _, r := range []string{first, popular, internal, temp} {
		for _, d := range []string{".git", "docs/sprint"} {
			if err := os.MkdirAll(filepath.Join(r, d), 0700); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.MkdirAll(linked, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(linked, ".git"), []byte("gitdir: elsewhere"), 0600); err != nil {
		t.Fatal(err)
	}
	var cards []any
	for i, roots := range [][]string{{first, first, internal, temp, linked}, {popular}, {popular}, {first}} {
		col := "doing"
		if i == 3 {
			col = "done"
		}
		cards = append(cards, map[string]any{"id": i + 1, "column": col, "title": "Open", "story_roots": roots})
	}
	data, _ := json.Marshal(map[string]any{"stories": cards})
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	check := func(parent string) {
		t.Helper()
		var folders []workChoice
		for _, p := range readWorkChoices(t, h, owner) {
			if p.Number == 0 {
				folders = append(folders, p)
			}
		}
		if len(folders) != 2 || !folders[0].Main || folders[1].Main || folders[0].Name != "demo · "+parent || folders[0].Name == folders[1].Name {
			t.Fatalf("wrong new-work folders: %+v", folders)
		}
	}
	check("b")
	t.Chdir(first)
	check("a")
}
