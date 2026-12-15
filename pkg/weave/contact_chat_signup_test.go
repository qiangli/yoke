package weave

import (
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
)

func TestMemberContactRequiresSignupBeforeLookup(t *testing.T) {
	home := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "BASHY_HOME", "XDG_CONFIG_HOME", "BASHY_FLEET_DIR"} {
		t.Setenv(key, home)
	}
	for _, key := range []string{"BASHY_FLEET_TOKEN", "BASHY_API_KEY", "CLOUDBOX_TOKEN"} {
		t.Setenv(key, "")
	}
	prev := bus.InstanceStoreFn
	t.Cleanup(func() { bus.InstanceStoreFn = prev })
	bus.InstanceStoreFn = func() *fleet.InstanceStore { t.Fatal("recipient lookup before sign-up"); return nil }
	for _, target := range []string{"@workshop.scheduler", "@team.north.helper"} {
		cmd := NewOutpostChatCmd()
		cmd.SetArgs([]string{"send", target, "hello"})
		err := cmd.Execute()
		if err == nil || !strings.Contains(err.Error(), "Sign up") || !strings.Contains(err.Error(), "bashy login") || strings.Contains(err.Error(), "recipient-unknown") {
			t.Fatalf("unexpected refusal: %v", err)
		}
	}
}

func TestMemberMentionPreservesLocalAndOutpostRouting(t *testing.T) {
	for _, target := range []string{"local", "@steward", "@agent@team.example", "agent@team.example", "instance/123", "@.seat", "@team."} {
		if memberMention(target) {
			t.Errorf("unexpected member mention %q", target)
		}
	}
}
