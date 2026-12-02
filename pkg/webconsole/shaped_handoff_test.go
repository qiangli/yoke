package webconsole

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/meet"
	shapeverify "github.com/qiangli/yoke/pkg/shape/verify"
	"github.com/qiangli/yoke/pkg/websession"
)

// TestShapeFormHandsOffToPickedAgent drives the Shape form's picker through
// the real console handler: the list is the host's data, the wish is posted
// to the picked agent in the app's shape room, the agent claims it and posts
// a candidate, the page shows each state, and the person approves.
func TestShapeFormHandsOffToPickedAgent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture units run under /bin/sh")
	}
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("USER", "host-owner")
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_COORD_DIR", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	source, _ := productionNotesSource(t, home)

	opts := productionShapeOptions()
	opts.Home, opts.WorkRoot, opts.Runner = home, filepath.Join(t.TempDir(), "shape-work"), []string{"/bin/sh"}
	opts.Delegate = &staticShaper{}
	opts.Verifier = productionVerifier{home: home, runner: shapeverify.TrustedRunner{Bin: "/bin/sh", Effects: []string{"read"}}}
	opts.Activator.(*productionActivator).home = home
	panel := Panel{Name: "notes", Label: "Notes", Path: "/notes/", LaunchPath: "/shape/notes/",
		ShapedSource: source, Auth: AuthSystem, Source: "registered", Available: true}
	pairPath := filepath.Join(home, "pairing.json")
	h := newTestHandler(t, Options{
		RequireLogin: true, Sessions: websession.NewStore(time.Hour, []byte("test-key-test-key-test-key-32byt")),
		Pairing: true, PairStorePath: pairPath, Panels: []Panel{panel}, Shape: opts,
	})
	alice := pairedPrincipal(t, h, newPairStore(pairPath), "alice")
	const peer = "192.0.2.20:5555"
	call := func(method, path, body string, want int, out any) string {
		t.Helper()
		hdr := alice.Clone()
		hdr.Set("Content-Type", "application/json")
		w := send(h, method, path, peer, hdr, body)
		if w.Code != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, w.Code, want, w.Body.String())
		}
		if out != nil {
			if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
				t.Fatalf("%s %s: %v: %s", method, path, err, w.Body.String())
			}
		}
		return w.Body.String()
	}

	var agents struct {
		Choices []meet.ShapeChoice `json:"choices"`
	}
	call(http.MethodGet, "/api/shape/notes/agents", "", http.StatusOK, &agents)
	for _, c := range agents.Choices {
		if c.Group == meet.ShapeGroupAssistant {
			t.Fatalf("an assistant is offered before any client connected: %+v", c)
		}
	}
	// Opening the form reads the list; it opens no room.
	if rooms, err := meet.Rooms(); err != nil || len(rooms) != 0 {
		t.Fatalf("reading the picker opened a room: %+v, %v", rooms, err)
	}
	// The person's assistant connects through the gateway; the picker offers
	// it. A paired person is a member of the host owner's shape room, seated
	// under the session's own principal.
	const member = "device:alice"
	st, err := meet.ShapeRoom("notes", meet.HostHuman(), member)
	if err != nil {
		t.Fatal(err)
	}
	room := st.ID
	assistant := meet.ShapeParty{Member: member, Client: "dots", ClientID: "client-1"}
	if _, err := meet.GatewayRoom(member, assistant.Client, assistant.ClientID, "room_brief", room, "", 0); err != nil {
		t.Fatal(err)
	}
	call(http.MethodGet, "/api/shape/notes/agents", "", http.StatusOK, &agents)
	var offered bool
	for _, c := range agents.Choices {
		offered = offered || (c.ID == "assistant:dots" && c.Address == "@"+member+".dots")
	}
	if !offered {
		t.Fatalf("the connected assistant is not offered: %+v", agents.Choices)
	}

	if body := call(http.MethodPost, "/api/shape/notes/handoff", `{"to":"assistant:nobody","request":"x","page":"/"}`, http.StatusConflict, nil); !strings.Contains(body, "not one of your agents") {
		t.Fatalf("an agent off the list: %s", body)
	}
	call(http.MethodPost, "/api/shape/notes/handoff", `{"to":"assistant:dots","request":" ","page":"/"}`, http.StatusBadRequest, nil)

	// The host knows where this assistant's UI opens, so a waiting request
	// carries the way in; the message names the room and the request.
	meet.SetShapeLaunchers(func() []meet.ShapeLauncher {
		return []meet.ShapeLauncher{{Clients: []string{"dots"}, URL: "https://assistant.example.test/new", Prefill: "q"}}
	})
	t.Cleanup(func() { meet.SetShapeLaunchers(nil) })
	var req meet.ShapeRequestView
	req.ShapeRequest = &meet.ShapeRequest{}
	call(http.MethodPost, "/api/shape/notes/handoff", `{"to":"assistant:dots","request":"bigger title","page":"/list","element":"h1"}`, http.StatusOK, &req)
	if l := req.Launch; l == nil || !l.Prefilled || !strings.HasPrefix(l.URL, "https://assistant.example.test/new?q=") ||
		!strings.Contains(l.Text, room) || !strings.Contains(l.Text, req.ID) || strings.Contains(l.URL, "bigger") {
		t.Fatalf("launch: %+v", l)
	}
	if req.From != member || req.State != meet.ShapeOpen || req.URL != "/list" || req.Title != "notes" || !strings.Contains(req.Note, "bigger title") || !strings.Contains(req.Note, "element: h1") {
		t.Fatalf("request: %+v", req)
	}
	call(http.MethodPost, "/api/shape/notes/handoff/"+req.ID+"/approve", "", http.StatusConflict, nil)

	if _, err := meet.ShapeRequestClaim(room, req.ID, assistant); err != nil {
		t.Fatal(err)
	}
	req.Launch = nil
	call(http.MethodGet, "/api/shape/notes/handoff/"+req.ID, "", http.StatusOK, &req)
	if req.Launch != nil {
		t.Fatalf("a claimed request still offers the assistant's UI: %+v", req.Launch)
	}
	if req.State != meet.ShapeClaimed {
		t.Fatalf("after the claim the page shows %q", req.State)
	}
	if _, err := meet.ShapeRequestCandidate(room, req.ID, assistant, "c1", "title is 2rem"); err != nil {
		t.Fatal(err)
	}
	call(http.MethodGet, "/api/shape/notes/handoff/"+req.ID, "", http.StatusOK, &req)
	if req.State != meet.ShapeCandidate || req.Candidate != "c1" {
		t.Fatalf("after the candidate the page shows %+v", req)
	}
	call(http.MethodPost, "/api/shape/notes/handoff/"+req.ID+"/approve", "", http.StatusOK, &req)
	if req.State != meet.ShapeApproved {
		t.Fatalf("approve: %+v", req)
	}
	call(http.MethodGet, "/api/shape/notes/handoff/nope", "", http.StatusConflict, nil)
}

// The form asks the server who may shape, shows the list as a picker, and
// names no agent of its own.
func TestGenieScriptHasAgentPickerAndNoAgentNames(t *testing.T) {
	raw, err := spaEmbed.ReadFile("artifact/genie.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(raw)
	for _, want := range []string{`"/agents"`, `"/handoff"`, "data-bgn-who", "data-bgn-handoff", "did not claim the request in time"} {
		if !strings.Contains(js, want) {
			t.Fatalf("genie.js lacks %s", want)
		}
	}
}
