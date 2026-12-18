package fleet

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
)

// Sprint 926 S7: after the owner posts the job, the team page takes
// applications from any signed-in account and the owner picks whom to
// follow up (shapeware/paid-work CONTRACT.md A-11).
func TestTeamspaceCandidatesApplyAndOwnerPicks(t *testing.T) {
	f := cloudboxfake.New(t)
	alice := f.AddOwner("alice@example.com")
	bob := f.AddOwner("bob@example.com")
	carol := f.AddOwner("carol@example.com")
	profileID := func(token string) string {
		req, _ := http.NewRequest(http.MethodGet, f.URL()+"/api/v1/profile", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var p struct{ ID string }
		if err := json.NewDecoder(resp.Body).Decode(&p); err != nil || p.ID == "" {
			t.Fatalf("profile id: %v %+v", err, p)
		}
		return p.ID
	}
	run := func(token string, args ...string) (string, error) {
		t.Helper()
		cmd := NewGroupCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(append([]string{"--master", f.URL(), "--token", token}, args...))
		err := cmd.Execute()
		return out.String(), err
	}
	page := func(token, path string) (int, string) {
		req, _ := http.NewRequest(http.MethodGet, f.URL()+path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	owner := profileID(alice)
	team := owner + "/crew"

	// Before the owner opens the team, nobody can apply and the page is closed.
	if _, err := run(bob, "apply", team, "-m", "I can shape the starter"); err == nil || !strings.Contains(err.Error(), "not open") {
		t.Fatalf("apply to a closed team: %v", err)
	}
	if code, _ := page(bob, "/teamspace/"+team); code != 404 {
		t.Fatalf("closed team page: %d", code)
	}

	if out, err := run(alice, "open", "crew", "--json"); err != nil || !strings.Contains(out, `"hiring":true`) {
		t.Fatalf("open: %v %s", err, out)
	}
	// Any signed-in account applies, by owner/team or by the teamspace link.
	if _, err := run(bob, "apply", team, "-m", "First draft"); err != nil {
		t.Fatalf("bob applies: %v", err)
	}
	if _, err := run(bob, "apply", "https://niwota.info/teamspace/"+team, "-m", "I can shape the starter", "--meet", "https://meet.example.test/abc"); err != nil {
		t.Fatalf("bob re-applies by link: %v", err)
	}
	if _, err := run(carol, "apply", team, "-m", "Me too"); err != nil {
		t.Fatalf("carol applies: %v", err)
	}
	if _, err := run(carol, "apply", team, "-m", "x", "--meet", "http://insecure.example.test"); err == nil {
		t.Fatal("a non-https meeting link must be refused")
	}
	if _, err := run(alice, "apply", team, "-m", "self"); err == nil {
		t.Fatal("the owner must not apply to their own team")
	}
	if _, err := run(bob, "apply", team); err == nil || !strings.Contains(err.Error(), "-m TEXT") {
		t.Fatalf("apply without a message must name -m: %v", err)
	}

	// The owner lists candidates: one entry per applicant, the latest message,
	// the meeting link and the page to open.
	out, err := run(alice, "candidates", "crew", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Hiring     bool `json:"hiring"`
		Candidates []struct {
			Email, Message, Meet string
			PageURL              string `json:"page_url"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil || !list.Hiring || len(list.Candidates) != 2 {
		t.Fatalf("candidates: %v %s", err, out)
	}
	bobEntry := list.Candidates[0]
	if bobEntry.Email != "bob@example.com" || bobEntry.Message != "I can shape the starter" || bobEntry.Meet != "https://meet.example.test/abc" || !strings.HasSuffix(bobEntry.PageURL, "/"+profileID(bob)) {
		t.Fatalf("bob's entry: %+v", bobEntry)
	}
	// Only the owner sees the list: another account sees its own (empty) team.
	if out, err := run(bob, "candidates", "crew", "--json"); err != nil || strings.Contains(out, "carol@") {
		t.Fatalf("a candidate must not read the owner's list: %v %s", err, out)
	}

	// The page: an applicant sees the open team; the owner sees the
	// candidates as links to their pages.
	if code, _ := page(carol, "/teamspace/"+team); code != 200 {
		t.Fatalf("applicant view of the open team: %d", code)
	}
	if code, _ := page("", "/teamspace/"+team); code != 404 {
		t.Fatalf("an anonymous viewer must sign in first: %d", code)
	}
	code, body := page(alice, "/teamspace/"+team)
	if code != 200 || !strings.Contains(body, bobEntry.PageURL) {
		t.Fatalf("owner view must list candidate pages: %d %.400s", code, body)
	}

	if _, err := run(alice, "open", "crew", "--close"); err != nil {
		t.Fatal(err)
	}
	if _, err := run(carol, "apply", team, "-m", "late"); err == nil {
		t.Fatal("a closed team must refuse applications")
	}
}
