package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/boundary"
	"github.com/qiangli/yoke/pkg/cligw"
	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/toolcmd"
)

// capCLI is a fake cligw that answers a capability request the way the real
// slash path does: a chat completion plus the typed envelope and selection.
type capCLI struct {
	*fakeCLI
	mu       sync.Mutex
	hits     int
	shared   bool // the last call may start agents (cligw.WithAgentShared)
	may      bool // the same, for any caller (cligw.MayStartAgent)
	lastCap  string
	lastCall string
	lastAuth string
}

func (c *capCLI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	capText := r.Header.Get(cligw.CapabilityHeader)
	c.mu.Lock()
	c.shared, c.may = cligw.AgentShared(r.Context()), cligw.MayStartAgent(r.Context())
	c.mu.Unlock()
	if capText == "" {
		c.fakeCLI.ServeHTTP(w, r)
		return
	}
	c.mu.Lock()
	c.hits++
	c.lastCap, c.lastCall, c.lastAuth = capText, r.Header.Get(cligw.CallerHeader), r.Header.Get("Authorization")
	c.mu.Unlock()
	var req struct {
		Messages []struct{ Content string } `json:"messages"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	q := ""
	if len(req.Messages) > 0 {
		q = req.Messages[len(req.Messages)-1].Content
	}
	res := toolcmd.Result{Tool: "claude", Command: "deep-research", Mode: "print", Outcome: toolcmd.OutcomeSuccess,
		Text:      "REPORT for " + q + " [RFC 4193]",
		Selection: &toolcmd.Selection{Capability: capText, Vendor: "claude", Binding: "claude:opus5.5", Command: "deep-research", RemainingQuota: 0.5, MeasuredSamples: 1}}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"choices":              []map[string]any{{"message": map[string]string{"role": "assistant", "content": res.Text}}},
		"x_bashy_tool_command": res,
	})
}

func peerHarness(t *testing.T) (*harness, *capCLI, string) {
	t.Helper()
	peers := filepath.Join(t.TempDir(), "cligw", "peers.json")
	cli := &capCLI{fakeCLI: &fakeCLI{}}
	h := newHarness(t, func(o *Options) { o.CLI = cli; o.PeersFile = peers })
	return h, cli, peers
}

type memberFixture struct {
	mu   sync.Mutex
	rows []boundary.Member
}

func (f *memberFixture) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"members": f.rows})
}

func (f *memberFixture) set(rows ...boundary.Member) {
	f.mu.Lock()
	f.rows = append([]boundary.Member{}, rows...)
	f.mu.Unlock()
}

func memberPeerHarness(t *testing.T, members MemberAuthorizer) (*harness, string) {
	t.Helper()
	peers := filepath.Join(t.TempDir(), "cligw", "peers.json")
	h := newHarness(t, func(o *Options) {
		o.CLI = &capCLI{fakeCLI: &fakeCLI{}}
		o.PeersFile = peers
		o.Members = members
	})
	return h, peers
}

func TestMemberBoundPeerRemovalCircleOfflineAndLegacy(t *testing.T) {
	clock := time.Now().UTC()
	row := boundary.Member{Email: "bob@example.com", Circle: "family", Status: "active", Mutual: true}
	fixture := &memberFixture{}
	fixture.set(row)
	server := httptest.NewServer(fixture)
	client := &boundary.Client{BaseURL: server.URL, Token: "owner", HTTP: server.Client(), TTL: time.Second, Now: func() time.Time { return clock }}
	h, peers := memberPeerHarness(t, client)

	emailCred, err := MintPeerCredentialFor(peers, "bob", ShareAllow, row.Email, "", clock)
	if err != nil {
		t.Fatal(err)
	}
	if code, body := peerPost(t, h, "/v1/chat/completions", emailCred, nil); code != http.StatusOK {
		t.Fatalf("member peer = %d %s", code, body)
	}
	fixture.set()
	clock = clock.Add(2 * time.Second)
	if code, body := peerPost(t, h, "/v1/chat/completions", emailCred, nil); code != http.StatusForbidden || !strings.Contains(body, "not an active mutual member") {
		t.Fatalf("removed member = %d %s", code, body)
	}

	fixture.set(row)
	clock = clock.Add(2 * time.Second)
	circleCred, err := MintPeerCredentialFor(peers, "family", ShareAllow, row.Email, "family", clock)
	if err != nil {
		t.Fatal(err)
	}
	if code, body := peerPost(t, h, "/v1/chat/completions", circleCred, nil); code != http.StatusOK {
		t.Fatalf("circle peer = %d %s", code, body)
	}
	row.Circle = "team"
	fixture.set(row)
	clock = clock.Add(2 * time.Second)
	if code, body := peerPost(t, h, "/v1/chat/completions", circleCred, nil); code != http.StatusForbidden || !strings.Contains(body, "not an active mutual member") {
		t.Fatalf("changed circle = %d %s", code, body)
	}

	row.Circle = "family"
	fixture.set(row)
	clock = clock.Add(2 * time.Second)
	if code, body := peerPost(t, h, "/v1/chat/completions", circleCred, nil); code != http.StatusOK {
		t.Fatalf("warm member list = %d %s", code, body)
	}
	server.Close()
	clock = clock.Add(time.Hour)
	if code, body := peerPost(t, h, "/v1/chat/completions", circleCred, nil); code != http.StatusOK {
		t.Fatalf("1h offline = %d %s", code, body)
	}
	recs := h.b.audit.snapshot()
	last := recs[len(recs)-1]
	if !last.MemberListOffline || last.MemberListAgeMS == nil || *last.MemberListAgeMS != time.Hour.Milliseconds() {
		t.Fatalf("offline audit = %+v", last)
	}
	clock = clock.Add(24 * time.Hour)
	if code, body := peerPost(t, h, "/v1/chat/completions", circleCred, nil); code != http.StatusForbidden || !strings.Contains(body, "maximum 24h") {
		t.Fatalf("25h offline = %d %s", code, body)
	}

	legacy, err := MintPeerCredential(peers, "legacy", ShareAllow, clock)
	if err != nil {
		t.Fatal(err)
	}
	if code, body := peerPost(t, h, "/v1/chat/completions", legacy, nil); code != http.StatusOK {
		t.Fatalf("legacy peer changed = %d %s", code, body)
	}
}

func TestMemberBoundPeerLimitsStillApply(t *testing.T) {
	row := boundary.Member{Email: "bob@example.com", Circle: "family", Status: "active", Mutual: true}
	fixture := &memberFixture{}
	fixture.set(row)
	server := httptest.NewServer(fixture)
	t.Cleanup(server.Close)
	client := &boundary.Client{BaseURL: server.URL, Token: "owner", HTTP: server.Client()}
	h, peers := memberPeerHarness(t, client)
	cred, err := MintPeerCredentialFor(peers, "limited", ShareAllow, row.Email, "family", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := SetPeerLimits(peers, "limited", PeerLimits{RPM: 1}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if code, body := peerPost(t, h, "/v1/chat/completions", cred, nil); code != http.StatusOK {
		t.Fatalf("first request = %d %s", code, body)
	}
	if code, body := peerPost(t, h, "/v1/chat/completions", cred, nil); code != http.StatusTooManyRequests || !strings.Contains(body, LimitRPM) {
		t.Fatalf("second request = %d %s", code, body)
	}
}

type fixedMemberAuthorizer struct{ decision boundary.Decision }

func (f fixedMemberAuthorizer) Decide(context.Context, string, []string) (boundary.Decision, error) {
	return f.decision, nil
}

func TestPeerAddRefusesNonMember(t *testing.T) {
	oldPath, oldClient := peersPath, peerMemberClient
	path := filepath.Join(t.TempDir(), "peers.json")
	peersPath = func() (string, error) { return path, nil }
	peerMemberClient = func() (MemberAuthorizer, error) { return fixedMemberAuthorizer{}, nil }
	t.Cleanup(func() { peersPath, peerMemberClient = oldPath, oldClient })

	cmd := newPeerAddCmd()
	cmd.SetArgs([]string{"bob", "--email", "bob@example.com", "--share", "allow"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "not an active mutual member") {
		t.Fatalf("non-member add error = %v", err)
	}
	if ps, err := LoadPeerShares(path); err != nil || len(ps.Peers) != 0 {
		t.Fatalf("refused add wrote a peer: %+v err=%v", ps, err)
	}

	peerMemberClient = func() (MemberAuthorizer, error) {
		return fixedMemberAuthorizer{decision: boundary.Decision{Allowed: true}}, nil
	}
	cmd = newPeerAddCmd()
	cmd.SetOut(io.Discard)
	cmd.SetArgs([]string{"bob", "--email", "bob@example.com", "--circle", "family", "--share", "allow"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	ps, err := LoadPeerShares(path)
	if err != nil || ps.Peers["bob"].Email != "bob@example.com" || ps.Peers["bob"].Circle != "family" {
		t.Fatalf("member peer = %+v err=%v", ps.Peers["bob"], err)
	}
}

// A circle is any owner-defined name: llm peer add --circle with a custom
// slug is accepted when the mutual member currently carries that circle.
func TestPeerAddAcceptsCustomCircle(t *testing.T) {
	row := boundary.Member{Email: "bob@example.com", Circle: "hiking-club", Status: "active", Mutual: true}
	fixture := &memberFixture{}
	fixture.set(row)
	server := httptest.NewServer(fixture)
	t.Cleanup(server.Close)

	oldPath, oldClient := peersPath, peerMemberClient
	path := filepath.Join(t.TempDir(), "peers.json")
	peersPath = func() (string, error) { return path, nil }
	peerMemberClient = func() (MemberAuthorizer, error) {
		return &boundary.Client{BaseURL: server.URL, Token: "owner", HTTP: server.Client()}, nil
	}
	t.Cleanup(func() { peersPath, peerMemberClient = oldPath, oldClient })

	cmd := newPeerAddCmd()
	cmd.SetOut(io.Discard)
	cmd.SetArgs([]string{"bob", "--email", "bob@example.com", "--circle", "hiking-club", "--share", "allow"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	ps, err := LoadPeerShares(path)
	if err != nil || ps.Peers["bob"].Circle != "hiking-club" {
		t.Fatalf("custom circle peer = %+v err=%v", ps.Peers["bob"], err)
	}

	fixture.set(boundary.Member{Email: row.Email, Circle: "team", Status: "active", Mutual: true})
	cmd = newPeerAddCmd()
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"carol", "--email", "bob@example.com", "--circle", "hiking-club", "--share", "allow"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "not an active mutual member") {
		t.Fatalf("stale custom circle add err = %v", err)
	}
}

func peerPost(t *testing.T, h *harness, path, cred string, hdr map[string]string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", h.server.URL+path, strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"q"}]}`))
	req.Header.Set("Authorization", "Bearer "+cred)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestPeerCredentialShareAllowDenyRevoke(t *testing.T) {
	h, cli, peers := peerHarness(t)
	now := time.Now()
	cred, err := MintPeerCredential(peers, "codexhost", "", now)
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(peers); strings.Contains(string(data), cred) {
		t.Fatal("peers file stores the credential in clear")
	}
	if fi, _ := os.Stat(peers); fi.Mode().Perm() != 0o600 {
		t.Fatalf("peers file mode %v", fi.Mode().Perm())
	}
	capHdr := map[string]string{cligw.CapabilityHeader: "deep-research"}

	// Minted but not shared: deny by default, nothing reaches cligw.
	if code, body := peerPost(t, h, "/v1/chat/completions", cred, capHdr); code != http.StatusForbidden || strings.Contains(body, cred) {
		t.Fatalf("unshared peer: %d %s", code, body)
	}
	if err := SetPeerShare(peers, "codexhost", ShareAllow, now); err != nil {
		t.Fatal(err)
	}
	// Shared, but the capability is not on this peer's list of commands.
	if code, body := peerPost(t, h, "/v1/chat/completions", cred, capHdr); code != http.StatusForbidden || !strings.Contains(body, "bashy llm peer set codexhost --command deep-research") {
		t.Fatalf("capability outside the list: %d %s", code, body)
	}
	if err := SetPeerCommands(peers, "codexhost", []string{"review"}, now); err != nil {
		t.Fatal(err)
	}
	if code, body := peerPost(t, h, "/v1/chat/completions", cred, capHdr); code != http.StatusForbidden || !strings.Contains(body, "bashy llm peer set codexhost --command review --command deep-research") {
		t.Fatalf("capability outside a list: %d %s", code, body)
	}
	if err := SetPeerCommands(peers, "codexhost", []string{"review", "deep-research"}, now); err != nil {
		t.Fatal(err)
	}
	code, body := peerPost(t, h, "/v1/chat/completions", cred, capHdr)
	if code != http.StatusOK || !strings.Contains(body, "REPORT") {
		t.Fatalf("shared peer: %d %s", code, body)
	}
	cli.mu.Lock()
	if cli.lastAuth != "Bearer cli-token" {
		t.Fatalf("peer credential forwarded to cligw: %q", cli.lastAuth)
	}
	cli.mu.Unlock()
	recs := h.b.audit.snapshot()
	if got := recs[len(recs)-1].Principal; got != "peer:codexhost" {
		t.Fatalf("audit principal = %q, want peer:codexhost", got)
	}

	// A shared peer reaches inference only — never sticky, native or cligw management.
	for _, p := range []string{"/v1/sticky", "/api/pull", "/cligw/health"} {
		if code, _ := peerPost(t, h, p, cred, nil); code != http.StatusForbidden {
			t.Fatalf("peer reached %s: %d", p, code)
		}
	}
	// The Responses route (Codex's only wire since 0.162) is inference: the
	// gate must not 403 it; the broker routes it by model.
	for _, p := range []string{"/v1/responses", "/openai/v1/responses"} {
		if code, body := peerPost(t, h, p, cred, nil); code == http.StatusForbidden || code == http.StatusUnauthorized {
			t.Fatalf("shared peer refused on %s: %d %s", p, code, body)
		}
	}
	if code, _ := peerPost(t, h, "/v1/responses", "not-a-credential", nil); code != http.StatusUnauthorized {
		t.Fatalf("unknown bearer on /v1/responses: %d", code)
	}
	// The owner token is unchanged.
	if code, _ := peerPost(t, h, "/v1/chat/completions", testToken, capHdr); code != http.StatusOK {
		t.Fatalf("owner refused: %d", code)
	}

	if err := SetPeerShare(peers, "codexhost", ShareDeny, now); err != nil {
		t.Fatal(err)
	}
	if code, _ := peerPost(t, h, "/v1/chat/completions", cred, capHdr); code != http.StatusForbidden {
		t.Fatalf("denied peer: %d", code)
	}
	if err := RevokePeer(peers, "codexhost"); err != nil {
		t.Fatal(err)
	}
	if code, _ := peerPost(t, h, "/v1/chat/completions", cred, capHdr); code != http.StatusUnauthorized {
		t.Fatalf("revoked peer: %d", code)
	}
	cli.mu.Lock()
	defer cli.mu.Unlock()
	if cli.hits != 2 {
		t.Fatalf("cligw saw %d capability requests, want 2 (shared peer + owner)", cli.hits)
	}
}

