package social_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/chatbuffer"
	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
	"github.com/qiangli/yoke/pkg/social"
)

func TestCardSkillRequestAcrossOwners(t *testing.T) {
	f := cloudboxfake.New(t)
	f.EnableChatBuffer()
	author := f.AddOwner("author@example.invalid")
	reader := f.AddOwner("reader@example.invalid")
	addMember(t, f, author, reader, "reader@example.invalid", "team")
	mustProfile(t, f.URL(), author, "card", "set", "--public", "name=Desk", "bio=Team desk", "tags=support,review")
	mustProfile(t, f.URL(), author, "card", "agent", "add", "agent:desk@publisher", "--skills", `[{"sentence":"bashy inbox","benchmark":"floor/inbox-find"},{"sentence":"bashy kb search \"review\""}]`, "--autonomous", "read", "--approval", "send", "--response", "one minute")
	mustProfile(t, f.URL(), author, "visibility", "public")
	raw := mustProfile(t, f.URL(), reader, "show", "author@example.invalid", "--json")
	var env struct{ Profile social.View }
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		t.Fatal(err)
	}
	c := env.Profile.Card
	if c.Bio != "Team desk" || strings.Join(c.Tags, ",") != "support,review" || len(c.Agents) != 1 {
		t.Fatal(raw)
	}
	a := c.Agents[0]
	if len(a.Skills) != 2 || a.Skills[0].Benchmark != "floor/inbox-find" || a.Skills[1].Sentence != `bashy kb search "review"` || a.Terms == nil || a.Terms.Autonomous != "read" || a.Terms.Approval != "send" || a.Terms.Response != "one minute" {
		t.Fatal(raw)
	}

	// Deliver literal request text over the existing circle buffer. The
	// fixture seat answers only its known request, without running it.
	pub := chatbuffer.New(f.URL(), f.PairHost(t, author, "publisher"))
	sub := chatbuffer.New(f.URL(), f.PairHost(t, reader, "subscriber"))
	deliver := func(from, to *chatbuffer.Client, id, src, dst, body string) chatbuffer.Post {
		t.Helper()
		_, err := from.Post(t.Context(), "team", chatbuffer.Post{Room: "desk", ID: id, From: src, To: []string{dst}, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		got, err := to.Read(t.Context(), "team", dst, "")
		if err != nil || len(got.Posts) != 1 {
			t.Fatalf("read %v: %v", got, err)
		}
		return got.Posts[0]
	}
	req := deliver(sub, pub, "ask", "reader@subscriber", strings.TrimPrefix(a.Name, "agent:"), a.Skills[0].Sentence)
	if req.Body != "bashy inbox" {
		t.Fatal(req)
	}
	reply := deliver(pub, sub, "reply", req.To[0], req.From, "No new messages.")
	if reply.Body != "No new messages." {
		t.Fatal(reply)
	}
}

func TestCardRejectsIncompleteOrExecutableOffers(t *testing.T) {
	f := cloudboxfake.New(t)
	owner := f.AddOwner("owner@example.invalid")
	for _, tc := range []struct{ skills, want string }{
		{"", "--skills"},
		{`[{"sentence":"bashy inbox"}]`, "--approval"},
		{`[{"sentence":"bashy inbox","check":"run"}]`, "no executable checks"},
		{`[{"sentence":"bashy inbox; echo bad"}]`, "single literal"},
		{`[{"sentence":"bashy kb search $(echo bad)"}]`, "single literal"},
		{`[{"sentence":"bashy inbox","benchmark":"../script"}]`, "task ID"},
	} {
		_, err := runProfile(t, f.URL(), owner, "card", "agent", "add", "@steward", "--skills", tc.skills)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("skills %q: %v, want %s", tc.skills, err, tc.want)
		}
	}
	for _, payload := range []string{`{"script":"run"}`, `{"bio":"<script>alert(1)</script>"}`, `{"embed":"javascript:alert(1)"}`, `{"agents":[{"name":"@steward","skills":[{"sentence":"bashy inbox","check":"run"}]}]}`} {
		var c social.Card
		if err := json.Unmarshal([]byte(payload), &c); err == nil || !strings.Contains(err.Error(), "use ") {
			t.Errorf("untrusted card %s: %v", payload, err)
		}
	}
}

func TestLegacyCardStillRenders(t *testing.T) {
	var c social.Card
	if err := json.Unmarshal([]byte(`{"display_name":"Legacy","agents":[{"name":"@steward","sphere_chat":true}]}`), &c); err != nil {
		t.Fatal(err)
	}
	if got := social.RenderMarkdown(social.View{Card: c}); got != "# Legacy\n\n\n## For agents\n\n- @steward — sphere chat: open\n" {
		t.Fatal(got)
	}
}
