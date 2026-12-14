package social_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qiangli/coreutils/pkg/weavecli"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/feed/gitstore"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
	"github.com/qiangli/yoke/pkg/secrets"
	"github.com/qiangli/yoke/pkg/social"
	"github.com/qiangli/yoke/pkg/social/card"
)

func TestPairedProfileWriteApproval(t *testing.T) {
	for _, decision := range []string{"approve", "deny"} {
		t.Run(decision, func(t *testing.T) {
			f := cloudboxfake.New(t)
			const email = "owner@example.invalid"
			owner := f.AddOwner(email)
			pairing := f.PairHost(t, owner, "desk")
			f.SeedProfile(email, social.Profile{ID: "owner-profile", Visibility: social.VisibilityPrivate})
			fix := newGrantFixture(t, f)
			writePairing(t, fix.hub.URL, pairing, email)

			// With no flags the pairing wins even when a shell credential exists.
			t.Setenv("BASHY_FLEET_TOKEN", "unrelated-shell-credential")
			if out, _, err := fix.profile("show"); err != nil || !strings.Contains(out, "owner-profile") {
				t.Fatalf("paired profile read: %q, %v", out, err)
			}
			t.Setenv("BASHY_FLEET_TOKEN", "")
			args := []string{"visibility", "public"}
			first := fix.pending(t, args...)
			second := fix.pending(t, args...)
			if first.ID != second.ID || first.Digest != second.Digest {
				t.Fatal("repeated writes opened different approvals")
			}
			fix.assertVault(t, 0, 0)

			// Authorization comes from the signed-in owner, even if a delegate's
			// session knows both the key and the digest.
			delegate := f.AddAccessDelegateSession(email)
			otherOwner := f.AddOwnerSession("other-owner@example.invalid")
			fix.decide(t, pairing, first, decision, http.StatusUnauthorized)
			fix.decide(t, delegate, first, decision, http.StatusForbidden)
			fix.decide(t, otherOwner, first, decision, http.StatusNotFound)
			session := f.AddOwnerSession(email)
			wrong := first
			wrong.Digest = "sha256:" + strings.Repeat("0", 64)
			fix.decide(t, session, wrong, decision, http.StatusConflict)
			fix.decide(t, session, first, decision, http.StatusOK)
			otherPairing := f.PairHost(t, owner, "second-desk")
			fix.post(t, "/api/v1/tokens", otherPairing, map[string]string{
				"grant": "redeem", "approval_id": first.ID, "digest": first.Digest,
			}, http.StatusNotFound)
			if decision == "deny" {
				fix.decide(t, session, first, "approve", http.StatusConflict)
				for range 2 {
					out, stderr, err := fix.profile(args...)
					if fleet.ExitCode(err) != 1 || !strings.Contains(stderr, "owner denied") || out != "" {
						t.Fatal("denial did not stay denied")
					}
				}
				fix.assertVault(t, 0, 0)
				return
			}

			for _, visibility := range []string{"public", "members"} {
				out, stderr, err := fix.profile("visibility", visibility)
				if err != nil || stderr != "" || !strings.Contains(out, visibility) {
					t.Fatalf("scoped profile write failed (exit %d)", fleet.ExitCode(err))
				}
			}
			fix.assertVault(t, 1, 1)
			scoped := fix.lastIssued()
			fix.request(t, http.MethodGet, "/api/v1/profile", scoped, nil, http.StatusForbidden)
			fix.request(t, http.MethodGet, "/api/v1/members", scoped, nil, http.StatusForbidden)
			fix.request(t, http.MethodPost, "/api/v1/tokens", scoped,
				map[string]any{"name": "extra", "scopes": []string{"profile:write"}, "ttl": "1h"}, http.StatusForbidden)
			if fix.grantID == "" {
				t.Fatal("no grant was minted")
			}

			// The credential cannot be replayed from the redemption endpoint.
			fix.post(t, "/api/v1/tokens", pairing, map[string]string{
				"grant": "redeem", "approval_id": first.ID, "digest": first.Digest,
			}, http.StatusConflict)

			// A scoped PUT failure may echo the credential in its error. Cobra
			// and the adapter receive only the locally generated error.
			fix.setEchoFailure(true)
			if _, _, err := fix.profile("visibility", "private"); fleet.ExitCode(err) != 1 {
				t.Fatal("expected the simulated scoped-write failure")
			}
			fix.setEchoFailure(false)

			fix.storeOwner("profile-owner", owner)
			ownerArgs := []string{"--owner-secret", "profile-owner", "--json"}
			out, _, err := fix.profile(append([]string{"grant", "list"}, ownerArgs...)...)
			var rows []fleet.TokenInfo
			if err != nil || json.Unmarshal([]byte(out), &rows) != nil || len(rows) != 1 || rows[0].ID != fix.grantID {
				t.Fatal("owner could not list the redeemed write grant")
			}
			if _, _, err := fix.profile(append([]string{"grant", "revoke", rows[0].ID}, ownerArgs...)...); err != nil {
				t.Fatal("owner could not revoke the redeemed write grant")
			}
			out, _, err = fix.profile(append([]string{"grant", "list"}, ownerArgs...)...)
			if err != nil || strings.TrimSpace(out) != "[]" {
				t.Fatal("revoked write grant is still listed")
			}
			fix.dropOwner("profile-owner")
			renew := fix.pending(t, args...)
			if renew.ID == first.ID {
				t.Fatal("revocation reused the consumed approval")
			}
			fix.assertVault(t, 0, 1)
			fix.decide(t, session, renew, "approve", http.StatusOK)
			if _, _, err := fix.profile(args...); err != nil {
				t.Fatal("renewal after revocation failed")
			}
			fix.assertVault(t, 1, 2)
			f.SetNow(func() time.Time { return time.Now().Add(2 * time.Hour) })
			if expired := fix.pending(t, args...); expired.ID == renew.ID {
				t.Fatal("expiry reused the consumed approval")
			}
			fix.assertVault(t, 0, 2)
			fix.assertNoLeak(t)
		})
	}
}

