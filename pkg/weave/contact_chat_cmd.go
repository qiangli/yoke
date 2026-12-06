package weave

import (
	"context"
	"errors"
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
			if bus.LegacyName(err) || err == nil && bus.IsRemoteAddress(args[0]) {
				route, remoteErr := bus.ResolveRemote(args[0])
				if remoteErr == nil && route.Owned {
					ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
					defer cancel()
					speaker, err := bus.ChatIdentity()
					if err != nil {
						return err
					}
					id, err := meet.SendOutpostChat(ctx, speaker, route, strings.Join(args[1:], " "))
					if err != nil {
						return err
					}
					_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s · sent · %s\n", route.Participant, id)
					return err
				}
				if err != nil && remoteErr != nil && strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(args[0]), "@")) != "" {
					if _, local := bus.LocalSeatAddress(args[0]); !local {
						return errors.Join(err, remoteErr)
					}
				}
			}
			return localSend(cmd, args)
		}
		break
	}
	cmd.AddCommand(
		&cobra.Command{
			Use: "read [NAME]", Short: "Pull and read messages in contact and outpost chats", Args: cobra.MaximumNArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				var peer, outpost string
				if len(args) != 0 {
					rec, err := bus.ResolveRecipient(args[0])
					switch {
					case err == nil && rec.Contact != nil:
						peer = rec.Contact.ID
					case bus.LegacyName(err) || err == nil && bus.IsRemoteAddress(args[0]):
						route, remoteErr := bus.ResolveRemote(args[0])
						if remoteErr != nil {
							return errors.Join(err, remoteErr)
						}
						if !route.Owned {
							return fmt.Errorf("chat: %q is a relay seat; read relay messages with bashy inbox", args[0])
						}
						outpost = route.Participant
					case err != nil:
						return err
					default:
						return fmt.Errorf("chat: [recipient-not-in-circle] %q resolves to a local seat; choose a contact with bashy contacts list", args[0])
					}
				}
				reader, err := bus.ChatIdentity()
				if err != nil {
					return err
				}
				cwd, err := os.Getwd()
				if err != nil {
					return fmt.Errorf("chat: [inbox-intake-failed] %w; change to an accessible directory and run bashy chat read again", err)
				}
				ctx, cancel := context.WithTimeout(cmd.Context(), 20*time.Second)
				defer cancel()
				report, intakeErr := DeliverRemoteMail(ctx, cwd, reader)
				for _, held := range report.Held {
					if _, err := fmt.Fprintln(cmd.ErrOrStderr(), held); err != nil {
						return errors.Join(intakeErr, err)
					}
				}
				if err := renderChats(cmd, peer, outpost, true); err != nil {
					return errors.Join(intakeErr, err)
				}
				return intakeErr
			},
		},
		&cobra.Command{
			Use: "list", Short: "List local chat rooms", Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				return renderChats(cmd, "", "", false)
			},
		},
	)
	return cmd
}

func renderChats(cmd *cobra.Command, peer, outpost string, read bool) error {
	var rooms []meet.ContactChatRoom
	if outpost == "" {
		contactRooms, err := meet.ContactChats(peer, read)
		if err != nil {
			return fmt.Errorf("chat: [room-read-failed] %w; check bashy meet list and bashy contacts sync", err)
		}
		rooms = contactRooms
	}
	if peer == "" {
		outpostRooms, err := meet.OutpostChats(outpost, read)
		if err != nil {
			return fmt.Errorf("chat: [room-read-failed] %w; check bashy meet list and bashy profile storage verify owner", err)
		}
		rooms = append(rooms, outpostRooms...)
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
