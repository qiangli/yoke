package coord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/room"
)

func TestClaimNamedResourceCLI(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASHY_COORD_DIR", dir)
	t.Setenv("BASHY_AGENT_ID", "codex-b")
	t.Setenv(EpisodeEnv, "ep-bbb")

	run := func(args ...string) string {
		t.Helper()
		cmd := NewClaimCmd(func() []string { return []string{"/w/bashy"} })
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("claim %v: %v\n%s", args, err, out.String())
		}
		return out.String()
	}
	if out := run("do1", "--intent", "leaf replay"); !strings.Contains(out, "do1 held on") {
		t.Fatalf("claim output = %q", out)
	}
	if out := run("list"); !strings.Contains(out, "do1") || !strings.Contains(out, "lease") {
		t.Fatalf("list output = %q", out)
	}
	run("release", "do1")
	claims, err := List(dir)
	if err != nil || len(claims) != 0 {
		t.Fatalf("after release: claims=%#v err=%v", claims, err)
	}
}

func TestClaimChildExitStatusPropagatesAndReleases(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASHY_COORD_DIR", dir)
	t.Setenv("BASHY_AGENT_ID", "codex-b")
	t.Setenv(EpisodeEnv, "ep-bbb")
	cmd := NewClaimCmd(func() []string { return []string{"/w/bashy"} })
	cmd.SetArgs([]string{"do1", "--", "sh", "-c", "exit 23"})
	err := cmd.Execute()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 23 {
		t.Fatalf("exit = %T %v, want child status 23", err, err)
	}
	c, l, err := AcquireAttached(dir, "do1", agentA(), "after child", 0)
	if err != nil {
		t.Fatalf("child-scoped hold was not released: %v", err)
	}
	if err := ReleaseAttached(dir, c, l); err != nil {
		t.Fatal(err)
	}
}

func TestClaimRequestNotifiesConflictingOwnerWithoutStealing(t *testing.T) {
	coordDir := t.TempDir()
	t.Setenv("BASHY_COORD_DIR", coordDir)
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	t.Setenv("BASHY_PRINCIPAL", "")
	t.Setenv("BASHY_AGENT_ID", "codex-b")
	t.Setenv(EpisodeEnv, "ep-bbb")

	if _, err := Acquire(coordDir, []string{"/w/bashy"}, agentA(), "integrating", false); err != nil {
		t.Fatal(err)
	}
	cmd := NewClaimCmd(func() []string { return []string{"/w/bashy"} })
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"request", "-m", "please merge my reviewed commit"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "sent to claude-a") || !strings.Contains(out.String(), "lock remains enforced") {
		t.Fatalf("request output = %q", out.String())
	}
	events, err := room.Timeline(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].To != "claude-a" || events[0].Principal != "codex-b" || events[0].Body != "please merge my reviewed commit" || events[0].Priority != "interrupt" {
		t.Fatalf("request event = %#v", events)
	}
	if _, err := Acquire(coordDir, []string{"/w/bashy"}, agentB(), "write anyway", false); err == nil {
		t.Fatal("request silently stole or released the owner's claim")
	}
}

// cliProvider is a registry whose entries claim under another kind: "appdir"
// is a path claim over /w/app, reachable bare, as the fleet resource noun is.
type cliProvider struct{}

func (cliProvider) Kind() Kind           { return Kind{Name: "clires", Match: MatchName, Domain: "clires"} }
func (cliProvider) Exists(n string) bool { return n == "appdir" }
func (cliProvider) Members(string) ([]string, error) {
	return []string{"/w/app"}, nil
}
func (cliProvider) EffectiveKind(n string) (Kind, bool) {
	if n != "appdir" {
		return Kind{}, false
	}
	return LookupKind("path")
}
func (cliProvider) MapBare(n string) (Ref, bool) {
	if n != "appdir" {
		return Ref{}, false
	}
	return Ref{Kind: "clires", Name: "appdir"}, true
}

// cliEnv points the CLI at a fresh ledger as codex-b.
func cliEnv(t *testing.T) string {
	t.Helper()
	dir := ledger(t)
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	t.Setenv("BASHY_PRINCIPAL", "")
	t.Setenv("BASHY_AGENT_ID", "codex-b")
	t.Setenv(EpisodeEnv, "ep-bbb")
	RegisterProvider(cliProvider{})
	return dir
}

