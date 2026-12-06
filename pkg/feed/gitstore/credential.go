package gitstore

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/qiangli/yoke/pkg/secrets"
)

var (
	githubOwner = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*$`)
	githubRepo  = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

// GitHubRepository identifies a credential-free GitHub HTTPS store.
func GitHubRepository(address string) (owner, repo string, ok bool) {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Hostname(), "github.com") ||
		u.Port() != "" && u.Port() != "443" || u.User != nil || u.Fragment != "" || u.ForceQuery || u.RawQuery != "" {
		return "", "", false
	}
	owner, repo, ok = strings.Cut(strings.TrimPrefix(u.Path, "/"), "/")
	repo = strings.TrimSuffix(repo, ".git")
	return owner, repo, ok && githubOwner.MatchString(owner) && githubRepo.MatchString(repo) && repo != "." && repo != ".."
}

// GitHubToken reads the current outpost's vault entry for this repository.
// The entry is shared by Git transport and GitHub repository diagnostics.
func GitHubToken(ctx context.Context, address string) (string, error) {
	name, err := githubCredentialName(address)
	if err != nil {
		return "", err
	}
	token, err := readGitHubToken(ctx, name)
	if err == nil && token == "" {
		err = missingGitHubCredential(name)
	}
	return token, err
}

func githubCredentialName(address string) (string, error) {
	owner, repo, ok := GitHubRepository(address)
	if !ok {
		return "", fmt.Errorf("invalid GitHub store address; use a credential-free HTTPS repository URL with bashy profile storage set")
	}
	return "github-circle-" + strings.ToLower(owner+"."+repo), nil
}

func readGitHubToken(ctx context.Context, name string) (string, error) {
	client, err := (secrets.Config{}).ResolveContext(ctx)
	if err != nil {
		return "", fmt.Errorf("cannot open the outpost vault for %s: %w; check bashy secret list", name, err)
	}
	token, err := client.GetContext(ctx, name)
	if err != nil && !errors.Is(err, secrets.ErrSecretNotFound) {
		return "", fmt.Errorf("could not read repository credential %s from the outpost vault; check bashy secret list", name)
	}
	return strings.TrimSpace(token), nil
}

func missingGitHubCredential(name string) error {
	return fmt.Errorf("GitHub repository credential %s is missing; run bashy ask --name %s --stdout --prompt 'GitHub token with access to this repository' | bashy secret set %s", name, name, name)
}

// RunRemote supplies a repository token in the Git child's environment when
// one is configured. Otherwise Git uses the host's credential configuration.
func RunRemote(ctx context.Context, remote, dir string, args ...string) ([]byte, error) {
	u, err := url.Parse(remote)
	if err != nil || !strings.EqualFold(strings.TrimSuffix(u.Hostname(), "."), "github.com") {
		return Run(ctx, dir, args...)
	}
	name, err := githubCredentialName(remote)
	if err != nil {
		return nil, err
	}
	token, err := readGitHubToken(ctx, name)
	if err != nil && !errors.Is(err, secrets.ErrNoToken) {
		return nil, err
	}
	if token == "" {
		out, err := Run(ctx, dir, args...)
		if err != nil && gitAuthenticationFailed(err) {
			err = fmt.Errorf("%w; %s", err, missingGitHubCredential(name))
		}
		return out, err
	}
	basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	count := os.Getenv("GIT_CONFIG_COUNT")
	index := 0
	if count != "" {
		index, err = strconv.Atoi(count)
		if err != nil || index < 0 || index > math.MaxInt-8 {
			return nil, fmt.Errorf("invalid GIT_CONFIG_COUNT for the store command; run unset GIT_CONFIG_COUNT and retry")
		}
	}
	env := append(os.Environ(), "GIT_ASKPASS=", "SSH_ASKPASS=", "GIT_CONFIG_PARAMETERS=",
		"GIT_TRACE_REDACT=1", "GIT_TRACE2_ENV_VARS=", "GIT_TRACE2_CONFIG_PARAMS=")
	for _, setting := range [][2]string{
		{"credential.helper", ""},
		{"core.askPass", ""},
		{"credential." + remote + ".helper", ""},
		{"http." + remote + ".extraHeader", ""},
		{"http." + remote + ".extraHeader", "Authorization: Basic " + basic},
		{"http.followRedirects", "false"},
		{"http." + remote + ".followRedirects", "false"},
	} {
		n := strconv.Itoa(index)
		env = append(env, "GIT_CONFIG_KEY_"+n+"="+setting[0], "GIT_CONFIG_VALUE_"+n+"="+setting[1])
		index++
	}
	env = append(env, "GIT_CONFIG_COUNT="+strconv.Itoa(index))
	return run(ctx, env, strings.NewReplacer(token, "[redacted]", basic, "[redacted]"), dir, args...)
}

func gitAuthenticationFailed(err error) bool {
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "authentication failed") ||
		strings.Contains(message, "could not read username") ||
		strings.Contains(message, "could not read password") ||
		strings.Contains(message, "the requested url returned error: 401")
}
