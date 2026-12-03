package sphere

import (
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
		}, func(_ *cobra.Command, args ...string) error {
			got = args
			return nil
		})
		cmd.SetArgs(tt.args)
		if err := cmd.Execute(); err != nil || !slices.Equal(got, tt.want) {
			t.Fatalf("chat %v forwarded %v, %v, want %v", tt.args, got, err, tt.want)
		}
	}
}