// runClaim executes the claim CLI and returns stdout, stderr and the error.
func runClaim(ctx context.Context, args ...string) (string, string, error) {
	cmd := NewClaimCmd(func() []string { return []string{"/w/bashy"} })
	var out, errb bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errb)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(ctx)
	return out.String(), errb.String(), err
}

func TestClaimTargetForms(t *testing.T) {
	dir := cliEnv(t)
	ctx := context.Background()
	hold := func(args ...string) *Claim {
		t.Helper()
		if _, _, err := runClaim(ctx, args...); err != nil {
			t.Fatalf("claim %v: %v", args, err)
		}
		claims, err := List(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(claims) != 1 {
			t.Fatalf("claim %v: %d claims", args, len(claims))
		}
		c := claims[0]
		if err := ReleaseRef(ctx, c.Address(), Self(), 0); err != nil {
			t.Fatal(err)
		}
		return c
	}

	// A bare name nothing registers is the ad-hoc name claim, on the same file
	// as before the registry existed.
	if _, _, err := runClaim(ctx, "do1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(resourceClaimPath(dir, "do1")); err != nil {
		t.Fatalf("bare name is not on the legacy claim file: %v", err)
	}
	if _, _, err := runClaim(ctx, "release", "do1"); err != nil {
		t.Fatal(err)
	}

	if c := hold("name:do2"); c.Kind != KindName || c.Resource != "do2" {
		t.Fatalf("name:do2 = %+v", c)
	}
	if c := hold("path:/w/app"); c.Kind != "path" || len(c.Members) != 1 || c.Members[0] != "/w/app" {
		t.Fatalf("path:/w/app = %+v", c)
	}
	// --kind claims ad hoc, taking the name literally (colons and all).
	if c := hold("--kind", "path", "/w/app"); c.Kind != "path" || c.Resource != "/w/app" {
		t.Fatalf("--kind path /w/app = %+v", c)
	}
	if c := hold("--kind", "thing", "a:b"); c.Kind != "thing" || c.Resource != "a:b" {
		t.Fatalf("--kind thing a:b = %+v", c)
	}
	// A registered resource resolves bare, by its registry kind and members.
	c := hold("appdir")
	if c.Kind != "path" || c.Address().String() != "clires:appdir" || c.Members[0] != "/w/app" {
		t.Fatalf("bare registered resource = %+v", c)
	}
	// Registry-derived kinds take kind:NAME directly.
	if c := hold("clires:appdir"); c.Kind != "path" {
		t.Fatalf("clires:appdir = %+v", c)
	}
	// And no argument is the project: a repo claim over the roots closure.
	if _, _, err := runClaim(ctx); err != nil {
		t.Fatal(err)
	}
	claims, _ := List(dir)
	if len(claims) != 1 || claims[0].Kind != kindRepo || claims[0].Resource != "" || claims[0].Roots[0] != "/w/bashy" {
		t.Fatalf("project claim = %+v", claims)
	}
}

func TestClaimReleaseRefreshEpoch(t *testing.T) {
	cliEnv(t)
	ctx := context.Background()
	if _, _, err := runClaim(ctx, "model:gpt-x"); err != nil {
		t.Fatal(err)
	}
	out, _, err := runClaim(ctx, "refresh", "model:gpt-x", "--epoch", "1")
	if err != nil || !strings.Contains(out, "refreshed model:gpt-x (epoch 1)") {
		t.Fatalf("refresh = %q %v", out, err)
	}
	if _, _, err := runClaim(ctx, "refresh", "model:gpt-x"); err != nil {
		t.Fatalf("epoch 0 is my current claim: %v", err)
	}
	if _, _, err := runClaim(ctx, "refresh", "model:gpt-x", "--epoch", "7"); !errors.Is(err, ErrFenced) {
		t.Fatalf("stale refresh = %v, want ErrFenced", err)
	}
	if _, _, err := runClaim(ctx, "release", "model:gpt-x", "--epoch", "7"); !errors.Is(err, ErrFenced) {
		t.Fatalf("stale release = %v, want ErrFenced", err)
	}
	if _, _, err := runClaim(ctx, "refresh", "nothing-here"); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("refresh of an unheld claim = %v, want ErrNotHeld", err)
	}
	if _, _, err := runClaim(ctx, "release", "model:gpt-x", "--epoch", "1"); err != nil {
		t.Fatal(err)
	}
	// Re-acquiring after a release is a new epoch.
	if out, _, err := runClaim(ctx, "model:gpt-x"); err != nil || !strings.Contains(out, "epoch 2") {
		t.Fatalf("reacquire = %q %v", out, err)
	}
	// Epoch 0 release drops my current claim.
	if _, _, err := runClaim(ctx, "release", "model:gpt-x"); err != nil {
		t.Fatal(err)
	}
	if claims, _ := List(DefaultDir()); len(claims) != 0 {
		t.Fatalf("claims after release: %+v", claims)
	}
}