func TestOwnerProfileVisibilityWithoutPairing(t *testing.T) {
	f := cloudboxfake.New(t)
	const email = "owner@example.invalid"
	owner := f.AddOwner(email)
	f.SeedProfile(email, social.Profile{ID: "owner-profile", Visibility: social.VisibilityPrivate,
		Cards: map[string]social.Card{social.PublicAudience: {DisplayName: "Existing card"}}})
	fix := newGrantFixture(t, f)
	fix.storeOwner("profile-owner", owner)
	if out, _, err := fix.profile("visibility", "public", "--owner-secret", "profile-owner", "--json"); err != nil ||
		!strings.Contains(out, "\"visibility\":\"public\"") || !strings.Contains(out, "Existing card") {
		t.Fatal("named-secret write without pairing failed or lost the existing card")
	}
	// A stale pairing must neither select the bearer nor trigger approval.
	writePairing(t, fix.hub.URL, "fixture-offline-pairing", email)
	if _, _, err := fix.profile("visibility", "members", "--owner-secret", "profile-owner"); err != nil {
		t.Fatal("named-secret write with a stale pairing failed")
	}
	fix.setEchoFailure(true)
	if _, _, err := fix.profile("visibility", "private", "--owner-secret", "profile-owner"); err == nil {
		t.Fatal("expected a simulated write refusal")
	}
	fix.dropOwner("profile-owner")
	t.Setenv("BASHY_FLEET_TOKEN", owner)
	if _, _, err := fix.profile("visibility", "private", "--owner-secret", "profile-owner"); err == nil {
		t.Fatal("missing named secret fell back to the ambient credential")
	}
	fix.assertVault(t, 0, 0)
	fix.assertNoLeak(t)
}

