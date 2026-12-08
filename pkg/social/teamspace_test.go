package social_test

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
)

func TestTeamspaceProfileSandbox(t *testing.T) {
	f := cloudboxfake.New(t)
	owner := f.AddOwner("owner@example.com")
	member := f.AddOwner("member@example.com")
	otherCircle := f.AddOwner("other-circle@example.com")
	outsider := f.AddOwner("outsider@example.com")
	addMember(t, f, owner, member, "member@example.com", "work")
	addMember(t, f, owner, otherCircle, "other-circle@example.com", "friends")
	addMember(t, f, owner, outsider, "outsider@example.com", "work")

	request := func(method, path, token, payload string, want int) (string, http.Header) {
		t.Helper()
		req, err := http.NewRequest(method, f.URL()+path, strings.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if payload != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want {
			t.Fatalf("%s %s: status %d, want %d, body %q, error %v", method, path, resp.StatusCode, want, body, err)
		}
		return string(body), resp.Header
	}
	request("POST", "/api/v1/groups/work/members", owner,
		`{"emails":["member@example.com","other-circle@example.com"]}`, 200)
	link := strings.TrimSpace(mustProfile(t, f.URL(), owner, "show", "--group", "work", "--url"))
	addr, err := url.Parse(link)
	if err != nil || addr.Scheme != "https" || addr.Host != "niwota.info" ||
		!strings.HasPrefix(addr.Path, "/teamspace/") || !strings.HasSuffix(addr.Path, "/work") {
		t.Fatalf("team address %q: %v", link, err)
	}

	body, _ := request("GET", addr.Path, member, "", 200)
	for _, want := range []string{"<h1>work</h1>", "member@example.com",
		`href="` + f.URL() + `/rooms/work/work"`, `href="` + f.URL() + `/apps/work"`} {
		if !strings.Contains(body, want) {
			t.Errorf("default team card missing %q", want)
		}
	}
	if strings.Contains(body, "other-circle@example.com") || strings.Contains(body, "outsider@example.com") {
		t.Fatal("default card includes a member outside the viewer's team and circle")
	}

	mustProfile(t, f.URL(), owner, "visibility", "public")
	mustProfile(t, f.URL(), owner, "card", "set", "--circle", "work", "name=Circle card")
	mustProfile(t, f.URL(), owner, "card", "set", "--group", "work", "name=Team card")
	if shown := mustProfile(t, f.URL(), owner, "card", "show", "--group", "work"); !strings.Contains(shown, "Team card") {
		t.Fatalf("group card show: %q", shown)
	}
	mustProfile(t, f.URL(), owner, "embed", "--group", "work", "https://example.com/team-app")
	body, headers := request("GET", addr.Path, member, "", 200)
	if !strings.Contains(body, "<h1>Team card</h1>") || !strings.Contains(body, `href="https://example.com/team-app"`) ||
		strings.Contains(body, "Circle card") || strings.Contains(body, "<iframe") || headers.Get("Location") != "" {
		t.Fatal("expected the group's card with a plain embed link")
	}
	if body, _ := request("HEAD", addr.Path, member, "", 200); body != "" {
		t.Fatal("HEAD included a response body")
	}

	missing, missingHeaders := request("GET", "/absent", outsider, "", 404)
	for _, token := range []string{outsider, ""} {
		body, headers := request("GET", addr.Path, token, "", 404)
		if body != missing || headers.Get("Cache-Control") != missingHeaders.Get("Cache-Control") {
			t.Fatal("refused team page differs from missing personal page")
		}
	}
	request("DELETE", "/api/v1/groups/work/members/member@example.com", owner, "", 204)
	request("GET", addr.Path, member, "", 404)
	mustProfile(t, f.URL(), owner, "card", "remove", "--group", "work")
	body, _ = request("GET", addr.Path, otherCircle, "", 200)
	if !strings.Contains(body, "<h1>work</h1>") || strings.Contains(body, "https://example.com/team-app") {
		t.Fatal("removing the group card did not restore the default")
	}
	if shown := mustProfile(t, f.URL(), owner, "show", "--circle", "work"); !strings.Contains(shown, "Circle card") {
		t.Fatalf("group removal affected the same-named circle: %q", shown)
	}
}
