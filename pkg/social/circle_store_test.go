package social_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/qiangli/yoke/pkg/feed/gitstore"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
	"github.com/qiangli/yoke/pkg/social"
)

func runMemberStore(t *testing.T, url, token string, args ...string) (string, error) {
	t.Helper()
	cmd := fleet.NewMemberCmd()
	cmd.AddCommand(social.NewCircleStoreCmd())
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	var full []string
	if url != "" {
		full = append(full, "--master", url)
	}
	if token != "" {
		full = append(full, "--token", token)
	}
	full = append(full, "store")
	full = append(full, args...)
	cmd.SetArgs(full)
	err := cmd.Execute()
	return out.String(), err
}

func mustMemberStore(t *testing.T, url, token string, args ...string) string {
	t.Helper()
	out, err := runMemberStore(t, url, token, args...)
	if err != nil {
		t.Fatalf("member store %v: %v (%s)", args, err, out)
	}
	return out
}

type githubRepoFixture struct {
	local      string
	visibility string
	ownerLogin string
	readers    string
	shareCode  int
}

func installGitHubStoreMock(t *testing.T, vaultURL string, repos map[string]*githubRepoFixture) {
	t.Helper()
	t.Setenv("BASHY_CLOUDBOX_URL", vaultURL)
	t.Setenv("BASHY_SECRETS_TOKEN", "fixture-vault-token")
	t.Setenv(social.StorageTestOverride, "")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	keys := make([]string, 0, len(repos))
	for addr := range repos {
		keys = append(keys, addr)
	}
	slices.Sort(keys)
	for i, addr := range keys {
		fix := repos[addr]
		n := fmt.Sprintf("%d", i)
		t.Setenv("GIT_CONFIG_KEY_"+n, "url."+fix.local+".insteadOf")
		t.Setenv("GIT_CONFIG_VALUE_"+n, addr)
	}
	t.Setenv("GIT_CONFIG_COUNT", fmt.Sprintf("%d", len(keys)))

	bySlug := map[string]*githubRepoFixture{}
	for addr, fix := range repos {
		owner, repo, ok := gitstore.GitHubRepository(addr)
		if ok {
			bySlug[strings.ToLower(owner+"/"+repo)] = fix
		}
	}

	var mockMu sync.Mutex
	var mockKeySeq int64
	mockDeployKeys := map[string][]fakeDeployKey{}
	mockHubStores := map[string]fakeHubStoreRecord{}

	oldTransport := http.DefaultTransport
	http.DefaultTransport = storageTransport(func(req *http.Request) (*http.Response, error) {
		if strings.HasPrefix(req.URL.Path, "/api/v1/secrets/github-circle-") {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"value":"fixture-provider-token"}`)),
				Header:     make(http.Header),
			}, nil
		}
		if strings.HasPrefix(req.URL.Path, "/api/v1/chat/circles/") {
			mockMu.Lock()
			defer mockMu.Unlock()
			rest := strings.TrimPrefix(req.URL.Path, "/api/v1/chat/circles/")
			circle, tail, ok := strings.Cut(rest, "/")
			if ok && circle != "" {
				switch {
				case tail == "store" && req.Method == http.MethodPost:
					var in struct {
						Kind    string `json:"kind"`
						Address string `json:"address"`
					}
					_ = json.NewDecoder(req.Body).Decode(&in)
					mockKeySeq++
					rec := fakeHubStoreRecord{
						Kind:      in.Kind,
						Address:   in.Address,
						PublicKey: fmt.Sprintf("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMockKey%d", mockKeySeq),
						Title:     "bashy circle " + circle,
					}
					mockHubStores[circle] = rec
					raw, _ := json.Marshal(map[string]string{"public_key": rec.PublicKey, "title": rec.Title})
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(raw)), Header: make(http.Header)}, nil
				case tail == "store" && req.Method == http.MethodGet:
					rec, exists := mockHubStores[circle]
					if !exists {
						return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(`{"code":"not_found","error":"not linked"}`)), Header: make(http.Header)}, nil
					}
					raw, _ := json.Marshal(rec)
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(raw)), Header: make(http.Header)}, nil
				case tail == "store" && req.Method == http.MethodDelete:
					delete(mockHubStores, circle)
					return &http.Response{StatusCode: http.StatusNoContent, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
				case tail == "store/verify" && req.Method == http.MethodPost:
					rec, exists := mockHubStores[circle]
					if !exists {
						return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(`{"code":"not_found","error":"not linked"}`)), Header: make(http.Header)}, nil
					}
					rec.Verified = true
					mockHubStores[circle] = rec
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"verified":true}`)), Header: make(http.Header)}, nil
				}
			}
		}
		if req.URL.Host != "api.github.com" {
			return oldTransport.RoundTrip(req)
		}
		if req.Header.Get("Authorization") != "Bearer fixture-provider-token" {
			return nil, fmt.Errorf("provider call did not use the repository credential")
		}
		for slug, fix := range bySlug {
			base := "/repos/" + slug
			switch {
			case req.URL.Path == base:
				vis := fix.visibility
				if vis == "" {
					vis = "private"
				}
				body := fmt.Sprintf(`{"visibility":%q,"owner":{"login":%q,"type":"User"}}`, vis, fix.ownerLogin)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
			case req.URL.Path == base+"/collaborators":
				code := fix.shareCode
				if code == 0 {
					code = http.StatusOK
				}
				return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(fix.readers)), Header: make(http.Header)}, nil
			case req.URL.Path == base+"/rules/branches/discussion":
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`[{"type":"non_fast_forward"}]`)), Header: make(http.Header)}, nil
			case req.URL.Path == base+"/keys" && req.Method == http.MethodGet:
				mockMu.Lock()
				raw, _ := json.Marshal(mockDeployKeys[slug])
				mockMu.Unlock()
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(raw)), Header: make(http.Header)}, nil
			case req.URL.Path == base+"/keys" && req.Method == http.MethodPost:
				var in fakeDeployKey
				_ = json.NewDecoder(req.Body).Decode(&in)
				mockMu.Lock()
				mockKeySeq++
				in.ID = mockKeySeq
				mockDeployKeys[slug] = append(mockDeployKeys[slug], in)
				raw, _ := json.Marshal(in)
				mockMu.Unlock()
				return &http.Response{StatusCode: http.StatusCreated, Body: io.NopCloser(bytes.NewReader(raw)), Header: make(http.Header)}, nil
			case strings.HasPrefix(req.URL.Path, base+"/keys/") && req.Method == http.MethodDelete:
				id, _ := strconv.ParseInt(strings.TrimPrefix(req.URL.Path, base+"/keys/"), 10, 64)
				mockMu.Lock()
				mockDeployKeys[slug] = slices.DeleteFunc(mockDeployKeys[slug], func(k fakeDeployKey) bool { return k.ID == id })
				mockMu.Unlock()
				return &http.Response{StatusCode: http.StatusNoContent, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
			}
		}
		return nil, fmt.Errorf("unexpected provider request: %s", req.URL)
	})
	t.Cleanup(func() { http.DefaultTransport = oldTransport })
}

