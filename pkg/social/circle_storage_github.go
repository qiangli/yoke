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
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var githubStoragePart = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

type githubStorage struct {
	address, owner, repo, token string
}

func newGitHubStorage(address string) *githubStorage {
	u, _ := url.Parse(address)
	if u == nil || !strings.EqualFold(u.Host, "github.com") {
		return nil
	}
	owner, repo, ok := strings.Cut(strings.TrimPrefix(u.Path, "/"), "/")
	repo = strings.TrimSuffix(repo, ".git")
	if !ok || !githubStoragePart.MatchString(owner) || !githubStoragePart.MatchString(repo) {
		return nil
	}
	token := os.Getenv("GH_TOKEN")
	if token == "" {
		token = os.Getenv("GITHUB_TOKEN")
	}
	return &githubStorage{address, owner, repo, token}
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
	req, err := http.NewRequestWithContext(ctx, method, "https://api.github.com"+path, data)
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

func missingStorageCredential(retry string) error {
	ask := `bashy ask --channel rendezvous --kind secret --name GH_TOKEN --prompt 'GitHub token with access to the circle repository'`
	fix := `value_file=$(` + ask + `) && GH_TOKEN="$(cat -- "$value_file")" ` + retry
	return storageCheckError("credential", fix, fmt.Errorf("GitHub credential is missing"))
}

func (g *githubStorage) checkRepository(ctx context.Context, create bool) error {
	fix := VerifyStorageFix(g.address)

	var repo struct{ Visibility string }
	status, _, err := g.request(ctx, http.MethodGet, g.path(), nil, &repo)
	if status == http.StatusNotFound && create {
		var user struct{ Login string }
		if _, _, err := g.request(ctx, http.MethodGet, "/user", nil, &user); err != nil {
			return storageCheckError("credential", fix, err)
		}
		if !strings.EqualFold(g.owner, user.Login) {
			return storageCheckError("credential", fix, fmt.Errorf("creation requires the GitHub account in the address or an existing private organization repository"))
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
		return storageCheckError(step, fix, err)
	}
	if repo.Visibility != "private" {
		return storageCheckError("share list", fix, fmt.Errorf("GitHub repository visibility must be private"))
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
