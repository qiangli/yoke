package chat

import (
	"github.com/qiangli/yoke/pkg/coopauth"
	"slices"
	"strings"
	"testing"
)

func TestRemoteOfferEnvironment(t *testing.T) {
	t.Setenv("BASHY_FORCE_AGENT_SHELL", "0")
	t.Setenv("BASHY_OFFER_RELATION", "owner")
	t.Setenv("BASHY_FLEET_TOKEN", "fixture-token")
	t.Setenv("BASHY_API_KEY", "fixture-key")
	ctx := coopauth.WithOfferCaller(t.Context(), coopauth.OfferCaller{User: "fixture", Relation: "member"})
	env := agentChildEnv(ctx)
	if !slices.Contains(env, "BASHY_OFFER_USER=fixture") || !slices.Contains(env, "BASHY_OFFER_RELATION=member") || slices.Contains(env, "BASHY_OFFER_RELATION=owner") {
		t.Fatal("incorrect caller")
	}
	for _, v := range env {
		if strings.Contains(v, "fixture-token") || strings.Contains(v, "fixture-key") {
			t.Fatal("credential passed to command")
		}
	}
}