func TestOwnerSecretProfileWrites(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"set", []string{"set", "display_name=New name"}},
		{"visibility", []string{"visibility", "public"}},
		{"card/set", []string{"card", "set", "--circle", "team", "display_name=Team card"}},
		{"card/remove", []string{"card", "remove", "--public"}},
		{"embed", []string{"embed", "https://example.invalid/embed"}},
		{"storage/set", []string{"storage", "set"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := cloudboxfake.New(t)
			const email = "owner@example.invalid"
			owner := f.AddOwner(email)
			pairing := f.PairHost(t, owner, "desk")
			f.SeedProfile(email, social.Profile{ID: "owner-profile", Visibility: social.VisibilityMembers,
				Cards: map[string]social.Card{social.PublicAudience: {DisplayName: "Existing card"}}})
			fix := newGrantFixture(t, f)
			writePairing(t, fix.hub.URL, pairing, email)
			fix.storeOwner("profile-owner", owner)

			args := append(slices.Clone(tc.args), "--owner-secret", "profile-owner")
			if tc.name == "storage/set" {
				t.Setenv(social.StorageTestOverride, "1")
				t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
				t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
				repo := filepath.Join(t.TempDir(), "storage.git")
				if _, err := gitstore.Run(context.Background(), "", "init", "--bare", repo); err != nil {
					t.Fatal(err)
				}
				// fix-hub-storage forwards these options before the circle operand.
				args = append(args, "--address", repo, "--", "team")
			}
			for _, outcome := range []struct {
				name   string
				refuse bool
			}{
				{name: "success"},
				{name: "refused", refuse: true},
			} {
				t.Run(outcome.name, func(t *testing.T) {
					fix.setEchoFailure(outcome.refuse)
					stdout, stderr, err := fix.profile(args...)
					if strings.Contains(stdout, owner) {
						t.Error("owner token leaked to stdout")
					}
					if strings.Contains(stderr, owner) {
						t.Error("owner token leaked to stderr")
					}
					if err != nil && strings.Contains(err.Error(), owner) {
						t.Error("owner token leaked to the returned error")
					}
					fix.assertNoLeak(t)
					if outcome.refuse {
						if err == nil || !strings.Contains(err.Error(), "(HTTP 403)") {
							t.Fatal("expected a sanitized write refusal")
						}
					} else if err != nil {
						t.Fatalf("named-secret write failed: %v", err)
					}
				})
			}

			fix.mu.Lock()
			defer fix.mu.Unlock()
			if !slices.Equal(fix.profileWriteAuth, []string{"Bearer " + owner, "Bearer " + owner}) {
				t.Fatal("both writes must authenticate with the secret instead of the pairing token")
			}
			if len(fix.issued) != 0 {
				t.Fatal("named-secret write redeemed a paired grant")
			}
		})
	}
}

func TestOwnerSecretProfileWriteTokenConflict(t *testing.T) {
	fix := newGrantFixture(t, cloudboxfake.New(t))
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"set", []string{"set", "display_name=New name"}},
		{"card/set", []string{"card", "set", "display_name=New name"}},
		{"card/remove", []string{"card", "remove"}},
		{"embed", []string{"embed", "https://example.invalid/embed"}},
		{"storage/set", []string{"storage", "set", "team", "--address", "https://example.invalid/storage.git"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, mode := range [][]string{nil, {"--dry-run"}} {
				args := append(slices.Clone(tc.args), "--owner-secret", "unused", "--token=")
				_, _, err := fix.profile(append(args, mode...)...)
				if err == nil || !strings.Contains(err.Error(), "--owner-secret and --token were both supplied; use --owner-secret or --token") {
					t.Fatalf("expected conflicting flags to be refused during flag handling, got %v", err)
				}
			}
		})
	}
}

func TestProfileHubApprovalCommand(t *testing.T) {
	f := cloudboxfake.New(t)
	const email = "owner@example.invalid"
	owner := f.AddOwner(email)
	fix := newGrantFixture(t, f)
	writePairing(t, fix.hub.URL, f.PairHost(t, owner, "desk"), email)
	approval := fix.pending(t, "visibility", "public")
	fix.mu.Lock()
	fix.items["owner-only"] = owner
	fix.mu.Unlock()

	cmd := ask.NewApproveCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"allow", approval.ID, "--hub", fix.hub.URL, "--token", approval.Digest, "--owner-secret", "owner-only"})
	if err := cmd.Execute(); err != nil || !strings.Contains(out.String(), "approved "+approval.ID) {
		t.Fatal("approve allow did not settle the hub approval")
	}
	if _, _, err := fix.profile("visibility", "public"); err != nil {
		t.Fatal("approved write did not complete")
	}
}

