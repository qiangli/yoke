package secrets

import (
	"bytes"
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
	if notice.String() != "bashy: withheld worker environment variables: BASHY_FLEET_TOKEN, DHNT_API_KEY\n" {
		t.Fatal("expected one name-only notice")
	}
}