func newBareGitRepo(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if _, err := gitstore.Run(t.Context(), "", "init", "--bare", "--initial-branch=discussion", dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

func assertNoCardMention(t *testing.T, contextLabel, text string) {
	t.Helper()
	lower := strings.ToLower(text)
	if strings.Contains(lower, "card") {
		t.Errorf("%s mentioned a card: %q", contextLabel, text)
	}
}

func TestCircleStoreSetShowVerifyGitAndGitHubAlias(t *testing.T) {
	const (
		email       = "owner@example.invalid"
		teamAddr    = "https://github.com/fixture/team-store.git"
		friendsAddr = "https://github.com/fixture/friends-store.git"
		selfAddr    = "https://git.example.invalid/group/selfhosted-store.git"
		aliasAddr   = "https://git.example.invalid/group/alias-store.git"
		defaultAddr = "https://git.example.invalid/group/default-store.git"
	)
	teamBare := newBareGitRepo(t, "team-store.git")
	friendsBare := newBareGitRepo(t, "friends-store.git")
	selfBare := newBareGitRepo(t, "selfhosted-store.git")
	aliasBare := newBareGitRepo(t, "alias-store.git")
	defaultBare := newBareGitRepo(t, "default-store.git")

	hub := cloudboxfake.New(t)
	token := hub.AddOwner(email)
	hub.SeedProfile(email, social.Profile{
		ID:         "p-owner",
		Visibility: social.VisibilityMembers,
		Cards:      map[string]social.Card{},
	})

	installGitHubStoreMock(t, hub.URL(), map[string]*githubRepoFixture{
		teamAddr:    {local: teamBare, ownerLogin: "fixture", readers: `[{"login":"fixture"},{"login":"teammate"}]`},
		friendsAddr: {local: friendsBare, ownerLogin: "fixture", readers: `[{"login":"fixture"}]`},
		selfAddr:    {local: selfBare},
		aliasAddr:   {local: aliasBare},
		defaultAddr: {local: defaultBare},
	})

	// Empty `store show --json` before any store is set.
	emptyJSON := mustMemberStore(t, hub.URL(), token, "show", "--json")
	if strings.TrimSpace(emptyJSON) != `{"stores":[]}` {
		t.Fatalf("unexpected empty show output: %q", emptyJSON)
	}

	// Explicit --kind git on a GitHub remote runs GitHub checks and reports kind "git".
	setOut := mustMemberStore(t, hub.URL(), token, "set", "team", "--kind", "git", "--address", teamAddr)
	assertNoCardMention(t, "store set output", setOut)
	if !strings.Contains(setOut, "Circle team store (git)") || !strings.Contains(setOut, teamAddr) {
		t.Fatalf("unexpected set output: %q", setOut)
	}

	// Alias --kind github on a GitHub remote also reports kind "git" (including dry-run).
	dryAliasOut := mustMemberStore(t, hub.URL(), token, "set", "team", "--kind", "github", "--address", teamAddr, "--dry-run")
	if !strings.Contains(dryAliasOut, "Would set team store (git) at "+teamAddr) {
		t.Fatalf("unexpected dry-run alias output: %q", dryAliasOut)
	}
	aliasGitHubOut := mustMemberStore(t, hub.URL(), token, "set", "team", "--kind", "github", "--address", teamAddr, "--json")
	var setReport struct {
		Circle  string `json:"circle"`
		Kind    string `json:"kind"`
		Address string `json:"address"`
		Push    bool   `json:"push_verified"`
		Pull    bool   `json:"pull_verified"`
	}
	if err := json.Unmarshal([]byte(aliasGitHubOut), &setReport); err != nil {
		t.Fatalf("unmarshal github-alias set report: %v (%s)", err, aliasGitHubOut)
	}
	if setReport.Circle != "team" || setReport.Kind != "git" || setReport.Address != teamAddr {
		t.Fatalf("expected --kind github on GitHub remote to report kind git, got %+v", setReport)
	}

	// Default --kind to git when --address is a GitHub URL.
	setDefaultOut := mustMemberStore(t, hub.URL(), token, "set", "friends", "--address", friendsAddr, "--json")
	assertNoCardMention(t, "store set --json output", setDefaultOut)
	if err := json.Unmarshal([]byte(setDefaultOut), &setReport); err != nil {
		t.Fatalf("unmarshal set report: %v (%s)", err, setDefaultOut)
	}
	if setReport.Circle != "friends" || setReport.Kind != "git" || setReport.Address != friendsAddr || !setReport.Push || !setReport.Pull {
		t.Fatalf("unexpected set report: %+v", setReport)
	}

	// Non-GitHub Git remote works with --kind git, with --kind github (alias of git, reporting git,
	// with GitHub-specific checks keyed on address rather than kind), and with omitted --kind (default git).
	setSelfOut := mustMemberStore(t, hub.URL(), token, "set", "ops", "--kind", "git", "--address", selfAddr, "--json")
	if err := json.Unmarshal([]byte(setSelfOut), &setReport); err != nil {
		t.Fatalf("unmarshal selfhosted set report: %v (%s)", err, setSelfOut)
	}
	if setReport.Circle != "ops" || setReport.Kind != "git" || setReport.Address != selfAddr || !setReport.Push || !setReport.Pull {
		t.Fatalf("unexpected selfhosted set report: %+v", setReport)
	}

	setAliasOut := mustMemberStore(t, hub.URL(), token, "set", "alumni", "--kind", "github", "--address", aliasAddr, "--json")
	if err := json.Unmarshal([]byte(setAliasOut), &setReport); err != nil {
		t.Fatalf("unmarshal alias set report: %v (%s)", err, setAliasOut)
	}
	if setReport.Circle != "alumni" || setReport.Kind != "git" || setReport.Address != aliasAddr {
		t.Fatalf("expected --kind github alias to report kind git on non-GitHub remote, got %+v", setReport)
	}

	setNonGitHubDefaultOut := mustMemberStore(t, hub.URL(), token, "set", "lab", "--address", defaultAddr, "--json")
	if err := json.Unmarshal([]byte(setNonGitHubDefaultOut), &setReport); err != nil {
		t.Fatalf("unmarshal default non-GitHub set report: %v (%s)", err, setNonGitHubDefaultOut)
	}
	if setReport.Circle != "lab" || setReport.Kind != "git" || setReport.Address != defaultAddr {
		t.Fatalf("expected default kind git for non-GitHub Git URL, got %+v", setReport)
	}

	// `store show CIRCLE --json` and plain text report kind "git".
	showTeamJSON := mustMemberStore(t, hub.URL(), token, "show", "team", "--json")
	assertNoCardMention(t, "store show team --json", showTeamJSON)
	var shown social.CircleStore
	if err := json.Unmarshal([]byte(showTeamJSON), &shown); err != nil {
		t.Fatalf("unmarshal show team: %v (%s)", err, showTeamJSON)
	}
	if shown.Circle != "team" || shown.Kind != "git" || shown.Address != teamAddr {
		t.Fatalf("unexpected shown store: %+v", shown)
	}
	showTeamPlain := mustMemberStore(t, hub.URL(), token, "show", "team")
	if !strings.Contains(showTeamPlain, "team\tgit\t"+teamAddr) {
		t.Fatalf("unexpected plain show output: %q", showTeamPlain)
	}

	// `store show --json` lists all configured circle stores sorted by circle with kind "git".
	showAllJSON := mustMemberStore(t, hub.URL(), token, "show", "--json")
	assertNoCardMention(t, "store show --json", showAllJSON)
	var all struct {
		Stores []social.CircleStore `json:"stores"`
	}
	if err := json.Unmarshal([]byte(showAllJSON), &all); err != nil {
		t.Fatalf("unmarshal show all: %v (%s)", err, showAllJSON)
	}
	wantAll := []social.CircleStore{
		{Circle: "alumni", Kind: "git", Address: aliasAddr},
		{Circle: "friends", Kind: "git", Address: friendsAddr, HubLinked: true, DeployKey: true},
		{Circle: "lab", Kind: "git", Address: defaultAddr},
		{Circle: "ops", Kind: "git", Address: selfAddr},
		{Circle: "team", Kind: "git", Address: teamAddr, HubLinked: true, DeployKey: true},
	}
	if !slices.Equal(all.Stores, wantAll) {
		t.Fatalf("stores = %+v, want %+v", all.Stores, wantAll)
	}

	// `store verify CIRCLE` on GitHub remote checks readers and reports kind "git".
	verifyOut := mustMemberStore(t, hub.URL(), token, "verify", "team", "--reader", "teammate", "--json")
	assertNoCardMention(t, "store verify team", verifyOut)
	var verifyReport struct {
		Circle string `json:"circle"`
		Kind   string `json:"kind"`
		Pull   bool   `json:"pull_verified"`
		Share  string `json:"share_list"`
	}
	if err := json.Unmarshal([]byte(verifyOut), &verifyReport); err != nil {
		t.Fatalf("unmarshal verify report: %v (%s)", err, verifyOut)
	}
	if verifyReport.Circle != "team" || verifyReport.Kind != "git" || !verifyReport.Pull || verifyReport.Share != "verified" {
		t.Fatalf("unexpected verify report: %+v", verifyReport)
	}

	// `store verify CIRCLE` on a non-GitHub Git remote verifies pull and reports kind "git".
	verifyOpsOut := mustMemberStore(t, hub.URL(), token, "verify", "ops", "--json")
	assertNoCardMention(t, "store verify ops", verifyOpsOut)
	if err := json.Unmarshal([]byte(verifyOpsOut), &verifyReport); err != nil {
		t.Fatalf("unmarshal verify ops report: %v (%s)", err, verifyOpsOut)
	}
	if verifyReport.Circle != "ops" || verifyReport.Kind != "git" || !verifyReport.Pull || verifyReport.Share != "unavailable from this provider" {
		t.Fatalf("unexpected non-GitHub verify report: %+v", verifyReport)
	}

	// Requesting `--reader` on a non-GitHub Git remote fails with cause + fix.
	_, nonGHReaderErr := runMemberStore(t, hub.URL(), token, "verify", "ops", "--reader", "teammate")
	if nonGHReaderErr == nil || !strings.Contains(nonGHReaderErr.Error(), "unavailable from this provider") ||
		!strings.Contains(nonGHReaderErr.Error(), "bashy member store verify 'ops'") {
		t.Fatalf("expected non-GitHub --reader refusal, got %v", nonGHReaderErr)
	}
	assertNoCardMention(t, "non-GitHub --reader refusal", nonGHReaderErr.Error())
}

func TestCircleStoreRefusesUnbuiltAndInvalidKinds(t *testing.T) {
	hub := cloudboxfake.New(t)
	token := hub.AddOwner("owner@example.invalid")

	for _, tc := range []struct {
		name      string
		args      []string
		wantCause string
		wantStory string
		wantFix   string
	}{
		{
			name:      "drive_without_address",
			args:      []string{"set", "personal", "--kind", "drive"},
			wantCause: "rclone:<remote>:<folder>",
			wantFix:   "bashy member store set 'personal' --kind git --address",
		},
		{
			name:      "dhnt_without_address",
			args:      []string{"set", "personal", "--kind", "dhnt"},
			wantCause: "not built yet",
			wantStory: "6457c353",
			wantFix:   "bashy member store set 'personal' --kind git --address",
		},
		{
			name:      "dhnt_with_address",
			args:      []string{"set", "personal", "--kind", "dhnt", "--address", "https://git.example.invalid/group/store.git"},
			wantCause: "not built yet",
			wantStory: "6457c353",
			wantFix:   "bashy member store set 'personal' --kind git --address",
		},
		{
			name:      "s3_removed_points_to_drive_preset",
			args:      []string{"set", "backups", "--kind", "s3", "--address", "https://s3.example.invalid/circle-bucket"},
			wantCause: "--kind drive",
			wantStory: "9e31b467",
			wantFix:   "bashy member store set 'backups' --kind git --address",
		},
		{
			name:      "s3_without_address_points_to_drive_preset",
			args:      []string{"set", "backups", "--kind", "s3"},
			wantCause: "--kind drive",
			wantStory: "9e31b467",
			wantFix:   "bashy member store set 'backups' --kind git --address",
		},
		{
			name:      "unknown_kind",
			args:      []string{"set", "team", "--kind", "webdav", "--address", "https://github.com/fixture/team.git"},
			wantCause: `unknown store kind "webdav"`,
			wantFix:   "bashy member store set 'team' --kind git --address",
		},
		{
			name:      "missing_kind_non_git_url",
			args:      []string{"set", "team", "--address", "ftp://files.example.invalid/team"},
			wantCause: "--kind is required",
			wantFix:   "bashy member store set 'team' --kind git --address",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runMemberStore(t, hub.URL(), token, tc.args...)
			if err == nil {
				t.Fatalf("expected error for %v, got output %q", tc.args, out)
			}
			msg := err.Error()
			assertNoCardMention(t, tc.name, msg)
			if !strings.Contains(msg, tc.wantCause) {
				t.Errorf("error %q missing cause %q", msg, tc.wantCause)
			}
			if strings.HasPrefix(tc.name, "s3_") && !strings.Contains(msg, "preset") {
				t.Errorf("s3 refusal %q should explain S3 is a drive preset", msg)
			}
			if tc.wantStory != "" && !strings.Contains(msg, tc.wantStory) {
				t.Errorf("error %q missing story %q", msg, tc.wantStory)
			}
			if !strings.Contains(msg, tc.wantFix) {
				t.Errorf("error %q missing fix %q", msg, tc.wantFix)
			}
		})
	}
}

func TestCircleStoreOwnerCircleAndExclusivity(t *testing.T) {
	const (
		ownerEmail  = "owner@example.invalid"
		memberEmail = "member@example.invalid"
		ownerAddr   = "https://github.com/fixture/owner-outposts.git"
	)
	ownerBare := newBareGitRepo(t, "owner-outposts.git")

	hub := cloudboxfake.New(t)
	ownerTok := hub.AddOwner(ownerEmail)
	memberTok := hub.AddOwner(memberEmail)
	addMember(t, hub, ownerTok, memberTok, memberEmail, "outposts")

	// Start with private visibility: `owner` circle works even when visibility is private.
	hub.SeedProfile(ownerEmail, social.Profile{
		ID:         "p-owner",
		Visibility: social.VisibilityPrivate,
		Cards:      map[string]social.Card{},
	})

	repoFix := &githubRepoFixture{
		local:      ownerBare,
		ownerLogin: "fixture",
		readers:    `[{"login":"fixture"},{"login":"collaborator"}]`,
	}
	installGitHubStoreMock(t, hub.URL(), map[string]*githubRepoFixture{ownerAddr: repoFix})

	// Shared repository is refused for `owner` with cause + circle-store fix (never mentioning card).
	_, err := runMemberStore(t, hub.URL(), ownerTok, "set", "owner", "--kind", "git", "--address", ownerAddr)
	if err == nil || !strings.Contains(err.Error(), "remove their repository access") || !strings.Contains(err.Error(), "bashy member store") {
		t.Fatalf("expected exclusive-access refusal on owner store set, got %v", err)
	}
	assertNoCardMention(t, "owner store shared refusal", err.Error())

	// Exclusive repository succeeds for `owner` on a private account.
	repoFix.readers = `[{"login":"fixture"}]`
	setOut := mustMemberStore(t, hub.URL(), ownerTok, "set", "owner", "--kind", "git", "--address", ownerAddr)
	assertNoCardMention(t, "owner store set", setOut)

	shown := mustMemberStore(t, hub.URL(), ownerTok, "show", "owner", "--json")
	assertNoCardMention(t, "owner store show", shown)
	if !strings.Contains(shown, `"circle":"owner"`) || !strings.Contains(shown, `"kind":"git"`) || !strings.Contains(shown, ownerAddr) {
		t.Fatalf("unexpected owner show output: %s", shown)
	}

	verifyOut := mustMemberStore(t, hub.URL(), ownerTok, "verify", "owner")
	assertNoCardMention(t, "owner store verify", verifyOut)

	// Active outposts member still cannot read the owner store link from the profile view.
	mustProfile(t, hub.URL(), ownerTok, "card", "set", "--circle", "outposts", "display_name=Outposts")
	mustProfile(t, hub.URL(), ownerTok, "visibility", "members")
	view := mustProfile(t, hub.URL(), memberTok, "show", ownerEmail, "--json")
	if strings.Contains(view, "#bashy-circle-storage=") || strings.Contains(view, ownerAddr) {
		t.Fatalf("active outposts member saw owner store link: %s", view)
	}
}

func TestCircleStoreRefusalsNameCauseAndFixWithoutCard(t *testing.T) {
	// 1. Help text across store and all subcommands never speaks of a card (nor profile on the store subtree itself).
	for _, path := range [][]string{
		{"--help"},
		{"set", "--help"},
		{"show", "--help"},
		{"verify", "--help"},
		{"unlink", "--help"},
	} {
		out := mustMemberStore(t, "", "", path...)
		assertNoCardMention(t, "member store help "+strings.Join(path, " "), out)

		standalone := social.NewCircleStoreCmd()
		var direct bytes.Buffer
		standalone.SetOut(&direct)
		standalone.SetErr(&direct)
		standalone.SetArgs(path)
		if err := standalone.Execute(); err != nil {
			t.Fatalf("standalone store %v: %v", path, err)
		}
		assertNoCardMention(t, "standalone store help "+strings.Join(path, " "), direct.String())
		if strings.Contains(strings.ToLower(direct.String()), "profile") {
			t.Errorf("standalone help %v spoke of profile: %q", path, direct.String())
		}
		if slices.Equal(path, []string{"set", "--help"}) {
			for _, token := range []string{"git", "drive", "dhnt", "rclone:<remote>:<path>"} {
				if !strings.Contains(direct.String(), token) {
					t.Errorf("set --help missing %q: %q", token, direct.String())
				}
			}
		}
	}

	const (
		email    = "owner@example.invalid"
		teamAddr = "https://github.com/fixture/team-store.git"
	)
	hub := cloudboxfake.New(t)
	token := hub.AddOwner(email)
	hub.SeedProfile(email, social.Profile{
		ID:         "p-owner",
		Visibility: social.VisibilityPrivate,
		Cards: map[string]social.Card{
			"existing": {Links: []string{teamAddr + "#bashy-circle-storage=existing"}},
		},
	})

	// Clear ambient credentials so missing-credential checks are deterministic.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("GH_CONFIG_DIR", filepath.Join(t.TempDir(), "gh"))
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("BASHY_API_KEY", "")
	t.Setenv("BASHY_FLEET_TOKEN", "")
	t.Setenv("BASHY_CLOUDBOX_URL", hub.URL())
	t.Setenv("BASHY_SECRETS_TOKEN", "")

	for _, tc := range []struct {
		name      string
		url       string
		tok       string
		args      []string
		wantCause string
		wantFix   string
	}{
		{
			name:      "set_missing_circle",
			url:       hub.URL(),
			tok:       token,
			args:      []string{"set"},
			wantCause: "circle name is required",
			wantFix:   "bashy member store set",
		},
		{
			name:      "verify_missing_circle",
			url:       hub.URL(),
			tok:       token,
			args:      []string{"verify"},
			wantCause: "circle name is required",
			wantFix:   "bashy member store verify",
		},
		{
			name:      "unlink_missing_circle",
			url:       hub.URL(),
			tok:       token,
			args:      []string{"unlink"},
			wantCause: "circle name is required",
			wantFix:   "bashy member store unlink",
		},
		{
			name:      "show_too_many_args",
			url:       hub.URL(),
			tok:       token,
			args:      []string{"show", "team", "extra"},
			wantCause: "at most one circle",
			wantFix:   "bashy member store show",
		},
		{
			name:      "invalid_circle_name",
			url:       hub.URL(),
			tok:       token,
			args:      []string{"set", "Bad_Name", "--kind", "git", "--address", teamAddr},
			wantCause: `invalid circle "Bad_Name"`,
			wantFix:   "bashy member ls",
		},
		{
			name:      "public_circle_refused",
			url:       hub.URL(),
			tok:       token,
			args:      []string{"set", "public", "--kind", "git", "--address", teamAddr},
			wantCause: `circle "public"`,
			wantFix:   "bashy member ls",
		},
		{
			name:      "missing_address",
			url:       hub.URL(),
			tok:       token,
			args:      []string{"set", "team", "--kind", "git"},
			wantCause: "--address is required",
			wantFix:   "bashy member store set 'team' --kind git --address",
		},
		{
			name:      "credential_in_address",
			url:       hub.URL(),
			tok:       token,
			args:      []string{"set", "team", "--address", "https://login:secret@github.com/fixture/team.git"},
			wantCause: "credential-free HTTPS Git repository URL",
			wantFix:   "bashy member store set 'team' --kind git --address",
		},
		{
			name:      "malformed_github_address_with_git_kind",
			url:       hub.URL(),
			tok:       token,
			args:      []string{"set", "team", "--kind", "git", "--address", "https://github.com/only-one-segment"},
			wantCause: "GitHub repository URL",
			wantFix:   "bashy member store set 'team' --kind git --address",
		},
		{
			name:      "missing_hub_credential",
			url:       hub.URL(),
			tok:       "",
			args:      []string{"show", "team"},
			wantCause: "no hub credential",
			wantFix:   "bashy login",
		},
		{
			name:      "owner_secret_token_conflict",
			url:       hub.URL(),
			tok:       token,
			args:      []string{"set", "team", "--kind", "git", "--address", teamAddr, "--owner-secret", "sec"},
			wantCause: "--owner-secret and --token were both supplied",
			wantFix:   "bashy member store set 'team'",
		},
		{
			name:      "owner_secret_vault_unavailable",
			url:       hub.URL(),
			tok:       "",
			args:      []string{"set", "team", "--kind", "git", "--address", teamAddr, "--owner-secret", "missing-secret"},
			wantCause: "bashy secret",
			wantFix:   "bashy secret",
		},
		{
			name:      "private_visibility_member_circle",
			url:       hub.URL(),
			tok:       token,
			args:      []string{"set", "team", "--kind", "git", "--address", "https://github.com/fixture/other-store.git"},
			wantCause: "visibility is private",
			wantFix:   "bashy profile visibility members",
		},
		{
			name:      "show_unconfigured_circle",
			url:       hub.URL(),
			tok:       token,
			args:      []string{"show", "unset"},
			wantCause: `circle "unset" has no backing store configured`,
			wantFix:   "bashy member store set 'unset' --kind git --address",
		},
		{
			name:      "verify_unconfigured_circle",
			url:       hub.URL(),
			tok:       token,
			args:      []string{"verify", "unset"},
			wantCause: `circle "unset" has no backing store configured`,
			wantFix:   "bashy member store set 'unset' --kind git --address",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runMemberStore(t, tc.url, tc.tok, tc.args...)
			if err == nil {
				t.Fatalf("expected error, got output %q", out)
			}
			msg := err.Error()
			assertNoCardMention(t, tc.name, msg)
			if !strings.Contains(msg, tc.wantCause) {
				t.Errorf("error %q missing cause %q", msg, tc.wantCause)
			}
			if !strings.Contains(msg, tc.wantFix) {
				t.Errorf("error %q missing fix %q", msg, tc.wantFix)
			}
		})
	}

	// Duplicate repository across circles on members visibility.
	mustProfile(t, hub.URL(), token, "visibility", "members")
	_, dupErr := runMemberStore(t, hub.URL(), token, "set", "team", "--kind", "git", "--address", teamAddr)
	if dupErr == nil || !strings.Contains(dupErr.Error(), "already backs a different circle") ||
		!strings.Contains(dupErr.Error(), "bashy member store set 'team' --kind git --address") {
		t.Fatalf("expected duplicate-repo refusal, got %v", dupErr)
	}
	assertNoCardMention(t, "duplicate repo refusal", dupErr.Error())

	// `--create` on a non-GitHub Git remote is refused (keyed on address).
	_, createErr := runMemberStore(t, hub.URL(), token, "set", "newcircle", "--kind", "git", "--address", "https://git.example.invalid/group/new.git", "--create")
	if createErr == nil || !strings.Contains(createErr.Error(), "repository creation is available for GitHub") ||
		!strings.Contains(createErr.Error(), "bashy member store") {
		t.Fatalf("expected --create non-GitHub refusal, got %v", createErr)
	}
	assertNoCardMention(t, "create non-GitHub refusal", createErr.Error())

	// Corrupted store link and capacity limit on a circle, plus missing vault secret and missing reader on verify.
	tenLinks := make([]string, social.MaxListItems)
	for i := range tenLinks {
		tenLinks[i] = fmt.Sprintf("https://links.example.invalid/%d", i)
	}
	hub.SeedProfile(email, social.Profile{
		ID:         "p-owner",
		Visibility: social.VisibilityMembers,
		Cards: map[string]social.Card{
			"broken": {Links: []string{teamAddr + "#bashy-circle-storage=wrong-circle"}},
			"full":   {Links: tenLinks},
			"team":   {Links: []string{teamAddr + "#bashy-circle-storage=team"}},
		},
	})

	for _, extra := range []struct {
		name      string
		args      []string
		wantCause string
		wantFix   string
	}{
		{
			name:      "corrupt_store_link",
			args:      []string{"show", "broken"},
			wantCause: `circle "broken" has an invalid store configuration`,
			wantFix:   "bashy member store set 'broken' --kind git --address",
		},
		{
			name:      "capacity_exceeded",
			args:      []string{"set", "full", "--kind", "git", "--address", "https://github.com/fixture/full-store.git"},
			wantCause: "too many items",
			wantFix:   "bashy member store show 'full' --json",
		},
		{
			name:      "verify_missing_repo_secret",
			args:      []string{"verify", "team"},
			wantCause: "github-circle-fixture.team-store",
			wantFix:   "bashy member store verify 'team'",
		},
	} {
		t.Run(extra.name, func(t *testing.T) {
			out, err := runMemberStore(t, hub.URL(), token, extra.args...)
			if err == nil {
				t.Fatalf("expected error, got output %q", out)
			}
			msg := err.Error()
			assertNoCardMention(t, extra.name, msg)
			if !strings.Contains(msg, extra.wantCause) {
				t.Errorf("error %q missing cause %q", msg, extra.wantCause)
			}
			if !strings.Contains(msg, extra.wantFix) {
				t.Errorf("error %q missing fix %q", msg, extra.wantFix)
			}
		})
	}

	teamBare := newBareGitRepo(t, "verify-team.git")
	installGitHubStoreMock(t, hub.URL(), map[string]*githubRepoFixture{
		teamAddr: {local: teamBare, ownerLogin: "fixture", readers: `[{"login":"fixture"}]`},
	})
	_, readerErr := runMemberStore(t, hub.URL(), token, "verify", "team", "--reader", "missing-collaborator")
	if readerErr == nil || !strings.Contains(readerErr.Error(), `did not list "missing-collaborator" as a reader`) ||
		!strings.Contains(readerErr.Error(), "bashy member store verify 'team' --reader 'missing-collaborator'") {
		t.Fatalf("expected missing-reader refusal, got %v", readerErr)
	}
	assertNoCardMention(t, "verify missing reader", readerErr.Error())
}