func TestPairedVariantWriteGrant(t *testing.T) {
	for _, decision := range []string{"approve", "deny"} {
		t.Run(decision, func(t *testing.T) {
			ctx := context.Background()
			f := cloudboxfake.New(t)
			const email = "owner@example.invalid"
			selected := social.Card{DisplayName: "Regional contact"}
			f.SeedProfile(email, social.Profile{ID: "owner-profile", Visibility: social.VisibilityMembers,
				Cards: map[string]social.Card{"region": selected}})
			fix := newGrantFixture(t, f)
			pairing := f.PairHost(t, f.AddOwner(email), "desk")
			writePairing(t, fix.hub.URL, pairing, email)
			client, host, err := social.PairedProfile()
			if err != nil || host != "desk" {
				t.Fatalf("paired management unavailable: %v", err)
			}
			ref, err := card.NewArtifactRef(host, "regional-app", strings.Repeat("1", 40), "sha256:"+strings.Repeat("a", 64))
			if err != nil {
				t.Fatal(err)
			}
			change := social.VariantTransition{ProfileID: "owner-profile", Circle: "region", Card: selected,
				Desired: &social.Variant{Current: ref}}
			err = client.PublishVariant(ctx, change)
			if err == nil || !strings.Contains(social.PublicationDetail(err), "needs owner approval") {
				t.Fatal("publication failed to open T1 approval")
			}
			approval := fix.pending(t, "visibility", "members")
			session := f.AddOwnerSession(email)
			fix.decide(t, session, approval, decision, http.StatusOK)
			err = client.PublishVariant(ctx, change)
			p, readErr := client.GetSelf(ctx)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if decision == "deny" {
				if err == nil || len(p.Variants) != 0 {
					t.Fatal("denial changed publication")
				}
				fix.assertVault(t, 0, 0)
				return
			}
			if err != nil || p.Variants["region"].Current != ref {
				t.Fatal("redeemed grant did not publish the digest-pinned reference")
			}
			if err := client.PublishVariant(ctx, change); err != nil {
				t.Fatal("exact publication retry failed")
			}
			fix.assertVault(t, 1, 1)
			fix.setEchoFailure(true)
			undo := social.VariantTransition{ProfileID: change.ProfileID, Circle: change.Circle, Card: selected, Expected: change.Desired}
			err = client.PublishVariant(ctx, undo)
			if err == nil || strings.Contains(social.PublicationDetail(err), fix.lastIssued()) {
				t.Fatal("scoped credential escaped into publication diagnostics")
			}
			fix.assertNoLeak(t)
		})
	}
}

type approvalKey struct {
	ID     string `json:"approval_id"`
	Digest string `json:"digest"`
	State  string `json:"state"`
	Risk   string `json:"risk"`
}

type grantLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *grantLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *grantLogBuffer) snapshot() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.Clone(b.buf.Bytes())
}

type grantFixture struct {
	hub              *httptest.Server
	mu               sync.Mutex
	items            map[string]string
	transcript       bytes.Buffer
	log              grantLogBuffer
	issued           []string
	ownerValues      []string
	profileWriteAuth []string
	grantID          string
	echoFailure      bool
	root             string
}

func newGrantFixture(t *testing.T, f *cloudboxfake.Fake) *grantFixture {
	t.Helper()
	g := &grantFixture{items: make(map[string]string), root: t.TempDir()}
	for name, value := range map[string]string{
		"HOME": g.root, "XDG_CONFIG_HOME": g.root, "BASHY_HOME": g.root,
		"BASHY_ASK_DIR": filepath.Join(g.root, "ask"), "BASHY_ROOM_DIR": filepath.Join(g.root, "room"),
		"BASHY_AUDIT":   filepath.Join(g.root, "audit", "audit.jsonl"),
		"BASHY_API_KEY": "", "BASHY_FLEET_TOKEN": "", "BASHY_SECRETS_TOKEN": "fixture-vault",
	} {
		t.Setenv(name, value)
	}
	oldSlog := slog.Default()
	oldLogWriter, oldLogFlags := log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(&g.log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	log.SetOutput(&g.log)
	t.Cleanup(func() {
		slog.SetDefault(oldSlog)
		log.SetOutput(oldLogWriter)
		log.SetFlags(oldLogFlags)
	})

	g.hub = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/api/v1/secrets") {
			g.vault(w, r)
			return
		}
		bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		profileWrite := r.Method == http.MethodPut && r.URL.Path == "/api/v1/profile"
		if profileWrite {
			g.profileWriteAuth = append(g.profileWriteAuth, r.Header.Get("Authorization"))
			if g.echoFailure && slices.Contains(g.ownerValues, bearer) {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]string{"code": bearer, "error": bearer})
				return
			}
		}
		rec := httptest.NewRecorder()
		f.Master.Config.Handler.ServeHTTP(rec, r)
		if r.URL.Path == "/api/v1/tokens" && rec.Code == http.StatusCreated {
			var grant struct{ ID, Token string }
			if err := json.Unmarshal(rec.Body.Bytes(), &grant); err != nil || grant.Token == "" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			g.issued = append(g.issued, grant.Token)
			g.grantID = grant.ID
		}
		if r.URL.Path == "/api/v1/tokens" && rec.Code != http.StatusCreated || r.URL.Path == "/mcp" {
			g.transcript.Write(rec.Body.Bytes())
		}
		for name, values := range rec.Header() {
			w.Header()[name] = values
		}
		if profileWrite && len(g.issued) > 0 && bearer == g.issued[len(g.issued)-1] {
			if g.echoFailure {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]string{"code": bearer, "error": bearer})
				return
			}
			if rec.Code == http.StatusOK {
				w.WriteHeader(rec.Code)
				_ = json.NewEncoder(w).Encode(map[string]string{"id": bearer})
				return
			}
		}
		w.WriteHeader(rec.Code)
		_, _ = rec.Body.WriteTo(w)
	}))
	t.Cleanup(g.hub.Close)
	t.Setenv("BASHY_CLOUDBOX_URL", g.hub.URL)
	return g
}

