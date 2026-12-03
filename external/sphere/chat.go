package sphere

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"

	"github.com/qiangli/yoke/external/meshagent"
	"github.com/qiangli/yoke/pkg/contacts"
	"github.com/spf13/cobra"
)

func runChat(parent *cobra.Command, args []string) error {
	cmd := newChatCommand(contacts.ChatAddress, contacts.AuthorizeChat, func(cmd *cobra.Command, args ...string) error {
		return meshagent.Exec(cmd.Context(), args...)
	})
	cmd.SetArgs(args)
	cmd.SetOut(parent.OutOrStdout())
	cmd.SetErr(parent.ErrOrStderr())
	return reportChatError(parent.ErrOrStderr(), cmd.ExecuteContext(parent.Context()))
}

// reportChatError prints a chat failure once. Both this command and `peer`
// silence cobra errors, so an unprinted error (a scope refusal, an unknown
// contact) would otherwise exit 1 with no reason. Outpost's own failures are
// already printed by the child process.
func reportChatError(w io.Writer, err error) error {
	var exit *exec.ExitError
	switch {
	case err == nil, errors.Is(err, meshagent.ErrNotFound):
		return err
	case errors.As(err, &exit):
		return errHandled
	default:
		fmt.Fprintf(w, "peer chat: %v\n", err)
		return errHandled
	}
}

func newChatCommand(resolve func(string) (string, error), authorize func(context.Context, string, string) error, exec func(*cobra.Command, ...string) error) *cobra.Command {
	root := &cobra.Command{Use: "chat", Short: "Send and read direct messages", SilenceUsage: true, SilenceErrors: true}
	root.CompletionOptions.DisableDefaultCmd = true
	var role, since string
	var readJSON, listJSON bool
	send := &cobra.Command{Use: "send CONTACT TEXT", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
		address, err := resolve(args[0])
		if err != nil {
			return err
		}
		if err := authorize(cmd.Context(), address, role); err != nil {
			return err
		}
		return exec(cmd, "chat", "send", "--to="+role, "--", address, args[1])
	}}
	send.Flags().StringVar(&role, "to", "steward", "recipient role (steward or owner)")
	read := &cobra.Command{Use: "read CONTACT", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		address, err := resolve(args[0])
		if err != nil {
			return err
		}
		out := []string{"chat", "read", "--since=" + since}
		if readJSON {
			out = append(out, "--json")
		}
		return exec(cmd, append(out, "--", address)...)
	}}
	read.Flags().StringVar(&since, "since", "", "read messages after this message ID")
	read.Flags().BoolVar(&readJSON, "json", false, "emit JSON")
	list := &cobra.Command{Use: "list", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if listJSON {
			return exec(cmd, "chat", "list", "--json")
		}
		return exec(cmd, "chat", "list")
	}}
	list.Flags().BoolVar(&listJSON, "json", false, "emit JSON")
	root.AddCommand(send, read, list)
	return root
}
