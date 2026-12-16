package social_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
	"github.com/qiangli/yoke/pkg/social"
)

func runProfile(t *testing.T, url, token string, args ...string) (string, error) {
	t.Helper()
	cmd := social.NewProfileCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(append([]string{"--master", url, "--token", token}, args...))
	err := cmd.Execute()
	return out.String(), err
}

func mustProfile(t *testing.T, url, token string, args ...string) string {
	t.Helper()
	out, err := runProfile(t, url, token, args...)
	if err != nil {
		t.Fatalf("profile %v: %v (%s)", args, err, out)
	}
	return out
}

// addMember makes owner->email an active member in circle via the fake wire.
func addMember(t *testing.T, f *cloudboxfake.Fake, ownerTok, inviteeTok, email, circle string) {
	t.Helper()
	do := func(tok, method, path string, body any) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, f.URL()+path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var m map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&m)
		if resp.StatusCode/100 != 2 {
			t.Fatalf("%s %s: %d %v", method, path, resp.StatusCode, m)
		}
		return m
	}
	inv := do(ownerTok, "POST", "/api/v1/members", map[string]any{"email": email, "circle": circle, "notify": false})
	invID := inv["invitation"].(map[string]any)["id"].(string)
	do(inviteeTok, "POST", "/api/v1/member/invitations/"+invID+"/accept", map[string]string{"circle": "guest"})
}

func TestProfileVerbsPerCircleAnd404Parity(t *testing.T) {
	f := cloudboxfake.New(t)
	alice := f.AddOwner("alice@example.com")
	bob := f.AddOwner("bob@example.com")
	carol := f.AddOwner("carol@example.com")
	addMember(t, f, alice, bob, "bob@example.com", "family")
	addMember(t, f, alice, carol, "carol@example.com", "team")

	mustProfile(t, f.URL(), alice, "card", "set", "--public", "display_name=Alice Public", "emails=alice@example.com")
	mustProfile(t, f.URL(), alice, "card", "set", "--circle", "family", "display_name=Alice Family", "emails=family@example.com")
	mustProfile(t, f.URL(), alice, "card", "set", "--circle", "team", "display_name=Alice Team")
	mustProfile(t, f.URL(), alice, "card", "agent", "add", "--circle", "family", "@steward", "--sphere-chat",
		"--skills", `[{"sentence":"bashy inbox"}]`, "--autonomous", "read", "--approval", "send", "--response", "one minute")
	mustProfile(t, f.URL(), alice, "embed", "--circle", "family", "https://example.com/feed")
	mustProfile(t, f.URL(), alice, "visibility", "members")

	// Family member sees family card only; team member sees team card only.
	fam := mustProfile(t, f.URL(), bob, "show", "alice@example.com")
	if !strings.Contains(fam, "Alice Family") || strings.Contains(fam, "Alice Team") || !strings.Contains(fam, "@steward") {
		t.Fatalf("family view: %q", fam)
	}
	team := mustProfile(t, f.URL(), carol, "show", "alice@example.com")
	if !strings.Contains(team, "Alice Team") || strings.Contains(team, "Alice Family") {
		t.Fatalf("team view: %q", team)
	}
	// vCard + JSON formats.
	vc := mustProfile(t, f.URL(), bob, "--format", "vcard", "show", "alice@example.com")
	if !strings.Contains(vc, "BEGIN:VCARD") || !strings.Contains(vc, "FN:Alice Family") {
		t.Fatalf("vcard: %q", vc)
	}
	js := mustProfile(t, f.URL(), bob, "--json", "show", "alice@example.com")
	var env struct {
		Profile social.View `json:"profile"`
	}
	if err := json.Unmarshal([]byte(js), &env); err != nil || env.Profile.Card.DisplayName != "Alice Family" {
		t.Fatalf("json view: %q %v", js, err)
	}
	if strings.Contains(js, "alice@example.com") && !strings.Contains(js, "family@example.com") {
		t.Fatalf("json view leaks account email: %q", js)
	}

	// Private: hidden profile and nonexistent id are the same 404.
	mustProfile(t, f.URL(), alice, "visibility", "private")
	_, errHidden := runProfile(t, f.URL(), bob, "show", "alice@example.com")
	_, errMissing := runProfile(t, f.URL(), bob, "show", "nobody@example.com")
	if !social.IsNotFound(errHidden) || !social.IsNotFound(errMissing) {
		t.Fatalf("404 parity: hidden=%v missing=%v", errHidden, errMissing)
	}
	if errHidden.Error() != errMissing.Error() {
		t.Fatalf("404 messages differ: %q vs %q", errHidden, errMissing)
	}

	// Public: member still gets circle card; set/agent rm round-trip.
	mustProfile(t, f.URL(), alice, "visibility", "public")
	mustProfile(t, f.URL(), alice, "set", "display_name=Alice P2")
	mustProfile(t, f.URL(), alice, "card", "agent", "rm", "--circle", "family", "@steward")
	fam2 := mustProfile(t, f.URL(), bob, "show", "alice@example.com")
	if strings.Contains(fam2, "@steward") {
		t.Fatalf("agent rm failed: %q", fam2)
	}
	mustProfile(t, f.URL(), alice, "card", "remove", "--circle", "family")
	if v := mustProfile(t, f.URL(), bob, "show", "alice@example.com"); !strings.Contains(v, "Alice P2") || strings.Contains(v, "Alice Family") {
		t.Fatalf("removing the family card did not restore public fallback: %q", v)
	}
	if v := mustProfile(t, f.URL(), carol, "show", "alice@example.com"); !strings.Contains(v, "Alice Team") {
		t.Fatalf("removing the family card changed another audience: %q", v)
	}
}