func writePairing(t *testing.T, issuer, token, email string) {
	t.Helper()
	dir := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "outpost")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"cloudbox": map[string]string{"portal_url": issuer, "token": token, "owner_email": email, "host": "desk"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agent.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (g *grantFixture) vault(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer fixture-vault" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/api/v1/secrets/")
	switch r.Method {
	case http.MethodGet:
		v, ok := g.items[name]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(secrets.Item{Name: name, Value: v})
	case http.MethodPost:
		var req struct{ Secrets []secrets.Item }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for _, item := range req.Secrets {
			g.items[item.Name] = item.Value
		}
	case http.MethodDelete:
		delete(g.items, name)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (g *grantFixture) profile(args ...string) (string, string, error) {
	cmd := social.NewProfileCmd()
	var out, stderr bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&stderr)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(context.Background())
	if err != nil {
		// The installed Cobra adapter prints the returned line to stderr.
		fmt.Fprintln(&stderr, "bashy profile:", err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	// Include the MCP-facing argv and result as well as the CLI streams.
	_ = json.NewEncoder(&g.transcript).Encode(map[string]any{"args": args, "stdout": out.String(), "stderr": stderr.String()})
	return out.String(), stderr.String(), err
}

func (g *grantFixture) pending(t *testing.T, args ...string) approvalKey {
	t.Helper()
	out, stderr, err := g.profile(args...)
	if fleet.ExitCode(err) != weavecli.ExitInputRequired || out != "" || strings.Count(stderr, "\n") != 1 ||
		!strings.Contains(stderr, "pending: profile:write") || strings.Contains(stderr, "insufficient_scope") {
		t.Fatalf("unexpected pending output or exit status %d", fleet.ExitCode(err))
	}
	_, _, pair := fleet.PairedMaster()
	raw := g.post(t, "/api/v1/tokens", pair, map[string]string{"grant": "request", "scope": "profile:write"}, http.StatusOK)
	var key approvalKey
	if err := json.Unmarshal(raw, &key); err != nil || key.ID == "" || key.Digest == "" || key.State != "pending" ||
		key.Risk != "access" || !strings.Contains(stderr, key.ID) || !strings.Contains(stderr, "bashy approve") {
		t.Fatal("pending response omitted the gateway approval key or risk")
	}
	return key
}

func (g *grantFixture) decide(t *testing.T, session string, key approvalKey, decision string, status int) {
	t.Helper()
	g.post(t, "/mcp", session, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "approve", "arguments": map[string]string{
			"approval_id": key.ID, "digest": key.Digest, "decision": decision,
		}},
	}, status)
}

func (g *grantFixture) post(t *testing.T, path, token string, body any, status int) []byte {
	t.Helper()
	return g.request(t, http.MethodPost, path, token, body, status)
}

func (g *grantFixture) request(t *testing.T, method, path, token string, body any, status int) []byte {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(method, g.hub.URL+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := g.hub.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != status {
		t.Fatalf("%s %s returned %d, want %d", method, path, res.StatusCode, status)
	}
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func (g *grantFixture) lastIssued() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.issued[len(g.issued)-1]
}

func (g *grantFixture) storeOwner(name, value string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ownerValues = append(g.ownerValues, value)
	g.items[name] = value
}

func (g *grantFixture) dropOwner(name string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.items, name)
}

func (g *grantFixture) setEchoFailure(on bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.echoFailure = on
}

func (g *grantFixture) assertVault(t *testing.T, size, redeemed int) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.items) != size || len(g.issued) != redeemed {
		t.Fatalf("vault entries = %d, redemptions = %d; want %d and %d", len(g.items), len(g.issued), size, redeemed)
	}
	for name, value := range g.items {
		if !strings.HasPrefix(name, "profile-write-") || value != g.issued[len(g.issued)-1] {
			t.Fatal("redemption did not go straight to its named bashy secret entry")
		}
	}
}