func TestCircleStoreOwnerSecretWriteAndNoLeak(t *testing.T) {
	f := cloudboxfake.New(t)
	const email = "owner@example.invalid"
	owner := f.AddOwner(email)
	pairing := f.PairHost(t, owner, "desk")
	f.SeedProfile(email, social.Profile{
		ID:         "owner-profile",
		Visibility: social.VisibilityMembers,
		Cards:      map[string]social.Card{social.PublicAudience: {DisplayName: "Existing"}},
	})
	fix := newGrantFixture(t, f)
	writePairing(t, fix.hub.URL, pairing, email)
	fix.storeOwner("circle-owner", owner)

	t.Setenv(social.StorageTestOverride, "1")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	repo := filepath.Join(t.TempDir(), "storage.git")
	if _, err := gitstore.Run(context.Background(), "", "init", "--bare", repo); err != nil {
		t.Fatal(err)
	}

	run := func() (string, string, error) {
		cmd := fleet.NewMemberCmd()
		cmd.AddCommand(social.NewCircleStoreCmd())
		var stdout, stderr bytes.Buffer
		cmd.SetOut(&stdout)
		cmd.SetErr(&stderr)
		cmd.SetArgs([]string{"store", "set", "team", "--kind", "git", "--address", repo, "--owner-secret", "circle-owner"})
		err := cmd.ExecuteContext(context.Background())
		return stdout.String(), stderr.String(), err
	}

	stdout, stderr, err := run()
	if err != nil {
		t.Fatalf("owner-secret store set failed: %v (%s)", err, stderr)
	}
	if strings.Contains(stdout, owner) || strings.Contains(stderr, owner) {
		t.Fatal("owner credential leaked to output")
	}

	fix.setEchoFailure(true)
	stdout, stderr, err = run()
	if err == nil || !strings.Contains(err.Error(), "(HTTP 403)") {
		t.Fatalf("expected sanitized HTTP 403 refusal, got %v", err)
	}
	if strings.Contains(stdout, owner) || strings.Contains(stderr, owner) || strings.Contains(err.Error(), owner) {
		t.Fatal("owner credential leaked on refused write")
	}
	assertNoCardMention(t, "owner-secret refusal", err.Error())
	fix.assertNoLeak(t)
}