func TestClaimConflictExitsNineAndPrintsExplanation(t *testing.T) {
	cliEnv(t)
	ctx := context.Background()
	if _, err := AcquireRef(ctx, Request{Ref: ParseRef("do1"), Holder: agentA(), Intent: "leaf replay"}); err != nil {
		t.Fatal(err)
	}
	out, errb, err := runClaim(ctx, "do1")
	var ec interface{ ExitCode() int }
	if !errors.As(err, &ec) || ec.ExitCode() != ExitConflict {
		t.Fatalf("err = %v, want exit %d", err, ExitConflict)
	}
	if out != "" || !strings.Contains(errb, "claude-a already holds name:do1") || !strings.Contains(errb, "bashy claim request name:do1") {
		t.Fatalf("stdout=%q stderr=%q", out, errb)
	}
	out, errb, err = runClaim(ctx, "do1", "--json")
	if !errors.As(err, &ec) || ec.ExitCode() != ExitConflict || errb != "" {
		t.Fatalf("json: err=%v stderr=%q", err, errb)
	}
	var doc struct {
		Schema   string `json:"schema_version"`
		Holder   string
		Resource string
		Kind     string
		Contacts []string
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("not json: %v\n%s", err, out)
	}
	if doc.Schema != "bashy-claim-conflict-v1" || doc.Holder != "claude-a" || doc.Resource != "name:do1" || len(doc.Contacts) == 0 {
		t.Fatalf("doc = %+v", doc)
	}
	// A child-scoped hold refuses the same way.
	if _, err := AcquireRef(ctx, Request{Ref: ParseRef("path:/w/app"), Holder: agentA()}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runClaim(ctx, "path:/w/app/x", "--", "true"); !errors.As(err, &ec) || ec.ExitCode() != ExitConflict {
		t.Fatalf("attached conflict err = %v", err)
	}
}

func TestClaimRequestRoutesToResourceHolder(t *testing.T) {
	cliEnv(t)
	ctx := context.Background()
	var sent []bus.Notification
	old := claimPublish
	claimPublish = func(n bus.Notification) error { sent = append(sent, n); return nil }
	t.Cleanup(func() { claimPublish = old })

	holder := principal.Ref{Name: "claude-a", Episode: "ep-aaa", Host: "h"}
	if _, err := AcquireRef(ctx, Request{Ref: ParseRef("appdir"), Holder: holder}); err != nil {
		t.Fatal(err)
	}
	// By bare registered name, by kind:NAME, and through a member the claim covers.
	for _, args := range [][]string{
		{"request", "appdir", "-m", "need the app dir"},
		{"request", "clires:appdir", "-m", "need the app dir"},
		{"request", "--kind", "path", "/w/app/sub", "-m", "need the app dir"},
	} {
		sent = nil
		out, _, err := runClaim(ctx, args...)
		if err != nil || !strings.Contains(out, "sent to claude-a") {
			t.Fatalf("%v: out=%q err=%v", args, out, err)
		}
		if len(sent) != 1 || sent[0].To != "claude-a" || sent[0].Principal != "codex-b" ||
			sent[0].Body != "need the app dir" || sent[0].Priority != bus.DeliveryInterrupt {
			t.Fatalf("%v: sent = %+v", args, sent)
		}
	}
	sent = nil
	if _, _, err := runClaim(ctx, "request", "appdir"); err != nil || len(sent) != 1 ||
		!strings.Contains(sent[0].Body, "clires:appdir") {
		t.Fatalf("default message: %+v %v", sent, err)
	}
	// Nobody holds it: nothing is sent.
	sent = nil
	if _, _, err := runClaim(ctx, "request", "do-free"); err == nil || len(sent) != 0 {
		t.Fatalf("request for an unheld target: err=%v sent=%+v", err, sent)
	}
	if _, _, err := runClaim(ctx, "request", "appdir"); err != nil {
		t.Fatal(err)
	}
	// The request never steals.
	if _, err := AcquireRef(ctx, Request{Ref: ParseRef("appdir"), Holder: agentB()}); !isConflict(err) {
		t.Fatalf("request released the holder's claim: %v", err)
	}
}

// shellFields splits a printed command the way a shell would, enough for the
// quoting Contacts emits: single quotes, double quotes, backslash-quote.
func shellFields(s string) []string {
	var out []string
	var cur strings.Builder
	var quote rune
	in := false
	for _, r := range s {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			cur.WriteRune(r)
		case r == '\'' || r == '"':
			quote, in = r, true
		case r == ' ':
			if in {
				out = append(out, cur.String())
				cur.Reset()
				in = false
			}
		default:
			cur.WriteRune(r)
			in = true
		}
	}
	if in {
		out = append(out, cur.String())
	}
	return out
}

