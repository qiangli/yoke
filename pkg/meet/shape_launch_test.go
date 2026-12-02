package meet

import (
	"net/url"
	"strings"
	"testing"
)

func withShapeLaunchers(t *testing.T, ls ...ShapeLauncher) {
	t.Helper()
	SetShapeLaunchers(func() []ShapeLauncher { return ls })
	t.Cleanup(func() { SetShapeLaunchers(nil) })
}

// A request waiting for the person's own assistant says how to open that
// assistant's UI. The message names the room and the request and carries
// nothing of the wish; it is in the address only where the entry names a
// prefill parameter, and on the clipboard otherwise.
func TestShapeLaunchPrefillsOnlyWhereTheEntrySaysSo(t *testing.T) {
	st := shapeTestRoom(t)
	shapeSeenBy(t, st, shapeMember, "dots", "web", "plain")
	withShapeLaunchers(t,
		ShapeLauncher{Clients: []string{"Dots"}, URL: "https://assistant.example.test/new?hl=en", Prefill: "q"},
		ShapeLauncher{Clients: []string{"other", "web"}, URL: "https://web.example.test/chat"},
	)
	ask := func(to string) *ShapeRequest {
		t.Helper()
		return mustShape(t, st, shapeMember, "web", ShapeHandoff{Action: "request", To: to, Note: "a secret wish"})
	}

	req := ask("assistant:dots")
	view := ShapeView(req)
	l := view.Launch
	if l == nil || !l.Prefilled {
		t.Fatalf("launch: %+v", l)
	}
	u, err := url.Parse(l.URL)
	if err != nil || u.Scheme != "https" || u.Host != "assistant.example.test" || u.Path != "/new" || u.Query().Get("hl") != "en" {
		t.Fatalf("url: %q, %v", l.URL, err)
	}
	if got := u.Query().Get("q"); got != l.Text {
		t.Fatalf("prefill = %q, want the message %q", got, l.Text)
	}
	for _, want := range []string{req.ID, st.ID, "room_brief", "shape_handoff"} {
		if !strings.Contains(l.Text, want) {
			t.Fatalf("the message does not name %q: %s", want, l.Text)
		}
	}
	if strings.Contains(l.Text, "secret wish") || strings.Contains(l.URL, "secret") {
		t.Fatalf("the wish left the room: %s", l.URL)
	}
	if !strings.Contains(l.Hint, "press send") {
		t.Fatalf("hint: %q", l.Hint)
	}

	// No verified prefill: the address is the entry's own, and the form copies.
	l = ShapeLaunchFor(ask("assistant:web"))
	if l == nil || l.Prefilled || l.URL != "https://web.example.test/chat" || !strings.Contains(l.Text, st.ID) || !strings.Contains(l.Hint, "Paste it") {
		t.Fatalf("clipboard launch: %+v", l)
	}

	// No entry for the client, any-assistant requests and fleet agents: none.
	if l := ShapeLaunchFor(ask("assistant:plain")); l != nil {
		t.Fatalf("a client with no entry got a launch: %+v", l)
	}
	if l := ShapeLaunchFor(ask("assistant:*")); l != nil {
		t.Fatalf("a request for any assistant got a launch: %+v", l)
	}

	// Once claimed there is nothing to open: the assistant already has it.
	claimed := mustShape(t, st, shapeMember, "dots", ShapeHandoff{Action: "claim", ID: req.ID})
	if l := ShapeLaunchFor(claimed); l != nil {
		t.Fatalf("a claimed request still offers a launch: %+v", l)
	}
}

// Only a web address is ever handed to a form, and with no source there is
// no launch at all.
func TestShapeLaunchRefusesWhatIsNotAWebAddress(t *testing.T) {
	r := &ShapeRequest{ID: "r1", Room: "room-1", State: ShapeOpen, To: ShapeParty{Member: "m", Client: "dots"}}
	if l := ShapeLaunchFor(r); l != nil {
		t.Fatalf("launch with no source: %+v", l)
	}
	for _, raw := range []string{"javascript:alert(1)", "http://assistant.example.test/", "https://user:pw@assistant.example.test/", "file:///etc/passwd", "", "://"} {
		withShapeLaunchers(t, ShapeLauncher{Clients: []string{"dots"}, URL: raw, Prefill: "q"})
		if l := ShapeLaunchFor(r); l != nil {
			t.Fatalf("%q was offered: %+v", raw, l)
		}
	}
	withShapeLaunchers(t, ShapeLauncher{Clients: []string{"dots"}, URL: "http://127.0.0.1:8080/new"})
	if l := ShapeLaunchFor(r); l == nil || l.URL != "http://127.0.0.1:8080/new" {
		t.Fatalf("a loopback page (tests) was refused: %+v", l)
	}
}
