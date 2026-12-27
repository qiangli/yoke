package chat

import (
	"context"
	"strings"
	"testing"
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
