package weave

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/spf13/cobra"
)

// NewOutpostChatCmd adds circle conversations to the existing local chat CLI.
func NewOutpostChatCmd() *cobra.Command {
	cmd := chat.NewChatCmd()
	for _, sub := range cmd.Commands() {
		if sub.Name() != "send" {
			continue
		}
		localSend := sub.RunE
		sub.RunE = func(cmd *cobra.Command, args []string) error {
			rec, err := bus.ResolveRecipient(args[0])
			if err == nil && rec.Contact != nil {
				ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
				defer cancel()
				id, err := meet.SendContactChat(ctx, *rec.Contact, strings.Join(args[1:], " "))
				if err != nil {
					return err
				}
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s · sent · %s\n", rec.Label, id)
				return err
			}
			return localSend(cmd, args)
		}
		break
	}
	cmd.AddCommand(
		&cobra.Command{
			Use: "read [NAME]", Short: "Pull and read messages in contact chats", Args: cobra.MaximumNArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				var peer string
				if len(args) != 0 {
					rec, err := bus.ResolveRecipient(args[0])
					if err != nil {
						return err
					}
					if rec.Contact == nil {
						return fmt.Errorf("chat: [recipient-not-in-circle] %q resolves to a local seat; choose a contact with bashy contacts list", args[0])
					}
					peer = rec.Contact.ID
				}
				reader, err := bus.BoardIdentity("")
				if err != nil {
					return err
				}
				cwd, err := os.Getwd()
				if err != nil {
					return fmt.Errorf("chat: [inbox-intake-failed] %w; change to an accessible directory and run bashy chat read again", err)
				}
				ctx, cancel := context.WithTimeout(cmd.Context(), 20*time.Second)
				defer cancel()
				_, intakeErr := DeliverRemoteMail(ctx, cwd, reader)
				if err := renderContactChats(cmd, peer, true); err != nil {
					return err
				}
				return intakeErr
			},
		},
		&cobra.Command{
			Use: "list", Short: "List local contact chat rooms", Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				return renderContactChats(cmd, "", false)
			},
		},
	)
	return cmd
}

func renderContactChats(cmd *cobra.Command, peer string, read bool) error {
	rooms, err := meet.ContactChats(peer, read)
	if err != nil {
		return fmt.Errorf("chat: [room-read-failed] %w; check bashy meet list and bashy contacts sync", err)
	}
	out := cmd.OutOrStdout()
	for _, room := range rooms {
		if _, err := fmt.Fprintf(out, "%s\t%s\t%s\n", room.ID, room.Contact, room.Circle); err != nil {
			return err
		}
		for _, event := range room.Events {
			if _, err := fmt.Fprintf(out, "%s\t%s\t%s\n", event.TS.Format(time.RFC3339), event.Speaker, event.Text); err != nil {
				return err
			}
		}
	}
	return nil
}
