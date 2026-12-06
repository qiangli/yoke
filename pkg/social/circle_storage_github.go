package social

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/qiangli/yoke/pkg/feed/gitstore"
	"gopkg.in/yaml.v3"
)

var githubAPIBaseURL = "https://api.github.com"

type githubStorage struct {
	owner, repo, token, fix string
}

func newGitHubStorage(address string) *githubStorage {
	owner, repo, ok := gitstore.GitHubRepository(address)
	if !ok {
		return nil
	}
	return &githubStorage{owner: owner, repo: repo}
}

func (g *githubStorage) request(ctx context.Context, method, path string, body, out any) (int, bool, error) {
	var data io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, false, err
		}
		data = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(githubAPIBaseURL, "/")+path, data)
	if err != nil {
		return 0, false, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if g.token != "" {
		req.Header.Set("Authorization", "Bearer "+g.token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := AccountHTTPClient().Do(req)
	if err != nil {
		return 0, false, fmt.Errorf("GitHub API unavailable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return resp.StatusCode, false, fmt.Errorf("GitHub returned HTTP %d", resp.StatusCode)
	}
	if out != nil {
		err = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out)
	}
	return resp.StatusCode, strings.Contains(resp.Header.Get("Link"), `rel="next"`), err
}

func (g *githubStorage) path() string {
	return "/repos/" + g.owner + "/" + g.repo
}

func (g *githubStorage) checkRepository(ctx context.Context, create bool) error {
	var repo struct{ Visibility string }
	status, _, err := g.request(ctx, http.MethodGet, g.path(), nil, &repo)
	if status == http.StatusNotFound && create {
		var user struct{ Login string }
		if _, _, err := g.request(ctx, http.MethodGet, "/user", nil, &user); err != nil {
			return storageCheckError("credential", g.fix, err)
		}
		if !strings.EqualFold(g.owner, user.Login) {
			return storageCheckError("credential", g.fix, fmt.Errorf("creation requires the GitHub account in the address or an existing private organization repository"))
		}
		status, _, err = g.request(ctx, http.MethodPost, "/user/repos", map[string]any{
			"name": g.repo, "private": true, "auto_init": true,
		}, &repo)
	}
	if err != nil {
		step := "address"
		switch status {
		case http.StatusUnauthorized, http.StatusForbidden:
			step = "credential"
		case http.StatusNotFound:
			step = "address or credential"
		}
		return storageCheckError(step, g.fix, err)
	}
	if repo.Visibility != "private" {
		return storageCheckError("share list", g.fix, fmt.Errorf("GitHub repository visibility must be private"))
	}
	return nil
}

func (g *githubStorage) readers(ctx context.Context) ([]string, error) {
	var readers []string
	for page := 1; ; page++ {
		var rows []struct{ Login string }
		_, more, err := g.request(ctx, http.MethodGet, g.path()+"/collaborators?per_page=100&page="+strconv.Itoa(page), nil, &rows)
		if err != nil {
			return nil, fmt.Errorf("GitHub share list unavailable: %w", err)
		}
		for _, row := range rows {
			if row.Login != "" {
				readers = append(readers, row.Login)
			}
		}
		if !more {
			break
		}
	}
	slices.Sort(readers)
	return slices.Compact(readers), nil
}

func (g *githubStorage) protect(ctx context.Context, branch string) string {
	var rules []struct{ Type string }
	_, _, err := g.request(ctx, http.MethodGet, g.path()+"/rules/branches/"+url.PathEscape(branch), nil, &rules)
	if err != nil {
		return "could not inspect GitHub branch rules"
	}
	if slices.ContainsFunc(rules, func(rule struct{ Type string }) bool { return rule.Type == "non_fast_forward" }) {
		return "already enabled for " + branch
	}
	_, _, err = g.request(ctx, http.MethodPost, g.path()+"/rulesets", map[string]any{
		"name": "Bashy circle storage " + branch, "target": "branch", "enforcement": "active",
		"conditions": map[string]any{"ref_name": map[string]any{"include": []string{"refs/heads/" + branch}, "exclude": []string{}}},
		"rules":      []map[string]string{{"type": "non_fast_forward"}},
	}, nil)
	if err != nil {
		return "could not enable GitHub ruleset: " + err.Error()
	}
	return "enabled for " + branch
}

type githubDeployKey struct {
	ID       int64  `json:"id"`
	Title    string `json:"title"`
	Key      string `json:"key"`
	ReadOnly bool   `json:"read_only"`
}

func (g *githubStorage) secretName() string {
	return "github-circle-" + strings.ToLower(g.owner+"."+g.repo)
}

func sshKeyMaterial(key string) string {
	fields := strings.Fields(strings.TrimSpace(key))
	if len(fields) >= 2 {
		return fields[0] + " " + fields[1]
	}
	return strings.TrimSpace(key)
}

func (g *githubStorage) deployKeyError(status int, op string, err error) error {
	sec := g.secretName()
	switch status {
	case http.StatusForbidden:
		return fmt.Errorf("GitHub token lacks admin rights on %s/%s to %s deploy keys (HTTP 403): grant the token 'repo' scope (or fine-grained repository 'Administration: Read and write' and 'Contents: Read and write' permissions), then run bashy ask --name %s --stdout --prompt 'GitHub token with repo admin scope' | bashy secret set %s (or bashy gh auth refresh -h github.com -s repo)",
			g.owner, g.repo, op, sec, sec)
	case http.StatusUnauthorized:
		return fmt.Errorf("GitHub rejected the repository credential for %s/%s (HTTP 401); run bashy ask --name %s --stdout --prompt 'GitHub token with repo admin scope' | bashy secret set %s",
			g.owner, g.repo, sec, sec)
	default:
		return fmt.Errorf("could not %s GitHub deploy key on %s/%s: %w", op, g.owner, g.repo, err)
	}
}

func (g *githubStorage) listDeployKeys(ctx context.Context) ([]githubDeployKey, int, error) {
	var keys []githubDeployKey
	for page := 1; ; page++ {
		var rows []githubDeployKey
		status, more, err := g.request(ctx, http.MethodGet, g.path()+"/keys?per_page=100&page="+strconv.Itoa(page), nil, &rows)
		if err != nil {
			return nil, status, err
		}
		keys = append(keys, rows...)
		if !more {
			break
		}
	}
	return keys, http.StatusOK, nil
}

func (g *githubStorage) installWriteDeployKey(ctx context.Context, title, publicKey string) error {
	keys, status, err := g.listDeployKeys(ctx)
	if err != nil {
		return storageCheckError("deploy key", g.fix, g.deployKeyError(status, "list", err))
	}
	for _, k := range keys {
		if k.Title != title {
			continue
		}
		delStatus, _, delErr := g.request(ctx, http.MethodDelete, fmt.Sprintf("%s/keys/%d", g.path(), k.ID), nil, nil)
		if delErr != nil && delStatus != http.StatusNotFound {
			return storageCheckError("deploy key", g.fix, g.deployKeyError(delStatus, "replace", delErr))
		}
	}
	addStatus, _, addErr := g.request(ctx, http.MethodPost, g.path()+"/keys", map[string]any{
		"title":     title,
		"key":       publicKey,
		"read_only": false,
	}, nil)
	if addErr != nil {
		return storageCheckError("deploy key", g.fix, g.deployKeyError(addStatus, "add", addErr))
	}
	return nil
}

func (g *githubStorage) removeDeployKeysByTitle(ctx context.Context, title string) error {
	keys, status, err := g.listDeployKeys(ctx)
	if err != nil {
		return storageCheckError("deploy key", g.fix, g.deployKeyError(status, "list", err))
	}
	for _, k := range keys {
		if k.Title != title {
			continue
		}
		delStatus, _, delErr := g.request(ctx, http.MethodDelete, fmt.Sprintf("%s/keys/%d", g.path(), k.ID), nil, nil)
		if delErr != nil && delStatus != http.StatusNotFound {
			return storageCheckError("deploy key", g.fix, g.deployKeyError(delStatus, "remove", delErr))
		}
	}
	return nil
}

func (g *githubStorage) hasWriteDeployKey(ctx context.Context, title, wantPublicKey string) (bool, error) {
	keys, status, err := g.listDeployKeys(ctx)
	if status == http.StatusNotFound {
		return false, nil
	}
	if err != nil {
		return false, storageCheckError("deploy key", g.fix, g.deployKeyError(status, "inspect", err))
	}
	wantMat := sshKeyMaterial(wantPublicKey)
	for _, k := range keys {
		if k.ReadOnly || k.Title != title {
			continue
		}
		if wantMat != "" && sshKeyMaterial(k.Key) != wantMat {
			continue
		}
		return true, nil
	}
	return false, nil
}

func resolveGitHubToken(ctx context.Context, address string, allowHostGH bool) (string, error) {
	token, err := gitstore.GitHubToken(ctx, address)
	if err == nil && token != "" {
		return token, nil
	}
	if !allowHostGH {
		return "", err
	}
	if hostTok := hostGitHubToken(ctx); hostTok != "" {
		return hostTok, nil
	}
	if err != nil && strings.Contains(err.Error(), "could not read repository credential") {
		return "", err
	}
	repo := newGitHubStorage(address)
	if repo == nil {
		return "", err
	}
	sec := repo.secretName()
	return "", fmt.Errorf("GitHub repository credential %s is missing (checked bashy secret and host gh); run bashy ask --name %s --stdout --prompt 'GitHub token with repo admin access' | bashy secret set %s",
		sec, sec, sec)
}

func hostGitHubToken(ctx context.Context) string {
	for _, k := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		if tok := strings.TrimSpace(os.Getenv(k)); tok != "" {
			return tok
		}
	}
	cfgDir := ghConfigDir()
	if cfgDir == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(cfgDir, "hosts.yml"))
	if err != nil {
		return ""
	}
	var hosts map[string]struct {
		OAuthToken string `yaml:"oauth_token"`
		User       string `yaml:"user"`
		Users      map[string]struct {
			OAuthToken string `yaml:"oauth_token"`
		} `yaml:"users"`
	}
	if err := yaml.Unmarshal(raw, &hosts); err != nil {
		return ""
	}
	hasGitHubHost := false
	for host, entry := range hosts {
		if !strings.EqualFold(strings.TrimSuffix(host, "."), "github.com") {
			continue
		}
		hasGitHubHost = true
		if entry.User != "" {
			if u, ok := entry.Users[entry.User]; ok && strings.TrimSpace(u.OAuthToken) != "" {
				return strings.TrimSpace(u.OAuthToken)
			}
		}
		if strings.TrimSpace(entry.OAuthToken) != "" {
			return strings.TrimSpace(entry.OAuthToken)
		}
		for _, u := range entry.Users {
			if strings.TrimSpace(u.OAuthToken) != "" {
				return strings.TrimSpace(u.OAuthToken)
			}
		}
	}
	if !hasGitHubHost {
		return ""
	}
	ghBin, err := exec.LookPath("gh")
	if err != nil {
		return ""
	}
	cmd := exec.CommandContext(ctx, ghBin, "auth", "token", "--hostname", "github.com")
	cmd.Env = append(os.Environ(), "GH_CONFIG_DIR="+cfgDir, "GH_PROMPT_DISABLED=1", "NO_COLOR=1")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func ghConfigDir() string {
	if dir := strings.TrimSpace(os.Getenv("GH_CONFIG_DIR")); dir != "" {
		return dir
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "gh")
	}
	if runtime.GOOS == "windows" {
		if appData := strings.TrimSpace(os.Getenv("AppData")); appData != "" {
			return filepath.Join(appData, "GitHub CLI")
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".config", "gh")
	}
	return ""
}
