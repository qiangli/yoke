package chat

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/secrets"
)

func TestWorkerDoesNotInheritFleetOrGatewayCredentials(t *testing.T) {
	pinChildEnvIsolation(t)
	t.Setenv("BASHY_FLEET_TOKEN", "fixture-owner-fleet")
	t.Setenv("DHNT_API_KEY", "fixture-owner-gateway")
	t.Setenv("BASHY_ALLOW_AGENT_SECRETS", "")
	for _, pair := range agentChildEnv(context.Background()) {
		name, _, _ := strings.Cut(pair, "=")
		if name == "BASHY_FLEET_TOKEN" || name == "DHNT_API_KEY" {
			t.Fatalf("worker inherited %s", name)
		}
	}
}

func TestWorkerDoesNotBorrowAnotherBindingLease(t *testing.T) {
	pinChildEnvIsolation(t)
	t.Setenv(sprintLeaseTokenEnv, "fixture-manager-lease")
	l := ownerLaunch("claude")
	l.Nick = "other-binding"
	if childEnvHasName(agentChildEnv(withLaunch(context.Background(), l)), sprintLeaseTokenEnv) {
		t.Fatal("worker inherited another binding's sprint lease")
	}
}

func TestWorkerAcceptsNamedFleetGrant(t *testing.T) {
	pinChildEnvIsolation(t)
	t.Setenv("BASHY_FLEET_TOKEN", "fixture-owner-fleet")
	t.Setenv("DHNT_API_KEY", "fixture-owner-gateway")
	t.Setenv("BASHY_ALLOW_AGENT_SECRETS", "BASHY_FLEET_TOKEN")
	env := agentChildEnv(context.Background())
	if !childEnvHasName(env, "BASHY_FLEET_TOKEN") || childEnvHasName(env, "DHNT_API_KEY") {
		t.Fatal("worker received the wrong credential names")
	}
	if childEnvHasName(env, "BASHY_ALLOW_AGENT_SECRETS") {
		t.Fatal("worker inherited the launch's grant policy")
	}
}

func TestDelegateReportsGrantDroppedBySubscriptionPolicy(t *testing.T) {
	pinChildEnvIsolation(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("BASHY_FORCE_AGENT_SHELL", "0")
	t.Setenv(secrets.AllowAgentSecretsEnv, "OPENAI_API_KEY")
	t.Setenv("OPENAI_API_KEY", "fixture-only-metered")
	ctx := context.WithValue(context.Background(), delegateKey{}, &delegateGuard{})
	var notices bytes.Buffer
	cmd := agentCommandWithNotice(ctx, "fixture-agent", nil, "", &notices)
	if slices.ContainsFunc(cmd.Env, func(pair string) bool { return strings.HasPrefix(pair, "OPENAI_API_KEY=") }) {
		t.Error("metered credential reached delegate")
	}
	for _, action := range []string{"granted", "dropped"} {
		if !strings.Contains(notices.String(), action+" worker environment variables: OPENAI_API_KEY") {
			t.Errorf("%s notice missing for OPENAI_API_KEY", action)
		}
	}
}