// Every `bashy claim ...` line a Conflict prints must parse with the CLI and
// act on the claim it was printed for.
func TestConflictContactsParseWithClaimCmd(t *testing.T) {
	dir := cliEnv(t)
	var sent []bus.Notification
	old := claimPublish
	claimPublish = func(n bus.Notification) error { sent = append(sent, n); return nil }
	t.Cleanup(func() { claimPublish = old })
	ctx := context.Background()

	if _, err := Acquire(dir, []string{"/w/bashy"}, agentA(), "project", false); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"do1", "path:/w/my app", "appdir", "model:gpt-x"} {
		if _, err := AcquireRef(ctx, Request{Ref: ParseRef(ref), Holder: agentA()}); err != nil {
			t.Fatal(err)
		}
	}
	claims, err := List(dir)
	if err != nil || len(claims) != 5 {
		t.Fatalf("claims = %d %v", len(claims), err)
	}
	for _, c := range claims {
		conflict := &Conflict{Claim: c}
		lines := 0
		for _, line := range conflict.Contacts() {
			f := shellFields(line)
			if len(f) < 2 || f[0] != "bashy" || f[1] != "claim" {
				continue
			}
			lines++
			sent = nil
			wctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
			_, _, err := runClaim(wctx, f[2:]...)
			cancel()
			switch f[2] {
			case "request":
				if err != nil || len(sent) != 1 || sent[0].To != "claude-a" {
					t.Fatalf("%q: err=%v sent=%+v", line, err, sent)
				}
			default:
				// A wait on a held claim runs until its deadline; anything
				// else is a parse error or a claim on the wrong thing.
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("%q: err=%v, want to wait on the holder", line, err)
				}
			}
		}
		if lines != 2 {
			t.Fatalf("%s: %d claim lines in %q", shown(c), lines, conflict.Contacts())
		}
	}
	// The explanation's own release hint parses too.
	for _, c := range claims {
		if c.Resource == "" {
			continue
		}
		for _, line := range strings.Split((&Conflict{Claim: c}).Error(), "\n") {
			if f := shellFields(strings.TrimSpace(line)); len(f) >= 4 && f[1] == "claim" && f[2] == "release" {
				if want := c.Address().String(); f[3] != want {
					t.Fatalf("release hint %q targets %q, want %q", line, f[3], want)
				}
			}
		}
	}
}

type enumBackend struct {
	*memBackend
	claims []*Claim
}

func (b enumBackend) Claims() ([]*Claim, error) { return b.claims, nil }