func TestOwnerProfileShowAudienceCardFormats(t *testing.T) {
	f := cloudboxfake.New(t)
	owner := f.AddOwner("owner@example.com")
	mustProfile(t, f.URL(), owner, "card", "set", "--public", "display_name=Public Card", "emails=public@example.com")
	mustProfile(t, f.URL(), owner, "card", "set", "--circle", "family", "display_name=Family Card", "emails=family@example.com")

	for _, tc := range []struct {
		name, flag, value, wantName, wantEmail, otherName string
	}{
		{"circle", "--circle", "family", "Family Card", "family@example.com", "Public Card"},
		{"public", "--public", "", "Public Card", "public@example.com", "Family Card"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"show", tc.flag}
			if tc.value != "" {
				args = append(args, tc.value)
			}
			t.Run("markdown", func(t *testing.T) {
				out := mustProfile(t, f.URL(), owner, append(args, "--format", "markdown")...)
				if !strings.Contains(out, "# "+tc.wantName) || !strings.Contains(out, tc.wantEmail) || strings.Contains(out, tc.otherName) {
					t.Fatalf("wrong audience markdown: %q", out)
				}
			})
			t.Run("vcard", func(t *testing.T) {
				out := mustProfile(t, f.URL(), owner, append(args, "--format", "vcard")...)
				if !strings.Contains(out, "FN:"+tc.wantName) || !strings.Contains(out, "EMAIL:"+tc.wantEmail) || strings.Contains(out, tc.otherName) {
					t.Fatalf("wrong audience vcard: %q", out)
				}
			})
			t.Run("json", func(t *testing.T) {
				out := mustProfile(t, f.URL(), owner, append(args, "--json")...)
				var env struct {
					Profile social.View `json:"profile"`
				}
				if err := json.Unmarshal([]byte(out), &env); err != nil || env.Profile.Card.DisplayName != tc.wantName || len(env.Profile.Card.Emails) != 1 || env.Profile.Card.Emails[0] != tc.wantEmail || strings.Contains(out, tc.otherName) {
					t.Fatalf("wrong audience json: %q (%v)", out, err)
				}
			})
		})
	}
}

func TestOwnerProfileShowMissingAudienceCardNamesFix(t *testing.T) {
	f := cloudboxfake.New(t)
	owner := f.AddOwner("owner@example.com")
	for _, tc := range []struct {
		name       string
		args       []string
		cause, fix string
	}{
		{"circle", []string{"show", "--circle", "family"}, "family", "profile card set --circle family"},
		{"public", []string{"show", "--public"}, "public", "profile card set --public"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := runProfile(t, f.URL(), owner, tc.args...)
			if err == nil || !strings.Contains(err.Error(), tc.cause) || !strings.Contains(err.Error(), tc.fix) {
				t.Fatalf("missing card error = %v, want cause and fix", err)
			}
		})
	}
}

