package secrets

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestWorkerRedactsUnregisteredEnvironmentCredential(t *testing.T) {
	const fake = "fixture-value-for-fleet"
	r := EnvValueRedactor([]string{"BASHY_FLEET_TOKEN=" + fake, "EDITOR=fixture-editor"})
	if bytes.Contains(r.Redact([]byte(fake)), []byte(fake)) {
		t.Fatal("unregistered credential was exposed")
	}
	if !bytes.Equal(r.Redact([]byte("fixture-editor")), []byte("fixture-editor")) {
		t.Fatal("ordinary setting was masked")
	}
}

func TestWorkerEnvProjectsOnlyNamedCredentialsAndReportsOnce(t *testing.T) {
	parent := []string{
		"OPENAI_API_KEY=fixture-model",
		"DHNT_API_KEY=fixture-gateway",
		"AWS_ACCESS_KEY_ID=fixture-cloud",
		"BASHY_FLEET_TOKEN=fixture-owner",
		"BASHY_FLEET_TOKEN=fixture-owner",
		"BASHY_ALLOW_AGENT_SECRETS=AWS_ACCESS_KEY_ID",
		"EDITOR=vi",
	}
	var notice bytes.Buffer
	env := WorkerEnv("", parent, parent, []string{"OPENAI_API_KEY", "BASHY_FLEET_TOKEN"}, nil, &notice)
	for _, name := range []string{"OPENAI_API_KEY", "AWS_ACCESS_KEY_ID", "EDITOR"} {
		if !slices.ContainsFunc(env, func(pair string) bool { return strings.HasPrefix(pair, name+"=") }) {
			t.Errorf("%s did not reach worker", name)
		}
	}
	for _, name := range []string{"BASHY_FLEET_TOKEN", "DHNT_API_KEY", AllowAgentSecretsEnv} {
		if slices.ContainsFunc(env, func(pair string) bool { return strings.HasPrefix(pair, name+"=") }) {
			t.Errorf("%s reached worker unexpectedly", name)
		}
	}
	if notice.String() != "bashy: withheld worker environment variables: BASHY_FLEET_TOKEN, DHNT_API_KEY\nbashy: granted worker environment variables: AWS_ACCESS_KEY_ID\n" {
		t.Fatal("expected one notice per action, listing each name once")
	}
}

func TestRoundTwoWorkerCredentialNames(t *testing.T) {
	names := []string{"DATABASE_URL", "PGPASSWORD", "MYSQL_PWD", "DB_PASS", "GITHUB_PAT", "SENTRY_DSN", "ANTHROPIC_CUSTOM_HEADERS", "GIT_CONFIG_PARAMETERS"}
	parent := []string{"SSH_AUTH_SOCK=/fixture/socket"}
	for _, name := range names {
		parent = append(parent, name+"=fixture-only")
	}
	var notice bytes.Buffer
	env := WorkerEnv("", parent, parent, nil, nil, &notice)
	if len(env) != 2 || !strings.Contains(strings.Join(env, "\n"), "SSH_AUTH_SOCK=") {
		t.Error("expected SSH agent socket and worker marker only")
	}
	for _, name := range names {
		if !strings.Contains(notice.String(), name) {
			t.Errorf("missing withholding notice for %s", name)
		}
	}
}

func TestRoundTwoWorkerGrantsAreNotTransitive(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	dir := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "bashy")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secrets.map"), []byte("OTHER_TOKEN=fixture-binding\n"), 0600); err != nil {
		t.Fatal(err)
	}
	parent := []string{AllowAgentSecretsEnv + "=PRIVATE_TOKEN", "PRIVATE_TOKEN=fixture-inherited"}
	var notice bytes.Buffer
	env := WorkerEnv("", parent, parent, nil, nil, &notice)
	if !strings.Contains(notice.String(), "granted worker environment variables: PRIVATE_TOKEN") {
		t.Error("grant was not announced")
	}
	env = append(env, AllowAgentSecretsEnv+"=PRIVATE_TOKEN,OTHER_TOKEN")
	notice.Reset()
	child := WorkerEnv("", env, env, nil, nil, &notice)
	if strings.Contains(strings.Join(child, "\n"), "_TOKEN=") {
		t.Error("worker granted a credential")
	}
	if !strings.Contains(notice.String(), "dropped") || !strings.Contains(notice.String(), "PRIVATE_TOKEN") {
		t.Error("previously granted name was not reported dropped")
	}
}

func TestWorkerGrantOneAsksForNames(t *testing.T) {
	parent := []string{AllowAgentSecretsEnv + "=1"}
	var notice bytes.Buffer
	WorkerEnv("", parent, parent, nil, nil, &notice)
	if strings.Count(notice.String(), "\n") != 1 || !strings.Contains(notice.String(), "wants variable names") {
		t.Fatal("expected a one-line request for variable names")
	}
}
