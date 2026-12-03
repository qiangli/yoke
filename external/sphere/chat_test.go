package sphere

import (
	"context"
	"errors"

	"slices"
	"testing"

	"github.com/spf13/cobra"
)

func TestChatForwardsResolvedArguments(t *testing.T) {
	addr := "contact@" + "example.invalid"
	for _, tt := range []struct {
		args, want []string
	}{
		{[]string{"send", "Contact Name", "hello", "--to=owner"}, []string{"chat", "send", "--to=owner", "--", addr, "hello"}},
		{[]string{"read", "Contact Name", "--since=id", "--json"}, []string{"chat", "read", "--since=id", "--json", "--", addr}},
		{[]string{"list", "--json"}, []string{"chat", "list", "--json"}},
	} {
		var got []string
		cmd := newChatCommand(func(name string) (string, error) {
			if name != "Contact Name" {
				t.Fatalf("unexpected contact %q", name)
			}
			return addr, nil
		}, func(context.Context, string, string) error { return nil }, func(_ *cobra.Command, args ...string) error {
			got = args
			return nil
		})
		cmd.SetArgs(tt.args)
		if err := cmd.Execute(); err != nil || !slices.Equal(got, tt.want) {
			t.Fatalf("chat %v forwarded %v, %v, want %v", tt.args, got, err, tt.want)
		}
	}
}

func TestChatRefusalStopsDispatch(t *testing.T) {
	denied := errors.New("contact scope refused")
	cmd := newChatCommand(func(string) (string, error) {
		return "contact@" + "example.invalid", nil
	}, func(_ context.Context, email, role string) error {
		if email != "contact@"+"example.invalid" || role != "steward" {
			t.Fatalf("unexpected scope check: %q, %q", email, role)
		}
		return denied
	}, func(*cobra.Command, ...string) error {
		t.Fatal("dispatched a refused contact action")
		return nil
	})
	cmd.SetArgs([]string{"send", "Contact Name", "hello"})
	if err := cmd.Execute(); !errors.Is(err, denied) {
		t.Fatalf("scope refusal = %v", err)
	}
}