func TestProfileStorageSetShowVerifyUnchanged(t *testing.T) {
	const (
		email      = "owner@example.invalid"
		legacyAddr = "https://github.com/fixture/legacy-team.git"
		circleAddr = "https://github.com/fixture/circle-friends.git"
	)
	legacyBare := newBareGitRepo(t, "legacy-team.git")
	circleBare := newBareGitRepo(t, "circle-friends.git")

	hub := cloudboxfake.New(t)
	token := hub.AddOwner(email)
	hub.SeedProfile(email, social.Profile{
		ID:         "p-owner",
		Visibility: social.VisibilityMembers,
		Cards:      map[string]social.Card{},
	})

	installGitHubStoreMock(t, hub.URL(), map[string]*githubRepoFixture{
		legacyAddr: {local: legacyBare, ownerLogin: "fixture", readers: `[{"login":"fixture"}]`},
		circleAddr: {local: circleBare, ownerLogin: "fixture", readers: `[{"login":"fixture"}]`},
	})

	// 1. Existing `profile storage set`, `profile show`, `profile storage verify` behave as before.
	legacySet := mustProfile(t, hub.URL(), token, "storage", "set", "team", "--address", legacyAddr)
	if !strings.Contains(legacySet, "Storage "+legacyAddr) {
		t.Fatalf("profile storage set output changed: %q", legacySet)
	}
	profileJSON := mustProfile(t, hub.URL(), token, "show", "--json")
	if !strings.Contains(profileJSON, legacyAddr+"#bashy-circle-storage=team") {
		t.Fatalf("profile show --json missing card link: %s", profileJSON)
	}
	legacyVerify := mustProfile(t, hub.URL(), token, "storage", "verify", "team")
	if !strings.Contains(legacyVerify, "Storage "+legacyAddr) || !strings.Contains(legacyVerify, "Provider share list: verified") {
		t.Fatalf("profile storage verify output changed: %q", legacyVerify)
	}

	// `member store show` reads the store set by `profile storage set` and reports it is not linked on the hub yet.
	shown := mustMemberStore(t, hub.URL(), token, "show", "team", "--json")
	if !strings.Contains(shown, legacyAddr) || !strings.Contains(shown, `"hub_linked":false`) || !strings.Contains(shown, `"deploy_key":false`) {
		t.Fatalf("member store show did not report unlinked legacy store: %s", shown)
	}
	if _, unlinkedVerifyErr := runMemberStore(t, hub.URL(), token, "verify", "team"); unlinkedVerifyErr == nil ||
		!strings.Contains(unlinkedVerifyErr.Error(), "bashy member store set 'team'") {
		t.Fatalf("expected member store verify on unlinked legacy store to name set fix, got %v", unlinkedVerifyErr)
	}

	// 2. Store written by `member store set` writes the identical card link so `profile show` and `profile storage verify` work unchanged.
	mustMemberStore(t, hub.URL(), token, "set", "friends", "--kind", "git", "--address", circleAddr)
	mustMemberStore(t, hub.URL(), token, "verify", "friends")
	profileJSONAfter := mustProfile(t, hub.URL(), token, "show", "--json")
	if !strings.Contains(profileJSONAfter, circleAddr+"#bashy-circle-storage=friends") {
		t.Fatalf("member store set did not write the card link: %s", profileJSONAfter)
	}
	verifyViaProfile := mustProfile(t, hub.URL(), token, "storage", "verify", "friends")
	if !strings.Contains(verifyViaProfile, "Storage "+circleAddr) {
		t.Fatalf("profile storage verify could not verify store set via member store: %q", verifyViaProfile)
	}
}