func TestClaimListKindEpochAndBackends(t *testing.T) {
	dir := cliEnv(t)
	ctx := context.Background()
	RegisterKind(Kind{Name: "test-clilist", Match: MatchName})
	RegisterBackend("test-clilist", enumBackend{memBackend: &memBackend{m: map[string]*Claim{}}, claims: []*Claim{{
		SchemaVersion: SchemaVersion, Kind: "test-clilist", Resource: "408", Mode: ModeLease, Epoch: 3,
		Holder: agentA(), Intent: "sprint seat", AcquiredAt: time.Now(), Heartbeat: time.Now(),
	}}})
	t.Cleanup(func() { RegisterBackend("test-clilist", nil) })
	if _, _, err := runClaim(ctx, "do1", "--intent", "leaf replay"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runClaim(ctx, "path:/w/app"); err != nil {
		t.Fatal(err)
	}

	out, _, err := runClaim(ctx, "list", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Idle     string
		Kind     string
		Epoch    uint64
		Resource string
	}
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	got := map[string]uint64{}
	for _, r := range rows {
		if r.Idle == "" {
			t.Errorf("missing idle duration: %s", r.Kind)
		}
		if r.Kind == "" {
			t.Fatalf("row without kind: %s", out)
		}
		got[r.Kind+":"+r.Resource] = r.Epoch
	}
	if len(rows) != 3 || got["name:do1"] != 1 || got["path:/w/app"] != 1 || got["test-clilist:408"] != 3 {
		t.Fatalf("rows = %v\n%s", got, out)
	}

	out, _, err = runClaim(ctx, "list")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 || strings.Fields(lines[0])[1] != "KIND" || !strings.Contains(lines[0], "EPOCH") || !strings.Contains(lines[0], "IDLE") {
		t.Fatalf("list = %q", out)
	}
	for _, want := range []string{"test-clilist:408", "sprint seat", "do1", "leaf replay"} {
		if !strings.Contains(out, want) {
			t.Fatalf("list lacks %q:\n%s", want, out)
		}
	}
	_ = dir
}

// claimTarget resolves what a printed `bashy claim ...` line would act on,
// through the real command: cobra finds the subcommand and parses its flags,
// and targetRef reads the remaining argument exactly as the RunE does.
func claimTarget(t *testing.T, words []string) (Ref, bool) {
	t.Helper()
	root := NewClaimCmd(func() []string { return []string{"/w/bashy"} })
	sub, rest, err := root.Find(words)
	if err != nil {
		t.Fatalf("bashy claim %v: find: %v", words, err)
	}
	if err := sub.ParseFlags(rest); err != nil {
		t.Fatalf("bashy claim %v: flags: %v", words, err)
	}
	pos := sub.Flags().Args()
	if err := sub.ValidateArgs(pos); err != nil {
		t.Fatalf("bashy claim %v: args: %v", words, err)
	}
	if len(pos) == 0 {
		return Ref{}, false
	}
	return targetRef(sub, pos[0]), true
}

// Every `bashy claim` line a refusal prints must address the claim it was
// printed for — parsed by the real command, resolved against the ledger by the
// same lookup an acquisition uses, and from a directory that is not the
// holder's. A bare "kind:name" cannot carry two of these forms: a kind of ONE
// letter reads back as a drive-letter name, and a project claim has no ref at
// all, so a line without a target silently means the CALLER's project.
func TestContactsAddressTheConflictingClaim(t *testing.T) {
	dir := cliEnv(t)
	ctx := context.Background()

	// A project claim somewhere else entirely: the caller's own roots are
	// /w/bashy, so a target-less line would never reach this holder.
	if _, err := Acquire(dir, []string{"/w/other"}, agentA(), "integrating", false); err != nil {
		t.Fatal(err)
	}
	for _, r := range []Ref{
		{Kind: "x", Name: "foo"}, // a kind of one letter
		{Kind: "name", Name: "do1"},
		{Kind: "path", Name: "/w/my app"},
		{Kind: "thing", Name: "a:b"},
		{Kind: "clires", Name: "appdir"},
	} {
		if _, err := AcquireRef(ctx, Request{Ref: r, Holder: agentA()}); err != nil {
			t.Fatalf("hold %s: %v", r, err)
		}
	}
	claims, err := List(dir)
	if err != nil || len(claims) != 6 {
		t.Fatalf("claims = %d %v", len(claims), err)
	}

	for _, c := range claims {
		conflict := &Conflict{Claim: c}
		lines := 0
		for _, line := range conflict.Contacts() {
			f := shellFields(line)
			if len(f) < 2 || f[0] != "bashy" || f[1] != "claim" {
				continue
			}
			lines++
			ref, ok := claimTarget(t, f[2:])
			if !ok {
				t.Fatalf("%s: %q names no target, so it acts on the caller's own project", shown(c), line)
			}
			// The parsed target must find THIS claim, by the acquisition's own
			// conflict rules — same key, or an intersecting path set.
			var got *Conflict
			err := ConflictFor(ctx, Self(), Use{Kind: ref.Kind, Name: ref.Name})
			if !errors.As(err, &got) {
				t.Fatalf("%s: %q resolves to %s, which conflicts with nothing: %v", shown(c), line, ref, err)
			}
			if got.Claim.key() != c.key() {
				t.Fatalf("%s: %q resolves to %s, which addresses %s", shown(c), line, ref, shown(got.Claim))
			}
		}
		if lines != 2 {
			t.Fatalf("%s: %d claim lines in %q", shown(c), lines, conflict.Contacts())
		}
	}
}

// A refusal by a project claim must be reachable from a DIFFERENT project: the
// printed request has to carry the conflicting path set, or it asks about the
// caller's own project and finds nobody.
func TestProjectContactsReachHolderFromAnotherProject(t *testing.T) {
	dir := cliEnv(t)
	ctx := context.Background()
	var sent []bus.Notification
	old := claimPublish
	claimPublish = func(n bus.Notification) error { sent = append(sent, n); return nil }
	t.Cleanup(func() { claimPublish = old })

	if _, err := Acquire(dir, []string{"/w/other"}, agentA(), "integrating", false); err != nil {
		t.Fatal(err)
	}
	// The refusal a caller in /w/bashy gets when it reaches into /w/other.
	err := ConflictFor(ctx, Self(), Use{Kind: "path", Name: "/w/other/file"})
	var conflict *Conflict
	if !errors.As(err, &conflict) {
		t.Fatalf("reaching into another project's claim = %v, want a conflict", err)
	}
	for _, line := range conflict.Contacts() {
		f := shellFields(line)
		if len(f) < 3 || f[1] != "claim" || f[2] != "request" {
			continue
		}
		sent = nil
		if out, _, err := runClaim(ctx, f[2:]...); err != nil || !strings.Contains(out, "sent to claude-a") {
			t.Fatalf("%q: out=%q err=%v", line, out, err)
		}
		if len(sent) != 1 || sent[0].To != "claude-a" {
			t.Fatalf("%q: sent = %+v", line, sent)
		}
	}
	// And the wait form holds off on the OTHER project, never the caller's own.
	wctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	if _, _, err := runClaim(wctx, "--kind", "path", "/w/other", "--wait", "30m"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wait on the conflicting project = %v, want to wait on the holder", err)
	}
}

// `claim request` answers "who do I ask?", which is the acquisition's question,
// not Guard's: an announce-mode hold is advisory for a Guard and a hard refusal
// for an Acquire, so the request has to see it.
func TestClaimRequestReachesAnnounceHolder(t *testing.T) {
	cliEnv(t)
	ctx := context.Background()
	var sent []bus.Notification
	old := claimPublish
	claimPublish = func(n bus.Notification) error { sent = append(sent, n); return nil }
	t.Cleanup(func() { claimPublish = old })

	if _, err := AcquireRef(ctx, Request{
		Ref: ParseRef("do1"), Holder: agentA(), Mode: ModeAnnounce, Intent: "long eval",
	}); err != nil {
		t.Fatal(err)
	}
	// The announcement still blocks an acquisition and still waves a Guard through.
	if _, err := AcquireRef(ctx, Request{Ref: ParseRef("do1"), Holder: Self()}); !isConflict(err) {
		t.Fatalf("acquire over an announcement = %v, want a conflict", err)
	}
	if err := Guard(ctx, Self(), Use{Kind: KindName, Name: "do1"}); err != nil {
		t.Fatalf("announcements are advisory for Guard: %v", err)
	}
	out, _, err := runClaim(ctx, "request", "do1", "-m", "need it for a 5 minute eval")
	if err != nil || !strings.Contains(out, "sent to claude-a") {
		t.Fatalf("request to an announce holder: out=%q err=%v", out, err)
	}
	if len(sent) != 1 || sent[0].To != "claude-a" {
		t.Fatalf("sent = %+v", sent)
	}
}

// A project release carries the same fencing token a named one does: a release
// delayed from a hold the caller has since released and retaken must fail
// rather than drop the newer claim.
func TestClaimProjectReleaseHonoursEpoch(t *testing.T) {
	dir := cliEnv(t)
	ctx := context.Background()
	for _, args := range [][]string{nil, {"release"}, nil} {
		if _, _, err := runClaim(ctx, args...); err != nil {
			t.Fatalf("claim %v: %v", args, err)
		}
	}
	claims, err := List(dir)
	if err != nil || len(claims) != 1 || claims[0].Epoch != 2 {
		t.Fatalf("retaken project claim = %+v %v", claims, err)
	}
	if _, _, err := runClaim(ctx, "release", "--epoch", "1"); !errors.Is(err, ErrFenced) {
		t.Fatalf("stale project release = %v, want ErrFenced", err)
	}
	if claims, _ := List(dir); len(claims) != 1 {
		t.Fatalf("a stale release dropped the live claim: %+v", claims)
	}
	if _, _, err := runClaim(ctx, "release", "--epoch", "2"); err != nil {
		t.Fatalf("release at the current epoch: %v", err)
	}
	if claims, _ := List(dir); len(claims) != 0 {
		t.Fatalf("claims after release: %+v", claims)
	}
	// Epoch 0 stays "my current claim", whatever its epoch.
	if _, _, err := runClaim(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runClaim(ctx, "release"); err != nil {
		t.Fatal(err)
	}
	if claims, _ := List(dir); len(claims) != 0 {
		t.Fatalf("claims after a plain release: %+v", claims)
	}
}

func TestRegisteredResourceLabelIdenticalInClaimListRelease(t *testing.T) {
	dir := cliEnv(t)
	ctx := context.Background()

	// "appdir" is registered via cliProvider (kind "clires").
	// 1. Claim using bare registered resource name:
	outClaim, _, err := runClaim(ctx, "appdir")
	if err != nil {
		t.Fatalf("claim appdir: %v", err)
	}
	wantLabel := "clires:appdir"
	if !strings.Contains(outClaim, "claim: "+wantLabel+" held on") {
		t.Fatalf("claim output = %q, want label %q", outClaim, wantLabel)
	}

	// 2. List shows the identical registered resource label:
	outList, _, err := runClaim(ctx, "list")
	if err != nil {
		t.Fatalf("claim list: %v", err)
	}
	if !strings.Contains(outList, wantLabel) {
		t.Fatalf("list output = %q, want label %q", outList, wantLabel)
	}

	// 3. Release using bare registered resource name renders the identical label:
	outRelease, _, err := runClaim(ctx, "release", "appdir")
	if err != nil {
		t.Fatalf("claim release appdir: %v", err)
	}
	wantRelease := fmt.Sprintf("claim: released %s\n", wantLabel)
	if outRelease != wantRelease {
		t.Fatalf("release output = %q, want %q", outRelease, wantRelease)
	}
	if claims, err := List(dir); err != nil || len(claims) != 0 {
		t.Fatalf("claims after release = %+v %v, want 0", claims, err)
	}

	// 4. Also verify explicit kind:name form:
	if _, _, err := runClaim(ctx, "clires:appdir"); err != nil {
		t.Fatalf("claim clires:appdir: %v", err)
	}
	outRelExplicit, _, err := runClaim(ctx, "release", "clires:appdir")
	if err != nil {
		t.Fatalf("release clires:appdir: %v", err)
	}
	if outRelExplicit != wantRelease {
		t.Fatalf("explicit release output = %q, want %q", outRelExplicit, wantRelease)
	}

	// 5. Ad-hoc and --kind targets remain preserved:
	// Ad-hoc bare name "do1":
	if _, _, err := runClaim(ctx, "do1"); err != nil {
		t.Fatalf("claim do1: %v", err)
	}
	outRelAdHoc, _, err := runClaim(ctx, "release", "do1")
	if err != nil {
		t.Fatalf("release do1: %v", err)
	}
	if outRelAdHoc != "claim: released name:do1\n" {
		t.Fatalf("ad-hoc release output = %q, want 'claim: released name:do1\\n'", outRelAdHoc)
	}

	// --kind path /w/app:
	if _, _, err := runClaim(ctx, "--kind", "path", "/w/app"); err != nil {
		t.Fatalf("claim --kind path /w/app: %v", err)
	}
	outRelKind, _, err := runClaim(ctx, "release", "--kind", "path", "/w/app")
	if err != nil {
		t.Fatalf("release --kind path /w/app: %v", err)
	}
	if outRelKind != "claim: released path:/w/app\n" {
		t.Fatalf("--kind release output = %q, want 'claim: released path:/w/app\\n'", outRelKind)
	}
}

func TestClaimShowReadsHeldClaimWithoutAcquiring(t *testing.T) {
	dir := cliEnv(t)
	ctx := context.Background()
	if _, _, err := runClaim(ctx, "appdir"); err != nil {
		t.Fatal(err)
	}
	before, err := List(dir)
	if err != nil || len(before) != 1 {
		t.Fatalf("claim before show: %+v %v", before, err)
	}
	out, _, err := runClaim(ctx, "show", "clires:appdir", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var got Claim
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if got.Resource != "appdir" || got.Epoch != before[0].Epoch {
		t.Fatalf("show returned another claim: %+v", got)
	}
	after, err := List(dir)
	if err != nil || len(after) != 1 || after[0].Rev != before[0].Rev {
		t.Fatalf("show mutated claims: %+v %v", after, err)
	}
	if _, _, err := runClaim(ctx, "show", "missing", "--json"); err == nil {
		t.Fatal("missing claim was shown")
	}
}

func TestStoppedTurnClaimList(t *testing.T) {
	cliEnv(t)
	ctx := context.Background()
	if _, _, err := runClaim(ctx, "do1", "--intent", "fixture"); err != nil {
		t.Fatal(err)
	}
	c := room.Card{ID: "codex-b", PID: os.Getpid(), Joined: time.Now().UTC().Format(time.RFC3339Nano)}
	if err := room.Join(c); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"limit", "error", "terminal", ""} {
		var stop *room.TurnStop
		if state != "" {
			stop = &room.TurnStop{State: state, Reason: "test", Since: time.Now()}
		}
		if err := room.SetTurn(c, stop); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"list"}, {"list", "--json"}} {
			out, _, err := runClaim(ctx, args...)
			if err != nil || strings.Contains(out, "stopped ("+state+")") != (stop != nil) || stop == nil && strings.Contains(out, "stopped") {
				t.Fatal(state, out, err)
			}
		}
	}
}

