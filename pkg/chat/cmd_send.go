package chat

import (
	"fmt"
	"strings"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/spf13/cobra"
)

func newChatSendCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "send NAME TEXT",
		Short: "Send a message to a named recipient",
		Args:  cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(args[0]), "@")) == "" {
				_, err := bus.ResolveRecipient(args[0])
				return err
			}
			from, err := bus.BoardIdentity("")
			if err != nil {
				return err
			}
			result, err := bus.Send(bus.SendRequest{
				From: from, To: args[0], Body: strings.Join(args[1:], " "),
			})
			if err != nil {
				return err
			}
			for _, delivery := range result.Deliveries {
				fmt.Fprintf(cmd.OutOrStdout(), "%s · %s\n", delivery.To, delivery.State)
				if delivery.Warning != "" {
					fmt.Fprintln(cmd.ErrOrStderr(), delivery.Warning)
				}
			}
			return nil
		},
	}
}

// newChatRecipientCmd lets a repair script check the same identity used to send.
func newChatRecipientCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "recipient NAME",
		Short: "Check a recipient before sending a message",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			r, err := bus.ResolveRecipient(args[0])
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s", r.Kind, r.Addr)
			if r.Contact != nil {
				fmt.Fprintf(cmd.OutOrStdout(), "\t%s", r.Contact.Seat)
			}
			fmt.Fprintln(cmd.OutOrStdout())
			return nil
		},
	}
}