func TestCircleStoreSetDriveKindOnRcloneAddress(t *testing.T) {
	const (
		email   = "owner@example.invalid"
		address = "rclone:gdrive:circles/family"
	)
	hub := cloudboxfake.New(t)
	token := hub.AddOwner(email)
	hub.SeedProfile(email, social.Profile{ID: "p-owner", Visibility: social.VisibilityMembers, Cards: map[string]social.Card{}})
	probed := social.SetRcloneCircleStoreProbeForTest(t)

	// Explicit --kind drive.
	out := mustMemberStore(t, hub.URL(), token, "set", "family", "--kind", "drive", "--address", address)
	if !strings.Contains(out, "Circle family store (drive) "+address) {
		t.Fatalf("unexpected set output: %q", out)
	}
	// The kind defaults to drive for an rclone address.
	out = mustMemberStore(t, hub.URL(), token, "set", "family", "--address", address)
	if !strings.Contains(out, "(drive)") {
		t.Fatalf("default kind for an rclone address = %q, want drive", out)
	}
	if got := probed(); len(got) == 0 || got[0] != address {
		t.Fatalf("rclone probe calls = %v, want the circle folder %q", got, address)
	}
	show := mustMemberStore(t, hub.URL(), token, "show", "family", "--json")
	if !strings.Contains(show, `"kind":"drive"`) || !strings.Contains(show, address) {
		t.Fatalf("show = %q, want kind drive and the address", show)
	}
}

type fakeDeployKey struct {
	ID       int64  `json:"id"`
	Title    string `json:"title"`
	Key      string `json:"key"`
	ReadOnly bool   `json:"read_only"`
}

type fakeGitHubAPI struct {
	srv        *httptest.Server
	mu         sync.Mutex
	wantToken  string
	nextKeyID  int64
	keysStatus int
	keysBySlug map[string][]fakeDeployKey
}

