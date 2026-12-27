// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

package coord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/role"
)

// TestMain points the force audit at a scratch log: a test that forces an
// acquisition must never append to the developer's real audit chain.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "coord-test-home")
	if err != nil {
		panic(err)
	}
	os.Setenv("BASHY_HOME", home)
	os.Unsetenv("BASHY_AUDIT")
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}

func ledger(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("BASHY_COORD_DIR", dir)
	return dir
}

func req(ref string, h principal.Ref) Request {
	return Request{Ref: ParseRef(ref), Holder: h, Intent: "test"}
}

func isConflict(err error) bool {
	var c *Conflict
	return errors.As(err, &c)
}

func TestPathNameResolvedParent(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.MkdirAll(filepath.Join(real, "first"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(real, "second"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("first", filepath.Join(real, "cur")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(root, "lnk")); err != nil {
		t.Fatal(err)
	}
	physicalReal := resolvedPath(real)
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(filepath.Join(root, "lnk")); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	for _, tc := range []struct{ name, want string }{
		{"cur", filepath.Join(physicalReal, "cur")}, {"./cur", filepath.Join(physicalReal, "cur")},
		{filepath.Join(root, "lnk", "cur"), filepath.Join(physicalReal, "cur")},
		{"cur/", filepath.Join(physicalReal, "first")}, {".", physicalReal},
		{"..", resolvedPath(filepath.Dir(real))},
		{filepath.Join(root, "lnk") + "/cur/.", filepath.Join(physicalReal, "first")},
	} {
		got := req("path:"+tc.name, agentA()).Prepare().pathNames[0].Absolute
		if got != tc.want {
			t.Errorf("%q absolute = %q, want %q", tc.name, got, tc.want)
		}
	}
	held := req("path:cur", agentA()).Prepare()
	if err := os.Remove(filepath.Join(real, "cur")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("second", filepath.Join(real, "cur")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"cur", "./cur", filepath.Join(real, "cur"), filepath.Join(root, "lnk", "cur")} {
		if other := req("path:"+name, agentB()).Prepare(); !held.SameTarget(other) {
			t.Errorf("moved cur did not match %q", name)
		}
	}
}

func TestMovedLinkKeepsCleanedTypedPath(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"r1/s", "r2/s"} {
		if err := os.MkdirAll(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(root, "cur")
	t.Chdir(root)
	if err := os.Symlink("r1", link); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"cur/", "cur/s", "cur/."} {
		ledger(t)
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("r1", link); err != nil {
			t.Fatal(err)
		}
		first := Request{Ref: ParseRef("path:" + name), Directory: root, Holder: agentA()}.Prepare()
		if _, err := AcquireRef(t.Context(), first); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("r2", link); err != nil {
			t.Fatal(err)
		}
		second := Request{Ref: ParseRef("path:" + name), Directory: root, Holder: agentB()}.Prepare()
		if !first.SameTarget(second) {
			t.Errorf("%q changed holder identity after link moved", name)
		}
		if !matchPaths(first.pathParty(), second.pathParty(), true) {
			t.Errorf("%q allowed overlapping holders", name)
		}
		if _, err := AcquireRef(t.Context(), second); !isConflict(err) {
			t.Errorf("%q second holder admitted: %v", name, err)
		}
		if err := ReleaseRef(t.Context(), ParseRef("path:"+name), agentA(), 0); err != nil {
			t.Errorf("%q holder could not release: %v", name, err)
		}
		other := Request{Ref: ParseRef("path:" + name), Directory: filepath.Join(root, "r1"), Holder: agentB()}.Prepare()
		if first.SameTarget(other) {
			t.Errorf("%q conflated different folders", name)
		}
	}
}

func TestParentOfLinkIsNotCleanedAsText(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "else/dir"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "here"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../else/dir", filepath.Join(root, "here/l")); err != nil {
		t.Fatal(err)
	}
	here := filepath.Join(root, "here")
	far := Request{Ref: ParseRef("path:l/../f"), Directory: here, Holder: agentA()}.Prepare()
	near := Request{Ref: ParseRef("path:f"), Directory: here, Holder: agentB()}.Prepare()
	if matchPaths(far.pathParty(), near.pathParty(), true) {
		t.Error("l/../f, a file beside the link's target, meets f in this folder")
	}
}

func TestPathNameTmpParent(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "claim-parent-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	name := root + "/cur"
	want := filepath.Join(resolvedPath(root), "cur")
	if got := absolutePathName(name); got != want {
		t.Fatalf("%q = %q, want %q", name, got, want)
	}
}

func TestParseRef(t *testing.T) {
	for in, want := range map[string]Ref{
		"repo:yoke":       {"repo", "yoke"},
		"do1":             {"name", "do1"},
		"sprint:408":      {"sprint", "408"},
		"path:/w/a:b":     {"path", "/w/a:b"},
		`C:\work\yoke`:    {"name", `C:\work\yoke`},
		"  name:do1  ":    {"name", "do1"},
		"a:b":             {"name", "a:b"},
		"my-kind_2:x:y:z": {"my-kind_2", "x:y:z"},
	} {
		if got := ParseRef(in); got != want {
			t.Errorf("ParseRef(%q) = %+v, want %+v", in, got, want)
		}
	}
	if s := (Ref{"repo", "yoke"}).String(); s != "repo:yoke" {
		t.Fatalf("String = %q", s)
	}
}

func TestBuiltinKinds(t *testing.T) {
	for name, want := range map[string]struct {
		domain string
		match  MatchRule
	}{"name": {"name", MatchName}, "path": {"fs", MatchPath}, "repo": {"fs", MatchPath}} {
		k, ok := LookupKind(name)
		if !ok || k.domain() != want.domain || k.Match != want.match {
			t.Errorf("%s = %+v ok=%v", name, k, ok)
		}
	}
	if len(Kinds()) < 3 {
		t.Fatalf("Kinds() = %v", Kinds())
	}
}

func TestRepoAndPathShareADomain(t *testing.T) {
	ledger(t)
	ctx := context.Background()
	if _, err := AcquireRef(ctx, Request{Ref: Ref{"repo", "yoke"}, Members: []string{"/w/yoke"}, Holder: agentA()}); err != nil {
		t.Fatal(err)
	}
	_, err := AcquireRef(ctx, Request{Ref: Ref{"path", "/w/yoke/pkg/policy"}, Holder: agentB()})
	if !isConflict(err) {
		t.Fatalf("path under a claimed repo was admitted: %v", err)
	}
	if _, err := AcquireRef(ctx, Request{Ref: Ref{"path", "/w/other"}, Holder: agentB()}); err != nil {
		t.Fatalf("unrelated path blocked: %v", err)
	}
	// And the legacy holder-keyed project claim sits in the same domain.
	if _, err := Acquire(DefaultDir(), []string{"/w/yoke"}, agentC(), "", false); !isConflict(err) {
		t.Fatalf("legacy project claim ignored a keyed repo claim: %v", err)
	}
}

func TestDifferentDomainsNeverConflict(t *testing.T) {
	ledger(t)
	ctx := context.Background()
	RegisterKind(Kind{Name: "sprint", Match: MatchName})
	if _, err := AcquireRef(ctx, Request{Ref: Ref{"repo", "x"}, Members: []string{"/w/x"}, Holder: agentA()}); err != nil {
		t.Fatal(err)
	}
	// Same name and same member string as the repo claim, but other domains.
	for _, r := range []Ref{{"name", "x"}, {"sprint", "x"}} {
		if _, err := AcquireRef(ctx, Request{Ref: r, Members: []string{"/w/x"}, Holder: agentB()}); err != nil {
			t.Fatalf("%s conflicted across domains: %v", r, err)
		}
	}
}

func TestMemberMatch(t *testing.T) {
	ledger(t)
	ctx := context.Background()
	RegisterKind(Kind{Name: "test-fleet", Domain: "test-hosts", Match: MatchMember})
	RegisterKind(Kind{Name: "test-box", Domain: "test-hosts", Match: MatchMember})
	if _, err := AcquireRef(ctx, Request{Ref: Ref{"test-fleet", "gpu"}, Members: []string{"h1", "h2"}, Holder: agentA()}); err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireRef(ctx, Request{Ref: Ref{"test-box", "b"}, Members: []string{"h3"}, Holder: agentB()}); err != nil {
		t.Fatalf("disjoint members conflicted: %v", err)
	}
	if _, err := AcquireRef(ctx, Request{Ref: Ref{"test-box", "c"}, Members: []string{"h9", "h2"}, Holder: agentB()}); !isConflict(err) {
		t.Fatalf("shared member h2 was admitted: %v", err)
	}
}

type fakeProvider struct{ members map[string][]string }

func (fakeProvider) Kind() Kind {
	return Kind{Name: "test-project", Domain: "fs", Match: MatchPath}
}
func (p fakeProvider) Exists(n string) bool { _, ok := p.members[n]; return ok }
func (p fakeProvider) Members(n string) ([]string, error) {
	return p.members[n], nil
}

func TestProviderResolvesMembers(t *testing.T) {
	ledger(t)
	RegisterProvider(fakeProvider{members: map[string][]string{"bashy": {"/w/bashy", "/w/sh"}}})
	if k, ok := LookupKind("test-project"); !ok || k.Domain != "fs" {
		t.Fatal("RegisterProvider did not register the kind")
	}
	g, err := AcquireRef(context.Background(), Request{Ref: Ref{"test-project", "bashy"}, Holder: agentA()})
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Claim.Members) != 2 {
		t.Fatalf("members = %v", g.Claim.Members)
	}
	if _, err := Acquire(DefaultDir(), []string{"/w/sh"}, agentB(), "", false); !isConflict(err) {
		t.Fatalf("provider-resolved member /w/sh not enforced: %v", err)
	}
}

func TestEpochBumpsOnNewAcquisitionOnly(t *testing.T) {
	ledger(t)
	ctx := context.Background()
	g1, err := AcquireRef(ctx, req("name:e1", agentA()))
	if err != nil || g1.Epoch != 1 {
		t.Fatalf("first grant = %+v %v", g1, err)
	}
	g2, err := AcquireRef(ctx, req("name:e1", agentA()))
	if err != nil || g2.Epoch != 1 {
		t.Fatalf("same-holder reacquire bumped the epoch: %+v %v", g2, err)
	}
	if g, err := Refresh(ctx, Ref{"name", "e1"}, agentA(), g1.Epoch); err != nil || g.Epoch != 1 {
		t.Fatalf("refresh = %+v %v", g, err)
	}
	if err := ReleaseRef(ctx, Ref{"name", "e1"}, agentA(), g1.Epoch); err != nil {
		t.Fatal(err)
	}
	g3, err := AcquireRef(ctx, req("name:e1", agentB()))
	if err != nil || g3.Epoch <= g1.Epoch {
		t.Fatalf("epoch went backwards across a release: %+v %v", g3, err)
	}
}

func TestStaleEpochIsFenced(t *testing.T) {
	ledger(t)
	ctx := context.Background()
	ref := Ref{"name", "fence"}
	old, err := AcquireRef(ctx, req("name:fence", agentA()))
	if err != nil {
		t.Fatal(err)
	}
	// B forces A out: a new acquisition, so a new epoch.
	taken, err := AcquireRef(ctx, Request{Ref: ref, Holder: agentB(), Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if taken.Epoch <= old.Epoch {
		t.Fatalf("takeover epoch %d <= %d", taken.Epoch, old.Epoch)
	}
	if _, err := Refresh(ctx, ref, agentA(), old.Epoch); !errors.Is(err, ErrFenced) {
		t.Fatalf("stale Refresh = %v, want ErrFenced", err)
	}
	if err := ReleaseRef(ctx, ref, agentA(), old.Epoch); !errors.Is(err, ErrFenced) {
		t.Fatalf("stale Release = %v, want ErrFenced", err)
	}
	// A holder that re-presents a stale epoch of its own claim is fenced too.
	if _, err := Refresh(ctx, ref, agentB(), old.Epoch); !errors.Is(err, ErrFenced) {
		t.Fatalf("holder with stale epoch = %v, want ErrFenced", err)
	}
	// epoch 0 means "my current claim" — and only the holder may say it.
	if err := ReleaseRef(ctx, ref, agentA(), 0); !isConflict(err) {
		t.Fatalf("non-holder release with epoch 0 = %v, want Conflict", err)
	}
	if _, err := Refresh(ctx, ref, agentB(), 0); err != nil {
		t.Fatal(err)
	}
	if err := ReleaseRef(ctx, ref, agentB(), 0); err != nil {
		t.Fatal(err)
	}
	if err := ReleaseRef(ctx, ref, agentB(), 0); err != nil {
		t.Fatalf("releasing an absent claim errored: %v", err)
	}
	if _, err := Refresh(ctx, ref, agentB(), 0); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("refresh of absent claim = %v, want ErrNotHeld", err)
	}
}

func TestAcquireWithStaleEpochIsFenced(t *testing.T) {
	ledger(t)
	ctx := context.Background()
	g, _ := AcquireRef(ctx, req("name:ae", agentA()))
	// A's own claim lapsed, B took over, B released, A comes back: fresh.
	if _, err := AcquireRef(ctx, Request{Ref: Ref{"name", "ae"}, Holder: agentA(), Epoch: g.Epoch + 7}); !errors.Is(err, ErrFenced) {
		t.Fatalf("mismatched epoch on re-acquire = %v", err)
	}
}

func TestUnknownIsNotTakeable(t *testing.T) {
	dir := ledger(t)
	ctx := context.Background()
	g, err := AcquireRef(ctx, req("name:unk", agentA()))
	if err != nil {
		t.Fatal(err)
	}
	c := g.Claim
	c.Heartbeat = time.Time{}
	if err := writeClaim(resourceClaimPath(dir, "unk"), c); err != nil {
		t.Fatal(err)
	}
	if got := c.Liveness(time.Now()); got != role.LivenessUnknown {
		t.Fatalf("liveness = %q", got)
	}
	if c.Stale(time.Now()) {
		t.Fatal("an UNKNOWN claim reads as stale (takeable)")
	}
	if _, err := AcquireRef(ctx, req("name:unk", agentB())); !isConflict(err) {
		t.Fatalf("unknown claim was taken without force: %v", err)
	}
	// A cross-key conflict in a shared domain treats unknown the same way.
	p := &Claim{SchemaVersion: SchemaVersion, Kind: "path", Resource: "/w/u", Members: []string{"/w/u"},
		Mode: ModeLease, Holder: agentA(), AcquiredAt: time.Now(), Epoch: 1}
	if err := writeClaim(keyedClaimPath(dir, Ref{"path", "/w/u"}), p); err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireRef(ctx, req("repo:u", agentB())); err != nil {
		// repo:u defaults to member "u", not "/w/u": disjoint, so this is admitted.
		t.Fatalf("unexpected conflict: %v", err)
	}
	if _, err := AcquireRef(ctx, Request{Ref: Ref{"repo", "u2"}, Members: []string{"/w/u/sub"}, Holder: agentB()}); !isConflict(err) {
		t.Fatalf("unknown path claim was seized: %v", err)
	}
	if _, err := AcquireRef(ctx, Request{Ref: Ref{"repo", "u2"}, Members: []string{"/w/u/sub"}, Holder: agentB(), Force: true}); err != nil {
		t.Fatalf("force over unknown failed: %v", err)
	}
}

func TestLapsedKeyedClaimIsTakeable(t *testing.T) {
	dir := ledger(t)
	ctx := context.Background()
	g, _ := AcquireRef(ctx, req("repo:lapse", agentA()))
	backdate(t, keyedClaimPath(dir, Ref{"repo", "lapse"}), g.Claim)
	g2, err := AcquireRef(ctx, req("repo:lapse", agentB()))
	if err != nil {
		t.Fatalf("lapsed claim not takeable: %v", err)
	}
	if g2.Epoch <= g.Epoch {
		t.Fatalf("takeover epoch %d <= %d", g2.Epoch, g.Epoch)
	}
}

func TestKindTTLOverride(t *testing.T) {
	RegisterKind(Kind{Name: "test-short", Match: MatchName, TTL: time.Minute})
	c := &Claim{Kind: "test-short", Holder: agentA(), Mode: ModeLease,
		AcquiredAt: time.Now().Add(-10 * time.Minute), Heartbeat: time.Now().Add(-2 * time.Minute)}
	if got := c.Liveness(time.Now()); got != role.LivenessLapsed {
		t.Fatalf("liveness under 1m TTL = %q", got)
	}
}

func TestAnnounceConflictsOnAcquireButHasNoTTL(t *testing.T) {
	dir := ledger(t)
	ctx := context.Background()
	g, err := AcquireRef(ctx, Request{Ref: Ref{"name", "ann"}, Holder: agentA(), Mode: ModeAnnounce})
	if err != nil {
		t.Fatal(err)
	}
	old := g.Claim
	old.AcquiredAt = time.Now().Add(-48 * time.Hour)
	old.Heartbeat = old.AcquiredAt
	if err := writeClaim(resourceClaimPath(dir, "ann"), old); err != nil {
		t.Fatal(err)
	}
	if got := old.Liveness(time.Now()); got != role.LivenessLive {
		t.Fatalf("announce liveness = %q, want live forever", got)
	}
	if _, err := AcquireRef(ctx, req("name:ann", agentB())); !isConflict(err) {
		t.Fatalf("announce did not conflict on Acquire: %v", err)
	}
	lapsed, _ := Lapsed(dir, time.Now())
	if len(lapsed) != 0 {
		t.Fatalf("announce was pruned: %v", lapsed)
	}
}

func TestModeMustBePermittedByKind(t *testing.T) {
	ledger(t)
	RegisterKind(Kind{Name: "test-leaseonly", Match: MatchName, Modes: []string{ModeLease}})
	if _, err := AcquireRef(context.Background(), Request{Ref: Ref{"test-leaseonly", "x"}, Holder: agentA(), Mode: ModeAnnounce}); err == nil {
		t.Fatal("announce accepted by a lease-only kind")
	}
	if _, err := AcquireRef(context.Background(), Request{Ref: Ref{"name", "x"}, Holder: agentA(), Mode: ModeAttached}); err == nil {
		t.Fatal("AcquireRef accepted an attached hold without a kernel lock")
	}
}

// A v1 record on disk — project claim and resource claim — must still list,
// read as the v2 kinds, and still block.
func TestV1RecordsAreReadable(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	v1 := func(c map[string]any) {
		c["schema_version"] = "bashy-claim-v1"
		c["holder"] = agentA()
		c["acquired_at"], c["heartbeat"] = now, now
	}
	proj := map[string]any{"roots": []string{"/w/bashy", "/w/sh"}, "project": "bashy"}
	v1(proj)
	res := map[string]any{"resource": "do1", "mode": "lease"}
	v1(res)
	for path, rec := range map[string]map[string]any{
		claimPath(dir, agentA()):      proj,
		resourceClaimPath(dir, "do1"): res,
	} {
		b, _ := json.Marshal(rec)
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := List(dir)
	if err != nil || len(got) != 2 {
		t.Fatalf("List = %v %v", got, err)
	}
	for _, c := range got {
		switch {
		case c.Resource == "do1":
			if c.Kind != "name" || c.Ref() != (Ref{"name", "do1"}) {
				t.Errorf("v1 resource = %+v", c)
			}
		default:
			if c.Kind != "repo" || len(c.Members) != 2 || c.Members[1] != "/w/sh" {
				t.Errorf("v1 project = %+v", c)
			}
		}
	}
	if _, err := Acquire(dir, []string{"/w/sh"}, agentB(), "", false); !isConflict(err) {
		t.Fatalf("v1 project claim no longer blocks: %v", err)
	}
	if _, err := AcquireResource(dir, "do1", agentB(), "", false); !isConflict(err) {
		t.Fatalf("v1 resource claim no longer blocks: %v", err)
	}
	// Re-acquiring upgrades the record and keeps v1's tenure.
	g, err := AcquireResource(dir, "do1", agentA(), "", false)
	if err != nil || g.SchemaVersion != SchemaVersion || g.Epoch != 1 {
		t.Fatalf("upgrade = %+v %v", g, err)
	}
}

// memBackend honours the Backend contract: a CAS on Rev, a Rev that never
// repeats for a key, and an epoch high-water mark that survives deletion.
type memBackend struct {
	mu sync.Mutex
	m  map[string]*Claim
	// hwEpoch and hwRev are the per-key high-water marks kept across deletion.
	hwEpoch, hwRev map[string]uint64
	// afterLoad, when set, runs once right after the next Load returns its
	// snapshot: it lets a test interleave another writer into the window
	// between a caller's read and its commit.
	afterLoad func()
	// commits counts CommitIfRev calls, so a test can prove an attempt
	// published nothing.
	commits int
}

func (b *memBackend) Load(k string) (*Claim, error) {
	b.mu.Lock()
	var out *Claim
	if c := b.m[k]; c != nil {
		cp := *c
		out = &cp
	}
	hook := b.afterLoad
	b.afterLoad = nil
	b.mu.Unlock()
	if hook != nil {
		hook()
	}
	return out, nil
}

func (b *memBackend) CommitIfRev(k string, prev uint64, next *Claim) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.commits++
	cur := b.m[k]
	var curRev uint64
	if cur != nil {
		curRev = cur.Rev
	}
	if curRev != prev {
		return ErrEpochMismatch
	}
	if b.hwEpoch == nil {
		b.hwEpoch, b.hwRev = map[string]uint64{}, map[string]uint64{}
	}
	if next == nil {
		if cur != nil {
			b.hwEpoch[k] = max(b.hwEpoch[k], cur.Epoch)
			b.hwRev[k] = max(b.hwRev[k], cur.Rev)
			delete(b.m, k)
		}
		return nil
	}
	if cur == nil {
		next.Epoch = max(next.Epoch, b.hwEpoch[k]+1)
		next.Rev = b.hwRev[k] + 1
	} else {
		next.Rev = cur.Rev + 1
	}
	cp := *next
	b.m[k] = &cp
	return nil
}

func TestCustomBackendOwnsItsKind(t *testing.T) {
	dir := ledger(t)
	mb := &memBackend{m: map[string]*Claim{}}
	RegisterKind(Kind{Name: "test-mem", Match: MatchName})
	RegisterBackend("test-mem", mb)
	t.Cleanup(func() { RegisterBackend("test-mem", nil) })
	ctx := context.Background()
	g, err := AcquireRef(ctx, req("test-mem:one", agentA()))
	if err != nil || g.Epoch != 1 {
		t.Fatalf("grant = %+v %v", g, err)
	}
	if _, err := AcquireRef(ctx, req("test-mem:one", agentB())); !isConflict(err) {
		t.Fatalf("custom backend did not exclude: %v", err)
	}
	if _, err := Refresh(ctx, Ref{"test-mem", "one"}, agentA(), 99); !errors.Is(err, ErrFenced) {
		t.Fatalf("custom backend fencing = %v", err)
	}
	if err := ReleaseRef(ctx, Ref{"test-mem", "one"}, agentA(), g.Epoch); err != nil {
		t.Fatal(err)
	}
	if len(mb.m) != 0 {
		t.Fatal("release left the record")
	}
	if entries, _ := filepath.Glob(filepath.Join(dir, "claim-test-mem-*")); len(entries) != 0 {
		t.Fatalf("custom kind leaked into the file store: %v", entries)
	}
}

func TestOneFilePerKey(t *testing.T) {
	dir := ledger(t)
	ctx := context.Background()
	for _, r := range []string{"repo:a", "path:/p", "name:n"} {
		if _, err := AcquireRef(ctx, req(r, agentA())); err != nil {
			t.Fatal(err)
		}
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	if len(files) != 3 {
		t.Fatalf("files = %v", files)
	}
	all, _ := List(dir)
	if len(all) != 3 {
		t.Fatalf("List = %d", len(all))
	}
}

func TestAcquireRefWaitHonoursContext(t *testing.T) {
	ledger(t)
	if _, err := AcquireRef(context.Background(), req("name:w", agentA())); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := AcquireRef(ctx, Request{Ref: Ref{"name", "w"}, Holder: agentB(), Wait: 5 * time.Second})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 2*time.Second {
		t.Fatalf("err = %v after %v", err, time.Since(start))
	}
}

func TestAttachedRefRoundTrip(t *testing.T) {
	ledger(t)
	ctx := context.Background()
	g, l, err := AcquireAttachedRef(ctx, Request{Ref: Ref{"path", "/w/att"}, Holder: agentA()})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	if g.Claim.Mode != ModeAttached || g.Epoch != 1 {
		t.Fatalf("grant = %+v", g)
	}
	if _, _, err := AcquireAttachedRef(ctx, Request{Ref: Ref{"path", "/w/att"}, Holder: agentB()}); !isConflict(err) {
		t.Fatalf("second attached hold = %v", err)
	}
	if err := ReleaseRef(ctx, Ref{"path", "/w/att"}, agentA(), 0); err == nil {
		t.Fatal("ReleaseRef dropped a kernel-held claim")
	}
	if err := ReleaseAttached(DefaultDir(), g.Claim, l); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyPathClaim(t *testing.T) {
	dir := ledger(t)
	root := t.TempDir()
	link := root + "/alias"
	if err := os.Symlink(root, link); err != nil {
		t.Skip(err)
	}
	old := Ref{"path", link + "/future"}
	c := &Claim{SchemaVersion: SchemaVersion, Kind: old.Kind, Resource: old.Name, Members: []string{old.Name},
		Mode: ModeLease, Holder: agentA(), AcquiredAt: time.Now(), Heartbeat: time.Now(), Epoch: 1}
	if err := writeClaim(keyedClaimPath(dir, old), c); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{root, old.Name, old.Name + "/file"} {
		if _, err := AcquireRef(t.Context(), req("path:"+name, agentB())); !isConflict(err) {
			t.Errorf("old claim missed %s: %v", name, err)
		}
	}
	if _, err := AcquireRef(t.Context(), req("path:"+root+"/future-other", agentB())); err != nil {
		t.Fatal(err)
	}
}

func TestPathSnapshotSurvivesBrokenLink(t *testing.T) {
	dir := ledger(t)
	root := t.TempDir()
	link := filepath.Join(root, "current")
	target := filepath.Join(root, "first")
	missing := filepath.Join(root, "absent")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skip(err)
	}
	r := req("path:"+link, agentA()).Prepare()
	_, leave, err := (store{dir}).enqueue(acquireSpec{req: r}, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	defer leave()
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(missing, link); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(link); !os.IsNotExist(err) {
		t.Fatalf("expected broken link: %v", err)
	}
	check := func() {
		t.Helper()
		for _, path := range []string{target, link, target + "/child"} {
			if _, err := AcquireRef(t.Context(), req("path:"+path, agentB())); !isConflict(err) {
				t.Errorf("missed %s: %v", path, err)
			}
		}
		// Only the exact link name survives. Its new subtree is unrelated.
		for _, path := range []string{missing, link + "/child"} {
			other := req("path:"+path, agentB())
			if _, err := AcquireRef(t.Context(), other); err != nil {
				t.Fatal(err)
			}
			if err := ReleaseRef(t.Context(), other.Ref, other.Holder, 0); err != nil {
				t.Fatal(err)
			}
		}
	}
	check()
	leave()
	g, err := AcquireRef(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	check()
	for _, path := range []string{target, link} {
		if _, err := Refresh(t.Context(), Ref{"path", path}, agentA(), g.Epoch); err != nil {
			t.Fatal(err)
		}
	}
	if err := ReleaseRef(t.Context(), Ref{"path", link}, agentA(), g.Epoch); err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireRef(t.Context(), req("path:"+target, agentB())); err != nil {
		t.Fatal(err)
	}
}

func TestPathByName(t *testing.T) {
	for _, foreign := range []bool{true, false} {
		for _, reverse := range []bool{true, false} {
			t.Run(fmt.Sprintf("foreign=%v/reverse=%v", foreign, reverse), func(t *testing.T) {
				dir := ledger(t)
				root := t.TempDir()
				link := filepath.Join(root, "cur")
				r := req("path:"+link, agentA())
				targets := []string{filepath.Join(root, "a"), filepath.Join(root, "b")}
				// listFiles orders by hashed key, not by target spelling.
				first := keyedClaimPath(dir, Ref{"path", targets[0]}.Canonical())
				second := keyedClaimPath(dir, Ref{"path", targets[1]}.Canonical())
				if (first > second) != reverse {
					targets[0], targets[1] = targets[1], targets[0]
				}
				for i, target := range targets {
					if i > 0 {
						if err := os.Remove(link); err != nil {
							t.Fatal(err)
						}
					}
					if err := os.Symlink(target, link); err != nil {
						t.Skip(err)
					}
					take := r
					if foreign && i == 0 {
						take.Holder = agentB()
					}
					g, err := AcquireRef(t.Context(), take)
					if err != nil {
						t.Fatal(err)
					}
					if foreign && i == 0 {
						backdate(t, keyedClaimPath(dir, g.Claim.Address()), g.Claim)
					}
				}
				before := time.Now()
				if _, err := Refresh(t.Context(), r.Ref, r.Holder, 0); err != nil {
					t.Fatal(err)
				}
				all, err := listFiles(dir)
				if err != nil {
					t.Fatal(err)
				}
				for _, c := range all {
					if refreshed := !c.Heartbeat.Before(before); refreshed != sameHolder(c.Holder, r.Holder) {
						t.Errorf("wrong heartbeat for %s", c.Resource)
					}
				}
				if err := ReleaseRef(t.Context(), r.Ref, r.Holder, 0); err != nil {
					t.Fatal(err)
				}
				if _, err := AcquireRef(t.Context(), req("path:"+link, agentB())); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestRelativePathByFolder(t *testing.T) {
	ledger(t)
	root := t.TempDir()
	r := req("path:sub", agentA())
	for _, folder := range []string{"a", "b"} {
		d := filepath.Join(root, folder)
		if err := os.Mkdir(d, 0700); err != nil {
			t.Fatal(err)
		}
		t.Chdir(d)
		if _, err := AcquireRef(t.Context(), r); err != nil {
			t.Fatal(err)
		}
	}
	if err := ReleaseRef(t.Context(), r.Ref, r.Holder, 0); err != nil {
		t.Fatal(err)
	}
	_, refreshErr := Refresh(t.Context(), r.Ref, r.Holder, 0)
	releaseErr := ReleaseRef(t.Context(), r.Ref, r.Holder, 0)
	for _, err := range []error{refreshErr, releaseErr} {
		if !errors.Is(err, ErrNotHeld) || !strings.Contains(err.Error(), filepath.Join("a", "sub")) {
			t.Errorf("other folder: %v", err)
		}
	}
	t.Chdir(filepath.Join(root, "a"))
	if _, err := Refresh(t.Context(), r.Ref, r.Holder, 0); err != nil {
		t.Fatal(err)
	}
}

func TestPathLookupFallback(t *testing.T) {
	dir := ledger(t)
	r := req("path:"+filepath.Join(t.TempDir(), "cur"), agentA()).Prepare()
	// The caller's lapsed lease still takes precedence over a different
	// holder's live lease on the new destination.
	for i, holder := range []principal.Ref{agentA(), agentB()} {
		ref := r.Ref
		if i == 0 {
			ref.Name += "-old"
		}
		c := &Claim{SchemaVersion: SchemaVersion, Kind: "path", Resource: ref.Name, Members: []string{ref.Name, r.Ref.Name}, Holder: holder, Mode: ModeLease, Heartbeat: time.Now(), AcquiredAt: time.Now(), Epoch: 1}
		path := keyedClaimPath(dir, ref)
		if i == 0 {
			backdate(t, path, c)
		} else if err := writeClaim(path, c); err != nil {
			t.Fatal(err)
		}
	}
	if err := ReleaseRef(t.Context(), r.Ref, r.Holder, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := Refresh(t.Context(), r.Ref, r.Holder, 0); !isConflict(err) {
		t.Fatalf("live foreign claim: %v", err)
	}
	claims, err := listFiles(dir)
	if err != nil || len(claims) != 1 {
		t.Fatalf("remaining claims: %v, %v", claims, err)
	}
	backdate(t, keyedClaimPath(dir, r.Ref), claims[0])
	if _, err := Refresh(t.Context(), r.Ref, r.Holder, 0); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("expired foreign claim: %v", err)
	}
}

func TestRelativeHoldInDifferentFolders(t *testing.T) {
	for _, name := range []string{".", "sub"} {
		t.Run(name, func(t *testing.T) {
			dir := ledger(t)
			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, "sub"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Chdir(root)
			outer := req("path:"+name, agentA()).Prepare()
			g, l, err := AcquireAttachedRef(t.Context(), outer)
			if err != nil {
				t.Fatal(err)
			}
			defer ReleaseAttached(dir, g.Claim, l)
			t.Chdir("sub")
			inner := req("path:"+name, agentA()).Prepare()
			if outer.SameTarget(inner) {
				t.Error("distinct paths share a target")
			}
			if _, err := AcquireRef(t.Context(), inner); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRelativeClaimsAndQueueAcrossFolders(t *testing.T) {
	dir := ledger(t)
	t.Chdir(t.TempDir())
	a := req("path:sub", agentA()).Prepare()
	if _, err := AcquireRef(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	b := req("path:sub", agentB()).Prepare()
	if a.SameTarget(b) {
		t.Error("different folders share a target")
	}
	if _, err := AcquireRef(t.Context(), b); err != nil {
		t.Error(err)
	}
	w := Waiter{ID: "first", Ref: a.Ref, Members: a.Members, PathNames: a.pathNames, Kind: effectiveKind(a.Ref), ExpiresAt: time.Now().Add(time.Minute)}
	if err := writeQueue(dir, []Waiter{w}); err != nil {
		t.Fatal(err)
	}
	w.Ref, w.Members, w.PathNames = b.Ref, b.Members, b.pathNames
	if err := (store{dir}).queueTurn("", w.party(), time.Now()); err != nil {
		t.Error(err)
	}
}

func TestRelativeLinkAfterMove(t *testing.T) {
	for _, name := range []string{"cur", "absolute", "first"} {
		t.Run(name, func(t *testing.T) {
			ledger(t)
			root := t.TempDir()
			logical := filepath.Join(root, "alias")
			if err := os.Symlink(root, logical); err != nil {
				t.Skip(err)
			}
			t.Chdir(root)
			t.Setenv("PWD", logical)
			if err := os.Symlink("first", "cur"); err != nil {
				t.Fatal(err)
			}
			r := req("path:./cur", agentA()).Prepare()
			if _, err := AcquireRef(t.Context(), r); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove("cur"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("second", "cur"); err != nil {
				t.Fatal(err)
			}
			if name == "absolute" {
				name = filepath.Join(logical, "cur")
			}
			other := req("path:"+name, agentB()).Prepare()
			if !r.SameTarget(other) {
				t.Error("nested request lost original target")
			}
			if _, err := AcquireRef(t.Context(), other); !isConflict(err) {
				t.Fatalf("expected conflict, got %v", err)
			}
			if _, err := Refresh(t.Context(), Ref{"path", name}, agentA(), 0); err != nil {
				t.Error(err)
			}
			if err := ReleaseRef(t.Context(), Ref{"path", name}, agentA(), 0); err != nil {
				t.Error(err)
			}
			if _, err := AcquireRef(t.Context(), other); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPathSnapshotIgnoresStalePWD(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("PWD", t.TempDir())
	physical, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	r := req("path:./cur", agentA()).Prepare()
	if len(r.pathNames) != 1 || r.pathNames[0] != (PathName{Typed: "./cur", Absolute: filepath.Join(physical, "cur"), Cleaned: filepath.Join(physical, "cur")}) {
		t.Fatalf("snapshot = %+v", r.pathNames)
	}
}
