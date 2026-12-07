package social_test

import (
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/feed/gitstore"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
	"github.com/qiangli/yoke/pkg/social"
)

type storageTransport func(*http.Request) (*http.Response, error)

func (f storageTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestOwnerStorageVerifiesExclusiveRepositoryAccess(t *testing.T) {
	const address = "https://github.com/fixture/owner-chat.git"
	const email = "owner@example.invalid"
	hub := cloudboxfake.New(t)
	token := hub.AddOwner(email)
	t.Setenv("BASHY_CLOUDBOX_URL", hub.URL())
	t.Setenv("BASHY_SECRETS_TOKEN", "fixture-vault-token")
	t.Setenv(social.StorageTestOverride, "")
	store := filepath.Join(t.TempDir(), "owner-chat.git")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "url."+store+".insteadOf")
	t.Setenv("GIT_CONFIG_VALUE_0", address)
	if _, err := gitstore.Run(t.Context(), "", "init", "--bare", "--initial-branch=discussion", store); err != nil {
		t.Fatal(err)
	}
	readers := `[{"login":"fixture"},{"login":"member"}]`
	sharesStatus := http.StatusOK
	oldTransport := http.DefaultTransport
	http.DefaultTransport = storageTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/api/v1/secrets/github-circle-fixture.owner-chat" {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"value":"fixture-provider-token"}`)), Header: make(http.Header)}, nil
		}
		if req.URL.Host != "api.github.com" {
			return oldTransport.RoundTrip(req)
		}
		if req.Header.Get("Authorization") != "Bearer fixture-provider-token" {
			return nil, fmt.Errorf("provider call did not use the repository credential")
		}
		status := http.StatusOK
		var body string
		switch req.URL.Path {
		case "/repos/fixture/owner-chat":
			body = `{"visibility":"private","owner":{"login":"fixture","type":"User"}}`
		case "/repos/fixture/owner-chat/collaborators":
			body, status = readers, sharesStatus
		case "/repos/fixture/owner-chat/rules/branches/discussion":
			body = `[{"type":"non_fast_forward"}]`
		default:
			return nil, fmt.Errorf("unexpected provider request: %s", req.URL)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	t.Cleanup(func() { http.DefaultTransport = oldTransport })
	seed := func(withLink bool) {
		t.Helper()
		cards := map[string]social.Card{}
		if withLink {
			cards["owner"] = social.Card{Links: []string{address + "#bashy-circle-storage=owner"}}
		}
		hub.SeedProfile(email, social.Profile{ID: "p-owner", Visibility: social.VisibilityPrivate, Cards: cards})
	}
	refuse := func(cause string, args ...string) {
		t.Helper()
		out, err := runProfile(t, hub.URL(), token, append([]string{"storage"}, args...)...)
		if err == nil || !strings.Contains(err.Error(), cause) || !strings.Contains(err.Error(), "bashy fix-hub-storage owner") {
			t.Fatalf("storage %v: %v (%s)", args, err, out)
		}
	}
	seed(false)
	refuse("remove their repository access", "set", "owner", "--address", address)
	if out := mustProfile(t, hub.URL(), token, "show", "--json"); strings.Contains(out, address) {
		t.Fatalf("refused set saved the owner link: %s", out)
	}
	seed(true)
	refuse("remove their repository access", "verify", "owner")
	sharesStatus = http.StatusForbidden
	refuse("share list unavailable", "verify", "owner")
	sharesStatus, readers = http.StatusOK, `[{"login":"FIXTURE"}]`
	mustProfile(t, hub.URL(), token, "storage", "set", "owner", "--address", address)
	mustProfile(t, hub.URL(), token, "storage", "verify", "owner")
}

func TestOwnerStorageCardIsHiddenFromActiveOutpostsMember(t *testing.T) {
	hub := cloudboxfake.New(t)
	const ownerEmail = "owner@example.invalid"
	const memberEmail = "member@example.invalid"
	owner, member := hub.AddOwner(ownerEmail), hub.AddOwner(memberEmail)
	addMember(t, hub, owner, member, memberEmail, "outposts")
	t.Setenv(social.StorageTestOverride, "1")
	store := filepath.Join(t.TempDir(), "outpost.git")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_COUNT", "0")
	if _, err := gitstore.Run(t.Context(), "", "init", "--bare", "--initial-branch=discussion", store); err != nil {
		t.Fatal(err)
	}
	mustProfile(t, hub.URL(), owner, "card", "set", "--circle", "outposts", "display_name=Member card")
	mustProfile(t, hub.URL(), owner, "visibility", "members")
	mustProfile(t, hub.URL(), owner, "storage", "set", "owner", "--address", store)
	view := mustProfile(t, hub.URL(), member, "show", ownerEmail, "--json")
	if !strings.Contains(view, "Member card") || strings.Contains(view, "#bashy-circle-storage=") {
		t.Fatalf("member got owner storage: %s", view)
	}
	for _, action := range []string{"invite", "set"} {
		cmd := fleet.NewMemberCmd()
		cmd.SetArgs([]string{action, memberEmail, "--circle", "owner", "--dry-run"})
		err := cmd.ExecuteContext(t.Context())
		if err == nil || !strings.Contains(err.Error(), "reserved") || !strings.Contains(err.Error(), "pick") {
			t.Errorf("member %s owner: %v", action, err)
		}
	}
}

func TestCardSetCannotInstallCircleStorageLink(t *testing.T) {
	hub := cloudboxfake.New(t)
	token := hub.AddOwner("owner@example.invalid")
	const address = "https://github.com/fixture/owner-chat.git"
	for _, circle := range []string{"owner", "team"} {
		out, err := runProfile(t, hub.URL(), token, "card", "set", "--circle", circle, "name=Contact", "links="+address+"#bashy-circle-storage="+circle)
		if err == nil || !strings.Contains(err.Error(), "bashy fix-hub-storage") {
			t.Errorf("card set %s = %q, %v", circle, out, err)
		}
	}
	if out := mustProfile(t, hub.URL(), token, "show", "--json"); strings.Contains(out, address) {
		t.Fatalf("card set persisted the repository: %s", out)
	}
}