func newFakeGitHubAPI(t *testing.T, wantToken string, repos map[string]string) *fakeGitHubAPI {
	t.Helper()
	gh := &fakeGitHubAPI{
		wantToken:  wantToken,
		keysBySlug: map[string][]fakeDeployKey{},
	}
	t.Setenv(social.StorageTestOverride, "")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	addrs := make([]string, 0, len(repos))
	for addr := range repos {
		addrs = append(addrs, addr)
	}
	slices.Sort(addrs)
	for i, addr := range addrs {
		n := strconv.Itoa(i)
		t.Setenv("GIT_CONFIG_KEY_"+n, "url."+repos[addr]+".insteadOf")
		t.Setenv("GIT_CONFIG_VALUE_"+n, addr)
		owner, repo, ok := gitstore.GitHubRepository(addr)
		if !ok {
			t.Fatalf("invalid GitHub address %q", addr)
		}
		gh.keysBySlug[strings.ToLower(owner+"/"+repo)] = nil
	}
	t.Setenv("GIT_CONFIG_COUNT", strconv.Itoa(len(addrs)))

	gh.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gh.mu.Lock()
		defer gh.mu.Unlock()
		if gh.wantToken != "" && r.Header.Get("Authorization") != "Bearer "+gh.wantToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"message":"Bad credentials"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		for slug := range gh.keysBySlug {
			owner, _, _ := strings.Cut(slug, "/")
			base := "/repos/" + slug
			switch {
			case r.Method == http.MethodGet && r.URL.Path == base:
				_, _ = fmt.Fprintf(w, `{"visibility":"private","owner":{"login":%q,"type":"User"}}`, owner)
				return
			case r.Method == http.MethodGet && r.URL.Path == base+"/collaborators":
				_, _ = fmt.Fprintf(w, `[{"login":%q}]`, owner)
				return
			case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, base+"/rules/branches/"):
				_, _ = io.WriteString(w, `[{"type":"non_fast_forward"}]`)
				return
			case r.URL.Path == base+"/keys":
				if gh.keysStatus != 0 {
					w.WriteHeader(gh.keysStatus)
					_, _ = io.WriteString(w, `{"message":"Resource not accessible by personal access token"}`)
					return
				}
				switch r.Method {
				case http.MethodGet:
					_ = json.NewEncoder(w).Encode(gh.keysBySlug[slug])
					return
				case http.MethodPost:
					var in struct {
						Title    string `json:"title"`
						Key      string `json:"key"`
						ReadOnly bool   `json:"read_only"`
					}
					if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					for _, existing := range gh.keysBySlug[slug] {
						if existing.Key == in.Key {
							w.WriteHeader(http.StatusUnprocessableEntity)
							_, _ = io.WriteString(w, `{"message":"key is already in use"}`)
							return
						}
					}
					gh.nextKeyID++
					dk := fakeDeployKey{ID: gh.nextKeyID, Title: in.Title, Key: in.Key, ReadOnly: in.ReadOnly}
					gh.keysBySlug[slug] = append(gh.keysBySlug[slug], dk)
					w.WriteHeader(http.StatusCreated)
					_ = json.NewEncoder(w).Encode(dk)
					return
				}
			case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, base+"/keys/"):
				if gh.keysStatus != 0 {
					w.WriteHeader(gh.keysStatus)
					_, _ = io.WriteString(w, `{"message":"Resource not accessible by personal access token"}`)
					return
				}
				idText := strings.TrimPrefix(r.URL.Path, base+"/keys/")
				id, err := strconv.ParseInt(idText, 10, 64)
				if err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				cur := gh.keysBySlug[slug]
				idx := slices.IndexFunc(cur, func(k fakeDeployKey) bool { return k.ID == id })
				if idx < 0 {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				gh.keysBySlug[slug] = slices.Delete(cur, idx, idx+1)
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprintf(w, `{"message":"unexpected request %s %s"}`, r.Method, r.URL.Path)
	}))
	t.Cleanup(gh.srv.Close)
	social.SetGitHubAPIBaseURLForTest(t, gh.srv.URL)
	return gh
}

func (g *fakeGitHubAPI) keys(addr string) []fakeDeployKey {
	g.mu.Lock()
	defer g.mu.Unlock()
	owner, repo, _ := gitstore.GitHubRepository(addr)
	return slices.Clone(g.keysBySlug[strings.ToLower(owner+"/"+repo)])
}

func (g *fakeGitHubAPI) seedKey(addr string, k fakeDeployKey) {
	g.mu.Lock()
	defer g.mu.Unlock()
	owner, repo, _ := gitstore.GitHubRepository(addr)
	slug := strings.ToLower(owner + "/" + repo)
	if k.ID == 0 {
		g.nextKeyID++
		k.ID = g.nextKeyID
	}
	g.keysBySlug[slug] = append(g.keysBySlug[slug], k)
}

func (g *fakeGitHubAPI) setKeysStatus(code int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.keysStatus = code
}

func (g *fakeGitHubAPI) deleteAllKeys(addr string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	owner, repo, _ := gitstore.GitHubRepository(addr)
	g.keysBySlug[strings.ToLower(owner+"/"+repo)] = nil
}

func (g *fakeGitHubAPI) hasWriteKey(addr, pubKey string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	owner, repo, ok := gitstore.GitHubRepository(addr)
	if !ok {
		return false
	}
	wantFields := strings.Fields(pubKey)
	for _, k := range g.keysBySlug[strings.ToLower(owner+"/"+repo)] {
		gotFields := strings.Fields(k.Key)
		if !k.ReadOnly && len(wantFields) >= 2 && len(gotFields) >= 2 &&
			wantFields[0] == gotFields[0] && wantFields[1] == gotFields[1] {
			return true
		}
	}
	return false
}

type fakeHubStoreRecord struct {
	Kind      string `json:"kind"`
	Address   string `json:"address"`
	PublicKey string `json:"public_key"`
	Title     string `json:"title"`
	Verified  bool   `json:"verified"`
}

type fakeStoreHub struct {
	srv         *httptest.Server
	ownerToken  string
	vaultToken  string
	mu          sync.Mutex
	etag        int
	keySeq      int
	profile     social.Profile
	secrets     map[string]string
	stores      map[string]*fakeHubStoreRecord
	verifyCalls map[string]int
	deleteCalls map[string]int
}