func TestClaimPathFileAliases(t *testing.T) {
	cliEnv(t)
	t.Chdir(t.TempDir())
	if err := os.WriteFile("File", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("File", "link"); err != nil {
		t.Skip(err)
	}
	for _, args := range [][]string{{"path:link"}, {"show", "path:File"}, {"refresh", "path:./File"}, {"release", "path:File"}} {
		if _, _, err := runClaim(t.Context(), args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
}

func TestReleaseNothingHeld(t *testing.T) {
	ledger(t)
	for _, args := range [][]string{{"release"}, {"release", "unused"}, {"release", "path:unused"}} {
		cmd := NewClaimCmd(nil)
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil || !strings.Contains(out.String(), "nothing held under this name") || strings.Contains(out.String(), "released") {
			t.Errorf("%v: %q, %v", args, out.String(), err)
		}
	}
}

func TestOlderRelativeClaimUpdate(t *testing.T) {
	dir := ledger(t)
	ref := Ref{"path", "sub"}
	c := &Claim{SchemaVersion: SchemaVersion, Kind: "path", Resource: "sub", Members: []string{"sub"}, Holder: Self(), Mode: ModeLease, Heartbeat: time.Now(), AcquiredAt: time.Now(), Epoch: 1}
	if err := writeClaim(keyedClaimPath(dir, ref), c); err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireRef(t.Context(), req("path:sub", agentB())); !isConflict(err) {
		t.Fatalf("legacy exclusion: %v", err)
	}
	for _, tt := range []struct{ verb, message string }{{"refresh", "refreshed path:sub"}, {"release", "released path:sub"}} {
		verb := tt.verb
		if _, err := (store{dir}).update(ref, agentB(), 0, verb == "release"); !isConflict(err) {
			t.Fatalf("foreign %s: %v", verb, err)
		}
		cmd := NewClaimCmd(nil)
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs([]string{verb, "path:sub"})
		if err := cmd.Execute(); err != nil || !strings.Contains(out.String(), tt.message) {
			t.Errorf("%s: %v %s", verb, err, out.String())
		}
	}
}