func TestSelectCardAndCaps(t *testing.T) {
	p := social.Profile{Visibility: "members", Cards: map[string]social.Card{
		"public": {DisplayName: "Pub"}, "family": {DisplayName: "Fam"}}}
	if _, _, ok := social.SelectCard(p, "x@example.com", "", false, false); ok {
		t.Fatal("members + non-member must not see a card")
	}
	if aud, _, ok := social.SelectCard(p, "x@example.com", "family", false, true); !ok || aud != "family" {
		t.Fatalf("family select: %q %v", aud, ok)
	}
	// Active member with no circle gets the public card under members.
	if aud, _, ok := social.SelectCard(p, "x@example.com", "", false, true); !ok || aud != "public" {
		t.Fatalf("member no-circle select: %q %v", aud, ok)
	}
	// Active member whose circle has no card gets the public card.
	if aud, _, ok := social.SelectCard(p, "x@example.com", "team", false, true); !ok || aud != "public" {
		t.Fatalf("member no-card-circle select: %q %v", aud, ok)
	}
	// Pending/nonmember under public gets only the public card, not a circle card.
	pub := social.Profile{Visibility: "public", Cards: p.Cards}
	if aud, _, ok := social.SelectCard(pub, "x@example.com", "family", false, false); !ok || aud != "public" {
		t.Fatalf("nonmember public select: %q %v", aud, ok)
	}
	// Owner preview stays the public card.
	if aud, _, ok := social.SelectCard(p, "o@example.com", "family", true, false); !ok || aud != "public" {
		t.Fatalf("owner preview: %q %v", aud, ok)
	}
	big := social.Card{DisplayName: strings.Repeat("x", social.MaxDisplayName+1)}
	if err := social.ValidateCard(big); err == nil {
		t.Fatal("oversize display_name accepted")
	}
	if err := social.ApplyFields(&social.Card{}, []string{"bogus=1"}); err == nil {
		t.Fatal("unknown field accepted")
	}
}

func TestProfileAgentRoleAddresses(t *testing.T) {
	for _, name := range []string{"@steward", "agent:research"} {
		if err := social.ValidateCard(social.Card{Agents: []social.AgentEntry{{Name: name}}}); err != nil {
			t.Errorf("valid agent role %q: %v", name, err)
		}
	}
	for _, name := range []string{"@research", "tool:model", "agent:", "agent:tool:model"} {
		if err := social.ValidateCard(social.Card{Agents: []social.AgentEntry{{Name: name}}}); err == nil {
			t.Errorf("accepted invalid agent role %q", name)
		}
	}
}

func TestCardSetRequiresResultingName(t *testing.T) {
	const base = "https://profile.example.invalid"
	prev := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = prev })
	for _, aud := range []string{"public", "team"} {
		t.Run(aud, func(t *testing.T) {
			flags := []string{"--public"}
			if aud != "public" {
				flags = []string{"--circle", aud}
			}
			var calls []string
			stored := social.Profile{ID: "fixture", Visibility: "members", Cards: map[string]social.Card{}}
			http.DefaultTransport = storageTransport(func(req *http.Request) (*http.Response, error) {
				if req.URL.String() != base+"/api/v1/profile" {
					t.Fatalf("unexpected request: %s", req.URL)
				}
				calls = append(calls, req.Method)
				switch req.Method {
				case http.MethodGet:
				case http.MethodPut:
					if err := json.NewDecoder(req.Body).Decode(&stored); err != nil {
						t.Fatal(err)
					}
				default:
					t.Fatalf("unexpected method: %s", req.Method)
				}
				body, err := json.Marshal(stored)
				if err != nil {
					t.Fatal(err)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body))}, nil
			})
			set := func(fields ...string) error {
				calls = nil
				args := append([]string{"card", "set"}, flags...)
				_, err := runProfile(t, base, "fixture-token", append(args, fields...)...)
				return err
			}
			fix := "bashy profile card set " + strings.Join(flags, " ") + " name=NAME"
			for _, tc := range []struct {
				fields  []string
				methods string
			}{
				{[]string{"name=First", "display_name=  "}, ""},
				{[]string{"phone=123"}, "GET"},
			} {
				err := set(tc.fields...)
				if err == nil || !strings.Contains(err.Error(), "card has no name") || !strings.Contains(err.Error(), fix) || strings.Join(calls, " ") != tc.methods {
					t.Fatalf("fields %v: calls %v, error %v", tc.fields, calls, err)
				}
			}
			for _, fields := range [][]string{{"display_name=", "name=Contact"}, {"phone=555-0100"}} {
				if err := set(fields...); err != nil || strings.Join(calls, " ") != "GET PUT" || stored.Cards[aud].DisplayName != "Contact" {
					t.Fatalf("fields %v: calls %v, stored %+v, error %v", fields, calls, stored, err)
				}
			}
		})
	}
}

func TestProfileAccountEmailIsFixed(t *testing.T) {
	_, err := runProfile(t, "", "", "set", "email=another@example.invalid")
	if err == nil || !strings.Contains(err.Error(), "signed-in account") {
		t.Fatal(err)
	}
	var c social.Card
	if err := social.ApplyFields(&c, []string{"nick=Lin", "bio=old", "bio="}); err != nil || c.DisplayName != "Lin" || c.Bio != "" {
		t.Fatal(c, err)
	}
}
