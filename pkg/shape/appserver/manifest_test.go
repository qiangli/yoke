// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package appserver

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseAndArgv(t *testing.T) {
	m, err := Parse([]byte(`{"server": {"args": ["serve", "-addr", "$ADDR", "-port=$PORT", "-data", "$DATA"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if m.Server.Main != "." {
		t.Fatalf("main = %q, want the default .", m.Server.Main)
	}
	got := m.Server.Argv("127.0.0.1:4100", 4100, "/d")
	want := []string{"serve", "-addr", "127.0.0.1:4100", "-port=4100", "-data", "/d"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("argv = %q, want %q", got, want)
	}
	if m, err := Parse([]byte(`{}`)); err != nil || m.Server != nil {
		t.Fatalf("serverless manifest = %+v, %v", m, err)
	}
	if m, err := Parse([]byte(`{"server": {"main": "./cmd/srv/", "args": ["$PORT"]}}`)); err != nil || m.Server.Main != "cmd/srv" {
		t.Fatalf("main cleaned = %+v, %v", m.Server, err)
	}
	for _, bad := range []string{
		`{"server": {"args": []}}`,
		`{"server": {"main": "/abs", "args": ["$ADDR"]}}`,
		`{"server": {"main": "a/../../x", "args": ["$ADDR"]}}`,
		`{"server": {"main": "a\\b", "args": ["$ADDR"]}}`,
		`{"server": {"args": ["$ADDR"], "env": {}}}`,
		`{"server": {"args": ["$ADDR"]}} {}`,
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("Parse(%s) accepted", bad)
		}
	}
}

// TestParseGenie: the genie placement key is shaped config the protected
// button reads — a corner (top-right by default), an optional anchor, and
// hidden; a position that is not a corner fails loudly.
func TestParseGenie(t *testing.T) {
	m, err := Parse([]byte(`{"genie": {"hidden": true}}`))
	if err != nil || m.Genie == nil || !m.Genie.Hidden || m.Genie.Position != GenieDefaultPosition {
		t.Fatalf("genie hidden = %+v, %v", m.Genie, err)
	}
	m, err = Parse([]byte(`{"genie": {"position": "bottom-left", "anchor": "#toolbar, header"}, "properties": ["title"]}`))
	if err != nil || m.Genie.Position != "bottom-left" || m.Genie.Anchor != "#toolbar, header" || len(m.Properties) != 1 {
		t.Fatalf("genie placed = %+v, %v", m.Genie, err)
	}
	m, err = Parse([]byte(`{"genie": {"examples": [" make the ship faster ", "add a high score table"]}}`))
	if err != nil || len(m.Genie.Examples) != 2 || m.Genie.Examples[0] != "make the ship faster" {
		t.Fatalf("genie examples = %+v, %v", m.Genie, err)
	}
	for _, bad := range []string{
		`{"genie": {"position": "middle"}}`,
		`{"genie": {"anchor": "<script>"}}`,
		`{"genie": {"shortcut": "g"}}`,
		`{"genie": {"examples": [""]}}`,
		`{"genie": {"examples": ["<b>bold</b>"]}}`,
		`{"genie": {"examples": ["a", "b", "c", "d", "e", "f", "g"]}}`,
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("Parse(%s) accepted", bad)
		}
	}
}

// TestParseGenieVoice (Sprint 624 V2): the mic is on unless the app turns it
// off, and no manifest at all means on — the key is a way to opt out of a
// wish-box input, not to opt into one.
func TestParseGenieVoice(t *testing.T) {
	var none *Genie
	if !none.VoiceOn() {
		t.Error("an app with no genie placement must still offer the mic")
	}
	m, err := Parse([]byte(`{"genie": {"position": "top-left"}}`))
	if err != nil || !m.Genie.VoiceOn() {
		t.Fatalf("a placement without the voice key = %+v, %v; want voice on", m.Genie, err)
	}
	m, err = Parse([]byte(`{"genie": {"voice": false}}`))
	if err != nil || m.Genie.VoiceOn() {
		t.Fatalf("voice false = %+v, %v; want voice off", m.Genie, err)
	}
	m, err = Parse([]byte(`{"genie": {"voice": true}}`))
	if err != nil || !m.Genie.VoiceOn() {
		t.Fatalf("voice true = %+v, %v; want voice on", m.Genie, err)
	}
	if _, err := Parse([]byte(`{"genie": {"voice": "yes"}}`)); err == nil {
		t.Error(`Parse({"genie": {"voice": "yes"}}) accepted; the key is a boolean`)
	}
}

func TestParseScopes(t *testing.T) {
	m, err := Parse([]byte(`{
		"scopes": {
			"edit": {"circles": [" company ", "company"], "groups": ["support"]},
			"shape": {"circles": ["contractor"], "groups": ["support"], "emails": [" C@Example.Test "]}
		}
	}`))
	if err != nil || m.Scopes == nil {
		t.Fatalf("Parse scopes = %+v, %v", m, err)
	}
	if !reflect.DeepEqual(m.Scopes.Edit.Circles, []string{"company"}) || !reflect.DeepEqual(m.Scopes.Edit.Groups, []string{"support"}) {
		t.Fatalf("edit scope = %+v", m.Scopes.Edit)
	}
	if !reflect.DeepEqual(m.Scopes.Shape.Emails, []string{"c@example.test"}) {
		t.Fatalf("shape emails = %+v", m.Scopes.Shape.Emails)
	}

	// A (company / support) gets edit only; C (contractor / support) gets shape (and edit);
	// a support member in another circle gets neither.
	if got := m.Scopes.MemberScope("company", []string{"support"}, "a@example.test"); got != ScopeEdit {
		t.Fatalf("A MemberScope = %q, want edit", got)
	}
	if m.Scopes.AdmitsMember(ScopeShape, "company", []string{"support"}, "a@example.test") {
		t.Fatal("A admitted to shape")
	}
	if !m.Scopes.AdmitsMember(ScopeEdit, "company", []string{"support"}, "a@example.test") {
		t.Fatal("A refused edit")
	}
	if got := m.Scopes.MemberScope("contractor", []string{"support"}, "other@example.test"); got != ScopeShape {
		t.Fatalf("C MemberScope = %q, want shape", got)
	}
	if !m.Scopes.AdmitsMember(ScopeShape, "contractor", nil, "c@example.test") {
		t.Fatal("C email in contractor circle should match circles AND (groups OR emails)")
	}
	if m.Scopes.AdmitsMember(ScopeEdit, "guest", []string{"support"}, "m@example.test") {
		t.Fatal("wrong circle admitted")
	}
	if empty, err := Parse([]byte(`{"scopes": {}}`)); err != nil || !empty.Scopes.Empty() {
		t.Fatalf("empty scopes = %+v, %v", empty.Scopes, err)
	}

	for _, bad := range []string{
		`{"scopes": {"view": {"groups": ["support"]}}}`,
		`{"scopes": {"admin": {"groups": ["support"]}}}`,
		`{"scopes": {"team": {"circles": ["company"]}}}`,
		`{"scopes": {"shape": {"signed_in": true}}}`,
		`{"scopes": {"shape": {"users": ["c@example.test"]}}}`,
		`{"scopes": {"shape": {"circles": [""]}}}`,
		`{"scopes": {"shape": {"circles": ["bad circle"]}}}`,
		`{"scopes": {"shape": {"groups": [""]}}}`,
		`{"scopes": {"shape": {"groups": ["a,b"]}}}`,
		`{"scopes": {"edit": {"emails": ["not-an-email"]}}}`,
		`{"scopes": {"edit": {"emails": ["@example.test"]}}}`,
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("Parse(%s) accepted", bad)
		}
	}
}

func TestApproveScope(t *testing.T) {
	for _, tt := range []struct {
		name     string
		manifest string
		want     string
	}{
		{"approve only", `{"scopes":{"approve":{"emails":[" A@Example.Test "]}}}`, ScopeApprove},
		{"approve and shape", `{"scopes":{"approve":{"groups":["staff"]},"shape":{"groups":["staff"]}}}`, ScopeApprove},
		{"shape only", `{"scopes":{"shape":{"groups":["staff"]}}}`, ScopeShape},
		{"empty approve", `{"scopes":{"approve":{}}}`, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, err := Parse([]byte(tt.manifest))
			if err != nil {
				t.Fatal(err)
			}
			if got := m.Scopes.Empty(); got != (tt.want == "") {
				t.Errorf("Empty() = %t, want %t", got, tt.want == "")
			}
			audience, err := m.Scopes.AudienceFor(ScopeApprove)
			if err != nil || audience != m.Scopes.Approve {
				t.Errorf("AudienceFor(approve) = %v, %v, want %v", audience, err, m.Scopes.Approve)
			}
			if got := m.Scopes.MemberScope("company", []string{"staff"}, "a@example.test"); got != tt.want {
				t.Errorf("MemberScope() = %q, want %q", got, tt.want)
			}
			for _, check := range []struct {
				scope string
				want  bool
			}{
				{ScopeApprove, tt.want == ScopeApprove},
				{ScopeShape, tt.want == ScopeApprove || tt.want == ScopeShape},
				{ScopeEdit, tt.want != ""},
				{"admin", false},
			} {
				if got := m.Scopes.AdmitsMember(check.scope, "company", []string{"staff"}, "a@example.test"); got != check.want {
					t.Errorf("AdmitsMember(%q) = %t, want %t", check.scope, got, check.want)
				}
			}
		})
	}
	if !ValidScope(ScopeApprove) || ValidScope("admin") {
		t.Error("ValidScope must accept approve and refuse admin")
	}
	if _, err := (*Scopes)(nil).AudienceFor("admin"); err == nil || !strings.Contains(err.Error(), "edit, shape, or approve") {
		t.Errorf("AudienceFor(admin) error = %v, want all three valid scope names", err)
	}
}

func TestParseServerDigest(t *testing.T) {
	const ok = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	m, err := Parse([]byte(`{"server":{"main":"server","args":["serve","-addr","$ADDR"],"digest":"` + ok + `"}}`))
	if err != nil || m.Server == nil || m.Server.Digest != ok {
		t.Fatalf("valid digest: %+v, %v", m.Server, err)
	}
	if m, err := Parse([]byte(`{"server":{"args":["-addr","$ADDR"]}}`)); err != nil || m.Server.Digest != "" {
		t.Fatalf("digest is optional: %+v, %v", m.Server, err)
	}
	for _, bad := range []string{"sha256:abc", "md5:" + ok[7:], ok[7:], "sha256:" + strings.ToUpper(ok[7:]), "sha256:" + ok[8:] + "g"} {
		if _, err := Parse([]byte(`{"server":{"args":["-addr","$ADDR"],"digest":"` + bad + `"}}`)); err == nil {
			t.Fatalf("malformed digest %q accepted", bad)
		}
	}
}

func TestParseServerData(t *testing.T) {
	m, err := Parse([]byte(`{"server":{"main":"cmd/server","args":["-addr","$ADDR","-data","$DATA"],"data":"app"}}`))
	if err != nil || m.Server.Data != DataApp {
		t.Fatalf("app data: %+v %v", m.Server, err)
	}
	if m, err := Parse([]byte(`{"server":{"args":["$ADDR"]}}`)); err != nil || m.Server.Data != "" {
		t.Fatalf("default data: %+v %v", m.Server, err)
	}
	if _, err := Parse([]byte(`{"server":{"args":["$ADDR"],"data":"shared"}}`)); err == nil || !strings.Contains(err.Error(), `"app"`) {
		t.Fatalf("unknown data value accepted: %v", err)
	}
}

func TestCopyDataMode(t *testing.T) {
	for _, tc := range []struct{ manifest, mode string }{
		{`{}`, DataOwn},
		{`{"copy":{}}`, DataOwn},
		{`{"copy":{"data":"own"}}`, DataOwn},
		{`{"copy":{"data":"upstream"}}`, DataUpstream},
		{`{"copy":{"data":"merge"},"server":{"args":["$ADDR"]}}`, DataMerge},
	} {
		m, err := Parse([]byte(tc.manifest))
		if err != nil || m.Copy.DataMode() != tc.mode {
			t.Errorf("Parse(%s) data mode = %q, %v, want %q", tc.manifest, m.Copy.DataMode(), err, tc.mode)
		}
	}
	for _, manifest := range []string{`{"copy":{"data":"shared"}}`, `{"copy":{"data":""}}`} {
		if _, err := Parse([]byte(manifest)); err == nil ||
			!strings.Contains(err.Error(), "unknown copy.data mode") || !strings.Contains(err.Error(), "vi shaped.json") {
			t.Errorf("Parse(%s) error = %v; want cause and fix", manifest, err)
		}
	}
}
