package coord

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/role"
)

func TestScriptClaimsEndWithOutermostFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASHY_COORD_DIR", dir)
	t.Setenv(EpisodeEnv, "test-script")
	t.Setenv(scriptRunEnv, "")
	root := filepath.Join(dir, "repo")
	a, b := agentA(), agentB()
	named, err := AcquireRef(context.Background(), Request{
		Ref: Ref{Kind: KindName, Name: "named"}, Holder: a,
	})
	if err != nil {
		t.Fatal(err)
	}
	BeginScript()
	outer := inheritedRun()
	if outer.state() != role.LivenessLive {
		t.Skip("no process identity")
	}
	BeginScript()
	if *outer != *inheritedRun() {
		t.Fatal("nested scope changed")
	}
	for range 2 {
		if err := enforce(dir, []string{root}, a, "git merge", false); err != nil {
			t.Fatal(err)
		}
	}
	var conflict *Conflict
	if err := enforce(dir, []string{root}, b, "git merge", false); !errors.As(err, &conflict) {
		t.Fatalf("competing script got %v, want conflict", err)
	}
	// Simulate PID reuse. A new script must ignore the inherited token.
	backend := fileBackend{dir}
	old, err := backend.Load(holderKey(a))
	if err != nil || len(old.ScriptRuns) != 1 {
		t.Fatal(old, err)
	}
	old.ScriptRuns[0].Start = "old"
	if err := backend.commitLocked(old.key(), old.Rev, old); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(old.ScriptRuns[0])
	t.Setenv(scriptRunEnv, string(data))
	BeginScript()
	if inheritedRun().ID == outer.ID {
		t.Fatal("stale outer scope")
	}
	if err := enforce(dir, []string{root}, b, "git merge", false); err != nil {
		t.Fatalf("next script could not acquire: %v", err)
	}
	claims, err := List(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(claims) != 2 {
		t.Fatalf("claims = %d, want named claim and next holder", len(claims))
	}
	for _, c := range claims {
		if c.Key() != named.Claim.Key() && !sameHolder(c.Holder, b) {
			t.Fatalf("unexpected surviving claim: %s", c.Key())
		}
	}
}

func TestScriptClaimsPreserveExistingProjectLease(t *testing.T) {
	for _, acquire := range []string{"explicit", "standalone git"} {
		t.Run(acquire, func(t *testing.T) {
			dir := t.TempDir()
			root := filepath.Join(dir, "repo")
			t.Setenv("BASHY_COORD_DIR", dir)
			t.Setenv(EpisodeEnv, "test-script")
			t.Setenv(scriptRunEnv, "")
			a := agentA()
			if acquire == "explicit" {
				if _, err := Acquire(dir, []string{root}, a, "explicit", false); err != nil {
					t.Fatal(err)
				}
			} else if err := enforce(dir, []string{root}, a, "git commit", false); err != nil {
				t.Fatal(err)
			}
			before, err := (fileBackend{dir}).Load(holderKey(a))
			if err != nil || before == nil {
				t.Fatalf("original claim unavailable: %v", err)
			}
			BeginScript()
			if err := enforce(dir, []string{root}, a, "git merge", false); err != nil {
				t.Fatal(err)
			}

			after, err := (fileBackend{dir}).Load(holderKey(a))
			if err != nil || after == nil || after.Rev <= before.Rev || !after.Heartbeat.After(before.Heartbeat) || after.Epoch != before.Epoch || len(after.ScriptRuns) != 0 {
				t.Fatalf("ordinary claim was not renewed: %v, %v", after, err)
			}
		})
	}
}

func TestTypedGitOutlastsScript(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(scriptRunEnv, "")
	BeginScript()
	roots := []string{filepath.Join(dir, "repo")}
	for range 2 {
		if err := enforce(dir, roots, agentA(), "git commit", false); err != nil {
			t.Fatal(err)
		}
		t.Setenv(scriptRunEnv, "")
	}
	claims, err := List(dir)
	if err != nil || len(claims) != 1 {
		t.Fatal(err)
	}
	if len(claims[0].ScriptRuns) != 0 {
		t.Fatal("typed git still scoped to script")
	}
}