func TestPeerCapabilityRefusedOnSticky(t *testing.T) {
	h, cli, peers := peerHarness(t)
	cred, _ := MintPeerCredential(peers, "p1", ShareAllow, time.Now())
	if err := SetPeerCommands(peers, "p1", []string{"deep-research"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	code, _ := peerPost(t, h, "/sticky/bench/v1/chat/completions", cred, map[string]string{cligw.CapabilityHeader: "deep-research"})
	if code != http.StatusBadRequest {
		t.Fatalf("capability on sticky: %d", code)
	}
	if cli.hits != 0 {
		t.Fatal("sticky capability reached cligw")
	}
}

// TestPeerCapabilityDispatchRoundTrip drives the caller half (toolcmd) at the
// real broker door: the report comes back attributed to the peer's selection.
func TestPeerCapabilityDispatchRoundTrip(t *testing.T) {
	h, cli, peers := peerHarness(t)
	cred, _ := MintPeerCredential(peers, "codexhost", ShareAllow, time.Now())
	if err := SetPeerCommands(peers, "codexhost", []string{"deep-research"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	conf, _ := json.Marshal(map[string]any{"peers": map[string]any{"dragon": map[string]string{"url": h.server.URL, "credential": cred}}})
	if err := os.MkdirAll(filepath.Join(home, "toolcmd"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "toolcmd", "peers.json"), conf, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := toolcmd.DispatchPeerCapability(t.Context(), "dragon", "deep-research", "codex", "ULA prefixes", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Text, "REPORT for ULA prefixes") || res.Selection == nil || res.Selection.Peer != "dragon" || res.Selection.Vendor != "claude" {
		t.Fatalf("round trip result: %+v", res)
	}
	cli.mu.Lock()
	if cli.lastCall != "codex" || cli.lastCap != "deep-research" {
		t.Fatalf("door saw caller %q capability %q", cli.lastCall, cli.lastCap)
	}
	cli.mu.Unlock()

	if err := RevokePeer(peers, "codexhost"); err != nil {
		t.Fatal(err)
	}
	_, err = toolcmd.DispatchPeerCapability(t.Context(), "dragon", "deep-research", "codex", "again", 0)
	if err == nil || !strings.Contains(err.Error(), "HTTP 401") || strings.Contains(err.Error(), cred) {
		t.Fatalf("revoked dispatch err = %v", err)
	}
}

func TestPeerNamedCommandAllowList(t *testing.T) {
	h, cli, peers := peerHarness(t)
	now := time.Now()
	cred, err := MintPeerCredential(peers, "codexhost", ShareAllow, now)
	if err != nil {
		t.Fatal(err)
	}
	filter := map[string]string{cligw.FilterHeader: "slash=review,tool=codex"}
	if code, _ := peerPost(t, h, "/v1/chat/completions", cred, filter); code != http.StatusForbidden {
		t.Fatalf("empty list: HTTP %d, want 403", code)
	}
	if err := SetPeerCommands(peers, "codexhost", []string{"review"}, now); err != nil {
		t.Fatal(err)
	}
	if code, _ := peerPost(t, h, "/v1/chat/completions", cred, filter); code == http.StatusForbidden {
		t.Fatalf("allowed slash: HTTP %d", code)
	}
	cli.mu.Lock()
	hits := cli.hits
	cli.mu.Unlock()
	if code, _ := peerPost(t, h, "/v1/chat/completions", cred, map[string]string{cligw.FilterHeader: "slash=deploy,tool=codex"}); code != http.StatusForbidden {
		t.Fatalf("unlisted slash: HTTP %d, want 403", code)
	}
	cli.mu.Lock()
	if cli.hits != hits {
		t.Fatal("denied slash reached cligw")
	}
	cli.mu.Unlock()
	if got := SlashName("tool=codex,slash=/review"); got != "review" {
		t.Fatalf("SlashName = %q", got)
	}
}

// The owner's yes belongs to one command list; the door reads it from there.
func TestPeerShareAgent(t *testing.T) {
	h, cli, peers := peerHarness(t)
	cred, err := MintPeerCredential(peers, "bob", ShareAllow, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	oldPath := peersPath
	peersPath = func() (string, error) { return peers, nil }
	t.Cleanup(func() { peersPath = oldPath })
	set := func(args ...string) (string, error) {
		var out strings.Builder
		cmd := newPeerSetCmd()
		cmd.SilenceUsage = true
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(append([]string{"bob"}, args...))
		err := cmd.Execute()
		return out.String(), err
	}
	shared := func() bool {
		t.Helper()
		if code, _ := peerPost(t, h, "/v1/chat/completions", cred, map[string]string{cligw.FilterHeader: "slash=plan"}); code == http.StatusForbidden {
			t.Fatalf("HTTP %d", code)
		}
		cli.mu.Lock()
		defer cli.mu.Unlock()
		return cli.shared
	}
	if _, err := set("--command", "plan"); err == nil || !strings.Contains(err.Error(), "bashy llm peer set bob --command plan --share-agent") {
		t.Fatalf("an agent command without the yes: %v", err)
	}
	if err := SetPeerCommands(peers, "bob", []string{"plan"}, time.Now()); err != nil { // a list from before the switch
		t.Fatal(err)
	}
	if shared() {
		t.Fatal("an earlier list starts agents")
	}
	if out, err := set("--share-agent"); err != nil || !strings.Contains(out, "warning: ") || !shared() {
		t.Fatalf("after the yes: %v %s", err, out)
	}
	if _, err := set("--share-agent=false"); err != nil || shared() {
		t.Fatalf("switched off: %v", err)
	}
	if _, err := set("--command", "plan", "--share-agent"); err != nil || !shared() {
		t.Fatalf("list with the yes: %v", err)
	}
	if err := SetPeerCommands(peers, "bob", []string{"plan"}, time.Now()); err != nil || shared() {
		t.Fatalf("a new list kept the old yes: %v", err)
	}
}

// Who asks travels to the program that answers, and an offered model takes the
// right to start agents away from the owner's own call.
func TestNoAgentReachesTheBackend(t *testing.T) {
	h, cli, _ := peerHarness(t)
	for _, header := range []string{"", "1"} {
		if code, body := peerPost(t, h, "/v1/chat/completions", testToken, map[string]string{cligw.NoAgentHeader: header}); code != http.StatusOK {
			t.Fatalf("%q: %d %s", header, code, body)
		}
		cli.mu.Lock()
		if cli.may != (header == "") {
			t.Errorf("header %q: may start an agent = %v", header, cli.may)
		}
		cli.mu.Unlock()
	}
	got := ""
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { // a grant's route is https only
		got = r.Header.Get(cligw.NoAgentHeader)
		fmt.Fprint(w, `{"choices":[{"message":{"content":"x"}}]}`)
	}))
	defer server.Close()
	prev := http.DefaultClient.Transport
	http.DefaultClient.Transport = server.Client().Transport
	t.Cleanup(func() { http.DefaultClient.Transport = prev })
	useFakeOutpost(t)
	grant, _ := json.Marshal(DoorGrant{Schema: GrantSchemaVersion, Door: "elsewhere", Peer: "here", CloudboxURL: server.URL + "/app/llm", Credential: "bpeer_first"})
	if out, err := runShareLLM(t, string(grant), "door", "import"); err != nil {
		t.Fatalf("import: %v\n%s", err, out)
	}
	for ctx, want := range map[context.Context]string{t.Context(): "", cligw.WithNoAgent(t.Context()): "1"} {
		if _, err := Call(ctx, CallRequest{Model: "m@elsewhere", Prompt: "p"}); err != nil || got != want {
			t.Errorf("offered model call: header %q, want %q, %v", got, want, err)
		}
	}
}

func TestPeerSetCommands(t *testing.T) {
	path := filepath.Join(t.TempDir(), "peers.json")
	if _, err := MintPeerCredential(path, "bob", ShareAllow, time.Now()); err != nil {
		t.Fatal(err)
	}
	oldPath := peersPath
	peersPath = func() (string, error) { return path, nil }
	t.Cleanup(func() { peersPath = oldPath })
	cmd := newPeerSetCmd()
	cmd.SetOut(io.Discard)
	cmd.SetArgs([]string{"bob", "--command", "review", "--command", "plan", "--share-agent"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	ps, err := LoadPeerShares(path)
	if err != nil || len(ps.Peers["bob"].Commands) != 2 {
		t.Fatalf("commands = %+v, err=%v", ps.Peers["bob"].Commands, err)
	}
	cmd = newPeerSetCmd()
	cmd.SetOut(io.Discard)
	cmd.SetArgs([]string{"bob", "--command="})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	ps, err = LoadPeerShares(path)
	if err != nil || len(ps.Peers["bob"].Commands) != 0 {
		t.Fatalf("cleared commands = %+v, err=%v", ps.Peers["bob"].Commands, err)
	}
}

// TestRevokedPeerViaCloudIs401: a revoked credential that arrives through the
// cloud satellite (forwarded-prefix header set) is still unauthenticated, 401;
// only the credential-less member offer path answers 403 (story c51f75794fb1).
func TestRevokedPeerViaCloudIs401(t *testing.T) {
	h, _, peers := peerHarness(t)
	cred, err := MintPeerCredential(peers, "codexhost", ShareAllow, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	viaCloud := map[string]string{coopauth.HdrForwardedPrefix: "/app/llm"}
	if err := RevokePeer(peers, "codexhost"); err != nil {
		t.Fatal(err)
	}
	if code, body := peerPost(t, h, "/v1/chat/completions", cred, viaCloud); code != http.StatusUnauthorized {
		t.Fatalf("revoked peer via cloud: %d %s", code, body)
	}
	if code, body := peerPost(t, h, "/v1/chat/completions", "not-a-credential", viaCloud); code != http.StatusUnauthorized {
		t.Fatalf("unknown bearer via cloud: %d %s", code, body)
	}
	req, _ := http.NewRequest("POST", h.server.URL+"/v1/chat/completions", strings.NewReader(`{"model":"auto","messages":[]}`))
	req.Header.Set(coopauth.HdrForwardedPrefix, "/app/llm")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("no credential via cloud (member offer path): %d", resp.StatusCode)
	}
}