func (g *grantFixture) assertNoLeak(t *testing.T) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	check := func(label string, data []byte) {
		t.Helper()
		for _, token := range g.issued {
			if bytes.Contains(data, []byte(token)) {
				t.Fatalf("scoped token leaked to %s", label)
			}
		}
		for _, token := range g.ownerValues {
			if bytes.Contains(data, []byte(token)) {
				t.Fatalf("owner token leaked to %s", label)
			}
		}
	}
	check("CLI streams, tool transcript or gateway approval record", g.transcript.Bytes())
	check("default log or slog output", g.log.snapshot())
	// Look for audit, approval and event records anywhere under the test home.
	err := filepath.WalkDir(g.root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		check("local record "+d.Name(), data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestOwnerAgentWritesWithNamedSecret(t *testing.T) {
	const email = "owner@example.invalid"
	const name = "agent:assistant@home"
	for _, verb := range []string{"add", "rm"} {
		t.Run(verb, func(t *testing.T) {
			hub := cloudboxfake.New(t)
			owner := hub.AddOwner(email)
			entries := []social.AgentEntry{{Name: name}}
			cards := map[string]social.Card{card.PublicAudience: {Agents: entries}}
			if verb == "rm" {
				cards[card.OwnerAudience] = social.Card{Agents: entries}
			}
			hub.SeedProfile(email, social.Profile{Visibility: social.VisibilityMembers, Cards: cards})
			fix := newGrantFixture(t, hub)
			fix.storeOwner("profile-owner", owner)
			args := []string{"card", "agent", verb, "--circle", "owner", "--owner-secret", "profile-owner", name, "--json"}
			if verb == "add" {
				args = append(args, "--skills", `[{"sentence":"bashy inbox"}]`, "--autonomous", "read", "--approval", "send", "--response", "one minute")
			}
			out, _, err := fix.profile(args...)
			fix.assertNoLeak(t)
			if err != nil {
				t.Fatal(err)
			}
			var result struct{ Profile social.Profile }
			if err := json.Unmarshal([]byte(out), &result); err != nil {
				t.Fatal(err)
			}
			got := result.Profile.Cards
			if !reflect.DeepEqual(got[card.PublicAudience].Agents, entries) {
				t.Fatal("public entries changed")
			}
			var want []social.AgentEntry
			if verb == "add" {
				want = []social.AgentEntry{{Name: name, Skills: []card.Skill{{Sentence: "bashy inbox"}}, Terms: &card.Terms{Autonomous: "read", Approval: "send", Response: "one minute"}}}
			}
			if !reflect.DeepEqual(got[card.OwnerAudience].Agents, want) {
				t.Errorf("owner entries = %v, want %v", got[card.OwnerAudience].Agents, want)
			}
		})
	}
}

func TestMemberWithReservedCircleGetsPublicCard(t *testing.T) {
	for _, visibility := range []string{social.VisibilityMembers, social.VisibilityPublic} {
		p := social.Profile{Visibility: visibility, Cards: map[string]social.Card{
			card.OwnerAudience:  {Agents: []social.AgentEntry{{Name: "agent:assistant@home"}}},
			card.PublicAudience: {DisplayName: "Public"},
		}}
		audience, got, ok := social.SelectCard(p, "member@example.invalid", card.OwnerAudience, false, true)
		if !ok || audience != card.PublicAudience || got.DisplayName != "Public" || len(got.Agents) != 0 {
			t.Errorf("%s: member received audience %q, card %+v", visibility, audience, got)
		}
	}
}