func TestScriptRunsShareLease(t *testing.T) {
	dir := cliEnv(t)
	roots := []string{"/w/bashy"}
	t.Setenv(scriptRunEnv, "")
	BeginScript()
	a := Self()
	run := func() {
		t.Helper()
		if err := enforce(dir, roots, a, "git commit", false); err != nil {
			t.Fatal(err)
		}
	}
	run()
	t.Setenv(scriptRunEnv, "")
	BeginScript()
	run()
	b := fileBackend{dir}
	c, err := b.Load(holderKey(a))
	if err != nil || c == nil || len(c.ScriptRuns) != 2 {
		t.Fatalf("overlap: %v %v", c, err)
	}
	if c.ScriptRuns[0].state() == role.LivenessLive {
		c.ScriptRuns[0].Start = "prior"
		if !c.Live(time.Now()) || !c.Stale(c.Heartbeat.Add(TTL)) {
			t.Fatal("live script must respect the idle deadline")
		}
		if err := b.CommitIfRev(c.key(), c.Rev, c); err != nil {
			t.Fatal(err)
		}
		run()
		c, err = b.Load(holderKey(a))
		if err != nil || len(c.ScriptRuns) != 1 || c.ScriptRuns[0] != *inheritedRun() {
			t.Fatalf("dead run retained: %v %v", c, err)
		}
	}
	if _, _, err := runClaim(context.Background(), "--intent", "manual"); err != nil {
		t.Fatal(err)
	}
	c, err = b.Load(holderKey(a))
	if err != nil || len(c.ScriptRuns) != 0 || c.Intent != "manual" {
		t.Fatalf("manual claim: %v %v", c, err)
	}
}

func TestScriptClaimUnknownStartUsesIdleDeadline(t *testing.T) {
	now := time.Now()
	c := Claim{Holder: agentA(), Heartbeat: now, AcquiredAt: now, ScriptRuns: []ScriptRun{{ID: "unknown", PID: 1}}}
	if !c.Live(now) || !c.Stale(now.Add(2*TTL)) {
		t.Fatal("unknown start must follow idle deadline")
	}
}

func TestScriptReplacesLapsedOrdinaryClaimAndRenews(t *testing.T) {
	dir := cliEnv(t)
	a := Self()
	roots := []string{"/w/bashy"}
	b := fileBackend{dir}
	commit := func() *Claim {
		t.Helper()
		if err := enforce(dir, roots, a, "git commit", false); err != nil {
			t.Fatal(err)
		}
		c, err := b.Load(holderKey(a))
		if err != nil || c == nil {
			t.Fatal(err)
		}
		return c
	}
	t.Setenv(scriptRunEnv, "")
	old := commit()
	old.Heartbeat = time.Now().Add(-2 * TTL)
	old.AcquiredAt = old.Heartbeat
	if err := b.CommitIfRev(old.key(), old.Rev, old); err != nil {
		t.Fatal(err)
	}
	BeginScript()
	fresh := commit()
	if fresh.Epoch <= old.Epoch || !fresh.Live(time.Now()) || len(fresh.ScriptRuns) != 1 || fresh.ScriptRuns[0] != *inheritedRun() {
		t.Fatalf("expected fresh script claim: %+v", fresh)
	}
	renewed := commit()
	if !renewed.Heartbeat.After(fresh.Heartbeat) || renewed.Epoch != fresh.Epoch {
		t.Fatal("script did not renew")
	}
}

func TestOlderBashyRenewalDroppingScriptRunsLeavesOrdinaryClaim(t *testing.T) {
	dir := cliEnv(t)
	t.Setenv(scriptRunEnv, "")
	BeginScript()
	roots := []string{"/w/bashy"}
	a := Self()
	if err := enforce(dir, roots, a, "git commit", false); err != nil {
		t.Fatal(err)
	}
	b := fileBackend{dir}
	c, err := b.Load(holderKey(a))
	if err != nil || c == nil || len(c.ScriptRuns) != 1 {
		t.Fatal(c, err)
	}
	c.ScriptRuns = nil
	c.Heartbeat = time.Now()
	if err := b.CommitIfRev(c.key(), c.Rev, c); err != nil {
		t.Fatal(err)
	}
	if err := enforce(dir, roots, a, "git commit", false); err != nil {
		t.Fatal(err)
	}
	got, err := b.Load(holderKey(a))
	if err != nil || got == nil || len(got.ScriptRuns) != 0 || !got.Live(time.Now()) || !got.Stale(got.Heartbeat.Add(TTL)) {
		t.Fatal(got, err)
	}
}

func TestScriptRunForeignIdentityUsesIdleDeadline(t *testing.T) {
	run := newRun()
	if run.state() != role.LivenessLive {
		t.Skip("no process identity")
	}
	run.Start = "prior"
	now := time.Now()
	for name, field := range map[string]*string{
		"host":          &run.Host,
		"boot":          &run.Boot,
		"pid namespace": &run.PIDNamespace,
	} {
		t.Run(name, func(t *testing.T) {
			original := *field
			defer func() { *field = original }()
			for _, value := range []string{"different", ""} {
				if value == original {
					continue
				}
				*field = value
				c := Claim{Holder: agentA(), Heartbeat: now, AcquiredAt: now, ScriptRuns: []ScriptRun{run}}
				if run.state() != role.LivenessUnknown || !c.Live(now) || !c.Stale(now.Add(TTL)) {
					t.Fatalf("%s %q must fall back to idle expiry", name, value)
				}
			}
		})
	}
}