func newFakeStoreHub(t *testing.T, gh *fakeGitHubAPI) *fakeStoreHub {
	t.Helper()
	h := &fakeStoreHub{
		ownerToken:  "fixture-owner-token",
		vaultToken:  "fixture-vault-token",
		etag:        1,
		profile:     social.Profile{ID: "p-owner", Visibility: social.VisibilityMembers, Cards: map[string]social.Card{}},
		secrets:     map[string]string{},
		stores:      map[string]*fakeHubStoreRecord{},
		verifyCalls: map[string]int{},
		deleteCalls: map[string]int{},
	}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		w.Header().Set("Content-Type", "application/json; charset=utf-8")

		if strings.HasPrefix(r.URL.Path, "/api/v1/secrets/") {
			if r.Header.Get("Authorization") != "Bearer "+h.vaultToken {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"code":"unauthorized","error":"invalid vault token"}`)
				return
			}
			name := strings.TrimPrefix(r.URL.Path, "/api/v1/secrets/")
			val, ok := h.secrets[name]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"code":"not_found","error":"secret not found"}`)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"name": name, "value": val})
			return
		}

		if r.Header.Get("Authorization") != "Bearer "+h.ownerToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"code":"unauthorized","error":"invalid owner token"}`)
			return
		}

		switch {
		case r.URL.Path == "/api/v1/profile" && r.Method == http.MethodGet:
			w.Header().Set("ETag", fmt.Sprintf(`"v%d"`, h.etag))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":         h.profile.ID,
				"visibility": h.profile.Visibility,
				"cards":      h.profile.Cards,
				"variants":   h.profile.Variants,
			})
			return
		case r.URL.Path == "/api/v1/profile" && r.Method == http.MethodPut:
			var body struct {
				Visibility string                     `json:"visibility"`
				Cards      map[string]social.Card     `json:"cards"`
				Variants   *map[string]social.Variant `json:"variants,omitempty"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			h.profile.Visibility = body.Visibility
			h.profile.Cards = body.Cards
			if body.Variants != nil {
				h.profile.Variants = *body.Variants
			}
			h.etag++
			w.Header().Set("ETag", fmt.Sprintf(`"v%d"`, h.etag))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":         h.profile.ID,
				"visibility": h.profile.Visibility,
				"cards":      h.profile.Cards,
				"variants":   h.profile.Variants,
			})
			return
		case strings.HasPrefix(r.URL.Path, "/api/v1/chat/circles/"):
			rest := strings.TrimPrefix(r.URL.Path, "/api/v1/chat/circles/")
			circle, tail, ok := strings.Cut(rest, "/")
			if !ok || circle == "" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			switch {
			case tail == "store" && r.Method == http.MethodPost:
				var in struct {
					Kind    string `json:"kind"`
					Address string `json:"address"`
				}
				if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Kind != "git" || in.Address == "" {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = io.WriteString(w, `{"code":"invalid_store","error":"expected kind git and address"}`)
					return
				}
				h.keySeq++
				rec := &fakeHubStoreRecord{
					Kind:      in.Kind,
					Address:   in.Address,
					PublicKey: fmt.Sprintf("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFakeHubKey%d hub@example.invalid", h.keySeq),
					Title:     "bashy circle " + circle,
				}
				h.stores[circle] = rec
				_ = json.NewEncoder(w).Encode(map[string]string{
					"public_key": rec.PublicKey,
					"title":      rec.Title,
				})
				return
			case tail == "store" && r.Method == http.MethodGet:
				rec, exists := h.stores[circle]
				if !exists {
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{"code":"not_found","error":"circle store is not linked"}`)
					return
				}
				_ = json.NewEncoder(w).Encode(rec)
				return
			case tail == "store" && r.Method == http.MethodDelete:
				h.deleteCalls[circle]++
				if _, exists := h.stores[circle]; !exists {
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{"code":"not_found","error":"circle store is not linked"}`)
					return
				}
				delete(h.stores, circle)
				w.WriteHeader(http.StatusNoContent)
				return
			case tail == "store/verify" && r.Method == http.MethodPost:
				h.verifyCalls[circle]++
				rec, exists := h.stores[circle]
				if !exists {
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{"code":"not_found","error":"circle store is not linked on the hub"}`)
					return
				}
				if gh != nil && !gh.hasWriteKey(rec.Address, rec.PublicKey) {
					w.WriteHeader(http.StatusUnprocessableEntity)
					_, _ = io.WriteString(w, `{"code":"deploy_key_unverified","error":"hub probe push rejected: write deploy key is missing"}`)
					return
				}
				rec.Verified = true
				_ = json.NewEncoder(w).Encode(map[string]bool{"verified": true})
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprintf(w, `{"code":"not_found","error":"no route %s %s"}`, r.Method, r.URL.Path)
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *fakeStoreHub) store(circle string) *fakeHubStoreRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	rec := h.stores[circle]
	if rec == nil {
		return nil
	}
	cp := *rec
	return &cp
}

func (h *fakeStoreHub) verifies(circle string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.verifyCalls[circle]
}

func (h *fakeStoreHub) deletes(circle string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.deleteCalls[circle]
}

func isolateStoreCredentialEnv(t *testing.T, vaultURL, vaultToken string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BASHY_HOME", filepath.Join(home, ".bashy"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GH_CONFIG_DIR", filepath.Join(home, ".config", "gh"))
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("BASHY_API_KEY", "")
	t.Setenv("BASHY_FLEET_TOKEN", "")
	t.Setenv("BASHY_CLOUDBOX_URL", vaultURL)
	t.Setenv("BASHY_SECRETS_TOKEN", vaultToken)
	return home
}

func TestCircleStoreSetLinksHubDeployKeyAndReplacesOnRerun(t *testing.T) {
	const teamAddr = "https://github.com/fixture/team-store.git"
	teamBare := newBareGitRepo(t, "team-store.git")
	gh := newFakeGitHubAPI(t, "fixture-github-token", map[string]string{teamAddr: teamBare})
	hub := newFakeStoreHub(t, gh)
	isolateStoreCredentialEnv(t, hub.srv.URL, hub.vaultToken)
	hub.secrets["github-circle-fixture.team-store"] = "fixture-github-token"

	// Seed an unrelated deploy key on the repository to prove rerun/unlink only touch the circle's title.
	gh.seedKey(teamAddr, fakeDeployKey{Title: "ci-readonly", Key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIUnrelatedCIKey", ReadOnly: true})

	// First set: links hub store, adds exactly one write key for the circle, and verifies.
	mustMemberStore(t, hub.srv.URL, hub.ownerToken, "set", "team", "--kind", "git", "--address", teamAddr)

	firstRec := hub.store("team")
	if firstRec == nil || !firstRec.Verified || firstRec.Address != teamAddr {
		t.Fatalf("hub store after first set = %+v, want verified record for %s", firstRec, teamAddr)
	}
	if got := hub.verifies("team"); got != 1 {
		t.Fatalf("hub verify calls after first set = %d, want 1", got)
	}
	keys := gh.keys(teamAddr)
	var circleKeys []fakeDeployKey
	for _, k := range keys {
		if k.Title == "bashy circle team" {
			circleKeys = append(circleKeys, k)
		}
	}
	if len(circleKeys) != 1 || circleKeys[0].ReadOnly || circleKeys[0].Key != firstRec.PublicKey {
		t.Fatalf("circle deploy keys after first set = %+v, want 1 write key matching %q", circleKeys, firstRec.PublicKey)
	}

	firstKeyID := circleKeys[0].ID

	// Second set (rerun): hub generates a new key with the same title; existing circle key is replaced.
	mustMemberStore(t, hub.srv.URL, hub.ownerToken, "set", "team", "--kind", "git", "--address", teamAddr)

	secondRec := hub.store("team")
	if secondRec == nil || !secondRec.Verified || secondRec.PublicKey == firstRec.PublicKey {
		t.Fatalf("hub store after rerun = %+v, expected rotated verified key != %q", secondRec, firstRec.PublicKey)
	}
	if got := hub.verifies("team"); got != 2 {
		t.Fatalf("hub verify calls after rerun = %d, want 2", got)
	}
	keys = gh.keys(teamAddr)
	circleKeys = nil
	var unrelated int
	for _, k := range keys {
		switch k.Title {
		case "bashy circle team":
			circleKeys = append(circleKeys, k)
		case "ci-readonly":
			unrelated++
		}
	}
	if len(circleKeys) != 1 || circleKeys[0].ReadOnly || circleKeys[0].Key != secondRec.PublicKey || circleKeys[0].ID == firstKeyID {
		t.Fatalf("circle deploy keys after rerun = %+v (first ID %d), want 1 replaced write key matching %q", circleKeys, firstKeyID, secondRec.PublicKey)
	}
	if unrelated != 1 {
		t.Fatalf("unrelated deploy keys = %d, want 1", unrelated)
	}
}

func TestCircleStoreSetUsesHostGhCredentialWhenVaultEntryMissing(t *testing.T) {
	t.Run("hosts_yml", func(t *testing.T) {
		const teamAddr = "https://github.com/fixture/team-store.git"
		teamBare := newBareGitRepo(t, "team-store.git")
		gh := newFakeGitHubAPI(t, "fixture-host-gh-token", map[string]string{teamAddr: teamBare})
		hub := newFakeStoreHub(t, gh)
		home := isolateStoreCredentialEnv(t, hub.srv.URL, "")

		ghDir := filepath.Join(home, ".config", "gh")
		if err := os.MkdirAll(ghDir, 0o700); err != nil {
			t.Fatal(err)
		}
		hostsYAML := "github.com:\n    user: fixture\n    oauth_token: fixture-host-gh-token\n    git_protocol: https\n"
		if err := os.WriteFile(filepath.Join(ghDir, "hosts.yml"), []byte(hostsYAML), 0o600); err != nil {
			t.Fatal(err)
		}

		mustMemberStore(t, hub.srv.URL, hub.ownerToken, "set", "team", "--kind", "git", "--address", teamAddr)
		rec := hub.store("team")
		if rec == nil || !rec.Verified {
			t.Fatalf("expected set with host gh credential to link and verify on hub, got %+v", rec)
		}
		if keys := gh.keys(teamAddr); len(keys) != 1 || keys[0].ReadOnly || keys[0].Title != "bashy circle team" {
			t.Fatalf("expected 1 write deploy key from host gh credential, got %+v", keys)
		}
	})

	t.Run("gh_token_env", func(t *testing.T) {
		const teamAddr = "https://github.com/fixture/team-store.git"
		teamBare := newBareGitRepo(t, "team-store.git")
		gh := newFakeGitHubAPI(t, "fixture-env-gh-token", map[string]string{teamAddr: teamBare})
		hub := newFakeStoreHub(t, gh)
		isolateStoreCredentialEnv(t, hub.srv.URL, "")
		t.Setenv("GH_TOKEN", "fixture-env-gh-token")

		mustMemberStore(t, hub.srv.URL, hub.ownerToken, "set", "team", "--kind", "git", "--address", teamAddr)
		if rec := hub.store("team"); rec == nil || !rec.Verified {
			t.Fatalf("expected set with GH_TOKEN to link and verify on hub, got %+v", rec)
		}
	})
}

func TestCircleStoreShowReportsHubLinkAndDeployKeyAndVerifyRerunsHubProbe(t *testing.T) {
	const teamAddr = "https://github.com/fixture/team-store.git"
	teamBare := newBareGitRepo(t, "team-store.git")
	gh := newFakeGitHubAPI(t, "fixture-github-token", map[string]string{teamAddr: teamBare})
	hub := newFakeStoreHub(t, gh)
	isolateStoreCredentialEnv(t, hub.srv.URL, hub.vaultToken)
	hub.secrets["github-circle-fixture.team-store"] = "fixture-github-token"

	mustMemberStore(t, hub.srv.URL, hub.ownerToken, "set", "team", "--kind", "git", "--address", teamAddr)

	var shown struct {
		Circle    string `json:"circle"`
		Kind      string `json:"kind"`
		Address   string `json:"address"`
		HubLinked bool   `json:"hub_linked"`
		DeployKey bool   `json:"deploy_key"`
	}
	showJSON := mustMemberStore(t, hub.srv.URL, hub.ownerToken, "show", "team", "--json")
	if err := json.Unmarshal([]byte(showJSON), &shown); err != nil {
		t.Fatalf("unmarshal show --json: %v (%s)", err, showJSON)
	}
	if !shown.HubLinked || !shown.DeployKey {
		t.Fatalf("show --json after set = %+v, want hub_linked=true and deploy_key=true", shown)
	}
	showPlain := mustMemberStore(t, hub.srv.URL, hub.ownerToken, "show", "team")
	if !strings.Contains(showPlain, "hub_linked=true") || !strings.Contains(showPlain, "deploy_key=true") {
		t.Fatalf("plain show after set = %q, want hub_linked=true and deploy_key=true", showPlain)
	}

	// `verify` re-runs the hub probe (`POST .../store/verify`).
	beforeVerifies := hub.verifies("team")
	mustMemberStore(t, hub.srv.URL, hub.ownerToken, "verify", "team")
	if got := hub.verifies("team"); got != beforeVerifies+1 {
		t.Fatalf("hub verify calls = %d, want %d", got, beforeVerifies+1)
	}

	// Removing the deploy key from GitHub makes `show` report hub_linked=true, deploy_key=false,
	// and makes `verify` fail when the hub probe runs.
	gh.deleteAllKeys(teamAddr)
	showAfterKeyDrop := mustMemberStore(t, hub.srv.URL, hub.ownerToken, "show", "team", "--json")
	shown = struct {
		Circle    string `json:"circle"`
		Kind      string `json:"kind"`
		Address   string `json:"address"`
		HubLinked bool   `json:"hub_linked"`
		DeployKey bool   `json:"deploy_key"`
	}{}
	if err := json.Unmarshal([]byte(showAfterKeyDrop), &shown); err != nil {
		t.Fatalf("unmarshal show after key drop: %v (%s)", err, showAfterKeyDrop)
	}
	if !shown.HubLinked || shown.DeployKey {
		t.Fatalf("show after key drop = %+v, want hub_linked=true and deploy_key=false", shown)
	}
	if _, err := runMemberStore(t, hub.srv.URL, hub.ownerToken, "verify", "team"); err == nil ||
		!strings.Contains(err.Error(), "bashy member store set 'team'") {
		t.Fatalf("expected verify to fail when hub probe fails and name set fix, got %v", err)
	}
}

func TestCircleStoreUnlinkRemovesHubLinkAndDeployKey(t *testing.T) {
	const teamAddr = "https://github.com/fixture/team-store.git"
	teamBare := newBareGitRepo(t, "team-store.git")
	gh := newFakeGitHubAPI(t, "fixture-github-token", map[string]string{teamAddr: teamBare})
	hub := newFakeStoreHub(t, gh)
	isolateStoreCredentialEnv(t, hub.srv.URL, hub.vaultToken)
	hub.secrets["github-circle-fixture.team-store"] = "fixture-github-token"

	gh.seedKey(teamAddr, fakeDeployKey{Title: "ci-readonly", Key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIUnrelatedCIKey", ReadOnly: true})
	mustMemberStore(t, hub.srv.URL, hub.ownerToken, "set", "team", "--kind", "git", "--address", teamAddr)
	if hub.store("team") == nil || len(gh.keys(teamAddr)) != 2 {
		t.Fatalf("precondition failed: hub=%+v keys=%+v", hub.store("team"), gh.keys(teamAddr))
	}

	// Dry-run does not remove either.
	dryOut := mustMemberStore(t, hub.srv.URL, hub.ownerToken, "unlink", "team", "--dry-run")
	if !strings.Contains(dryOut, "Would unlink team store") || hub.store("team") == nil || len(gh.keys(teamAddr)) != 2 {
		t.Fatalf("dry-run mutated state or printed unexpected text: %q", dryOut)
	}

	unlinkOut := mustMemberStore(t, hub.srv.URL, hub.ownerToken, "unlink", "team")
	assertNoCardMention(t, "unlink output", unlinkOut)
	if hub.store("team") != nil || hub.deletes("team") != 1 {
		t.Fatalf("hub store after unlink = %+v (deletes=%d), want nil and 1 delete", hub.store("team"), hub.deletes("team"))
	}
	if keys := gh.keys(teamAddr); len(keys) != 1 || keys[0].Title != "ci-readonly" {
		t.Fatalf("GitHub deploy keys after unlink = %+v, want only unrelated ci-readonly key", keys)
	}

	// Rerun of unlink is idempotent.
	mustMemberStore(t, hub.srv.URL, hub.ownerToken, "unlink", "team", "--json")

	// `show` reports both hub_linked=false and deploy_key=false after unlink.
	var shown struct {
		HubLinked bool `json:"hub_linked"`
		DeployKey bool `json:"deploy_key"`
	}
	showJSON := mustMemberStore(t, hub.srv.URL, hub.ownerToken, "show", "team", "--json")
	if err := json.Unmarshal([]byte(showJSON), &shown); err != nil {
		t.Fatalf("unmarshal show after unlink: %v (%s)", err, showJSON)
	}
	if shown.HubLinked || shown.DeployKey {
		t.Fatalf("show after unlink = %+v, want hub_linked=false and deploy_key=false", shown)
	}
}

func TestCircleStoreGitHubCredentialAndScopeErrorsNameCauseAndFix(t *testing.T) {
	const teamAddr = "https://github.com/fixture/team-store.git"
	teamBare := newBareGitRepo(t, "team-store.git")
	gh := newFakeGitHubAPI(t, "fixture-github-token", map[string]string{teamAddr: teamBare})
	hub := newFakeStoreHub(t, gh)
	isolateStoreCredentialEnv(t, hub.srv.URL, "")

	// 1. Missing GitHub credential (neither vault nor host gh) names the bashy ask | bashy secret set command.
	_, missingErr := runMemberStore(t, hub.srv.URL, hub.ownerToken, "set", "team", "--kind", "git", "--address", teamAddr)
	if missingErr == nil {
		t.Fatal("expected error when GitHub credential is missing")
	}
	assertNoCardMention(t, "missing GitHub credential", missingErr.Error())
	if !strings.Contains(missingErr.Error(), "github-circle-fixture.team-store") ||
		!strings.Contains(missingErr.Error(), "bashy ask") ||
		!strings.Contains(missingErr.Error(), "| bashy secret set github-circle-fixture.team-store") {
		t.Fatalf("missing credential error did not name bashy ask | bashy secret set fix: %v", missingErr)
	}

	// 2. HTTP 403 from GitHub when managing deploy keys names the admin cause and required scope fix.
	isolateStoreCredentialEnv(t, hub.srv.URL, hub.vaultToken)
	hub.secrets["github-circle-fixture.team-store"] = "fixture-github-token"
	gh.setKeysStatus(http.StatusForbidden)

	_, scopeErr := runMemberStore(t, hub.srv.URL, hub.ownerToken, "set", "team", "--kind", "git", "--address", teamAddr)
	if scopeErr == nil {
		t.Fatal("expected error on 403 from GitHub deploy keys API")
	}
	assertNoCardMention(t, "GitHub 403 scope error", scopeErr.Error())
	if strings.Contains(scopeErr.Error(), "fixture-github-token") {
		t.Fatal("GitHub token leaked in error message")
	}
	if !strings.Contains(scopeErr.Error(), "403") ||
		!strings.Contains(scopeErr.Error(), "admin") ||
		!strings.Contains(scopeErr.Error(), "repo") ||
		!strings.Contains(scopeErr.Error(), "bashy secret set github-circle-fixture.team-store") {
		t.Fatalf("403 error did not name admin cause, repo scope and secret fix: %v", scopeErr)
	}

	// 3. `unlink` also names the admin scope fix on a 403 from GitHub.
	gh.setKeysStatus(0)
	mustMemberStore(t, hub.srv.URL, hub.ownerToken, "set", "team", "--kind", "git", "--address", teamAddr)
	gh.setKeysStatus(http.StatusForbidden)
	_, unlinkScopeErr := runMemberStore(t, hub.srv.URL, hub.ownerToken, "unlink", "team")
	if unlinkScopeErr == nil || !strings.Contains(unlinkScopeErr.Error(), "403") ||
		!strings.Contains(unlinkScopeErr.Error(), "repo") ||
		!strings.Contains(unlinkScopeErr.Error(), "bashy secret set github-circle-fixture.team-store") {
		t.Fatalf("unlink 403 error did not name scope fix: %v", unlinkScopeErr)
	}
	assertNoCardMention(t, "unlink GitHub 403 scope error", unlinkScopeErr.Error())
}
