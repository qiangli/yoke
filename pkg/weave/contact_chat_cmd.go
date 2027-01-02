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
	"github.com/qiangli/yoke/pkg/fleet"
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
			// A directory mention is @profile.seat. Check the sender before
			// resolving the profile, consulting contacts or trying a relay.
			// Local chat and seat@outpost addresses keep their own routing.
			if memberMention(args[0]) {
				if _, token, _ := fleet.ResolveSocialAccount("", ""); token == "" {
					return errors.New("chat: contacting a member requires an account. Sign up at https://ai.dhnt.io/ then run bashy login to pair this device")
				}
			}
			rec, account, err := chatRecipient(cmd.Context(), args[0])
			var refusal *bus.RecipientError
			if errors.As(err, &refusal) && refusal.Reason == bus.ReasonNamelessContact {
				return err
			}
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
			if account.Owned || bus.LegacyName(err) || err == nil && bus.IsRemoteAddress(args[0]) {
				route := account
				var remoteErr error
				if !route.Owned {
					route, remoteErr = bus.ResolveRemote(args[0])
				}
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
					label := route.Participant
					if route.Label != "" {
						label = route.Label
					}
					_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s · sent · %s\n", label, id)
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
				var local *bus.Recipient
				var accountRoom bool
				if len(args) != 0 {
					rec, account, err := chatRecipient(cmd.Context(), args[0])
					switch {
					case err == nil && rec.Contact != nil:
						peer = rec.Contact.ID
					case account.Owned || bus.LegacyName(err) || err == nil && bus.IsRemoteAddress(args[0]):
						route := account
						var remoteErr error
						if !route.Owned {
							route, remoteErr = bus.ResolveRemote(args[0])
						}
						if remoteErr != nil {
							return errors.Join(err, remoteErr)
						}
						if !route.Owned {
							return fmt.Errorf("chat: %q is a relay seat; read relay messages with bashy inbox", args[0])
						}
						outpost = route.Participant
						accountRoom = account.Owned
					case err == nil:
						// A local seat: its mail is the local board thread
						// between the reader and this seat (see renderLocalChat).
						r := rec
						local = &r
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
				var report DeliveryReport
				var intakeErr error
				if accountRoom {
					intake, err := meet.DeliverSharedStorage(ctx)
					report.Held, report.Stale, intakeErr = intake.Held, intake.Stale, err
				} else {
					report, intakeErr = deliverRemoteMail(ctx, cwd, reader, false)
				}
				for _, held := range report.Held {
					if _, err := fmt.Fprintln(cmd.ErrOrStderr(), held); err != nil {
						return errors.Join(intakeErr, err)
					}
				}
				// bashy adds --json to this command; its caller reads the
				// store notice from stderr.
				if f := cmd.Flags().Lookup("json"); f != nil && f.Value.String() == "true" && report.Stale != nil {
					if _, err := fmt.Fprintln(cmd.ErrOrStderr(), report.Stale.Line()); err != nil {
						return errors.Join(intakeErr, err)
					}
				}
				if local != nil {
					if err := renderLocalChat(cmd, reader, *local, args[0]); err != nil {
						return errors.Join(intakeErr, err)
					}
					return intakeErr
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

func memberMention(target string) bool {
	address, ok := strings.CutPrefix(strings.TrimSpace(target), "@")
	if !ok || strings.ContainsAny(address, "@/ \t\n\r") {
		return false
	}
	dot := strings.LastIndexByte(address, '.')
	return dot > 0 && dot < len(address)-1
}

func chatRecipient(ctx context.Context, target string) (bus.Recipient, bus.RemoteRoute, error) {
	route, err := bus.AccountSeatRoute(ctx, target)
	if route.Owned || err != nil {
		return bus.Recipient{}, route, err
	}
	rec, err := bus.ResolveRecipient(target)
	return rec, route, err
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
	if len(rooms) == 0 {
		return nil
	}
	profile, err := bus.PairedSeatProfile(cmd.Context())
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	for _, room := range rooms {
		names := strings.Split(room.Contact, ", ")
		for i, seat := range names {
			names[i] = bus.DisplayAccountSeat(seat, profile)
		}
		if _, err := fmt.Fprintf(out, "%s\t%s\t%s\n", room.ID, strings.Join(names, ", "), room.Circle); err != nil {
			return err
		}
		for _, event := range room.Events {
			if _, err := fmt.Fprintf(out, "%s\t%s\t%s\n", event.TS.Format(time.RFC3339), bus.DisplayAccountSeat(event.Speaker, profile), event.Text); err != nil {
				return err
			}
		}
	}
	return nil
}

// identityAliases is the set of spellings one board participant answers to:
// its stored address, display label, instance UUID and seat labels.
type identityAliases struct {
	names map[string]bool
	ids   map[string]bool
}

func newIdentityAliases(values ...string) identityAliases {
	a := identityAliases{names: map[string]bool{}, ids: map[string]bool{}}
	for _, v := range values {
		a.add(v)
	}
	return a
}

func (a *identityAliases) add(v string) {
	v = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(v), "@"))
	if v == "" {
		return
	}
	a.names[strings.ToLower(v)] = true
	if id, ok := bus.ExplicitInstanceID(v); ok {
		a.ids[strings.ToLower(id)] = true
		a.names[strings.ToLower("instance/"+id)] = true
	}
	if name, host, ok := bus.SplitSeatAddress(v); ok && host != "" {
		a.add(name)
	}
}

func (a *identityAliases) addParty(p *bus.Party) {
	if p == nil {
		return
	}
	a.add(p.UUID)
	a.add(p.Label)
	a.add(p.Family)
}

func (a *identityAliases) addInstance(id string) {
	if id == "" {
		return
	}
	if inst, err := bus.InstanceStoreFn().Get(id); err == nil {
		a.add(inst.MailAddress())
		a.add(inst.Label)
		a.add(inst.Handle)
	}
}

func (a identityAliases) matches(values ...string) bool {
	for _, v := range values {
		v = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(v), "@"))
		if v == "" {
			continue
		}
		if a.names[strings.ToLower(v)] {
			return true
		}
		if id, ok := bus.ExplicitInstanceID(v); ok && a.ids[strings.ToLower(id)] {
			return true
		}
		if name, _, ok := bus.SplitSeatAddress(v); ok && a.names[strings.ToLower(name)] {
			// A qualified seat spelling matches its bare seat name only when
			// that name is already an alias; the host part is not trusted here.
			if _, local := bus.LocalSeatAddress(v); local {
				return true
			}
		}
	}
	return false
}

// renderLocalChat presents the local mail (bus board) thread between reader
// and a local seat, read-only and once per message. It mirrors the send path:
// bashy chat send to a local seat posts to the board via bus.Send, so the
// conversation lives there, not in a contact/outpost room.
func renderLocalChat(cmd *cobra.Command, reader string, rec bus.Recipient, typed string) error {
	posts, err := bus.Posts()
	if err != nil {
		return fmt.Errorf("chat: [local-mail-read-failed] could not read the local mail board (%w); check it with bashy mb", err)
	}
	me := newIdentityAliases(reader)
	if id, ok := bus.ExplicitInstanceID(reader); ok {
		me.addInstance(id)
	}
	for _, seat := range bus.SenderSeats(reader) {
		me.add(seat)
	}
	peer := newIdentityAliases(typed, rec.Addr, rec.Label, rec.RoleHolder, rec.RoleHolderInstance)
	peer.addParty(rec.Party)
	if rec.Party != nil {
		peer.addInstance(rec.Party.UUID)
	}
	if id, ok := bus.ExplicitInstanceID(rec.Addr); ok {
		peer.addInstance(id)
	}
	for _, seat := range bus.SenderSeats(rec.Addr) {
		peer.add(seat)
	}
	if name, ok := bus.LocalSeatAddress(typed); ok {
		peer.add(name)
	}

	profile, err := bus.PairedSeatProfile(cmd.Context())
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	label := rec.Label
	if label == "" {
		label = typed
	}
	if _, err := fmt.Fprintf(out, "%s\t%s\t%s\n", "local", bus.DisplayAccountSeat(label, profile), "local"); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, p := range posts {
		key := p.ID
		if key == "" {
			key = fmt.Sprintf("seq:%d", p.Seq)
		}
		if seen[key] {
			continue
		}
		fromPeer := peer.matches(p.From) || (p.FromParty != nil && peer.matches(p.FromParty.UUID, p.FromParty.Label))
		fromMe := me.matches(p.From) || (p.FromParty != nil && me.matches(p.FromParty.UUID, p.FromParty.Label))
		toPeer := peer.matches(p.To, p.Seat) || (p.ToParty != nil && peer.matches(p.ToParty.UUID, p.ToParty.Label))
		toMe := me.matches(p.To, p.Seat) || (p.ToParty != nil && me.matches(p.ToParty.UUID, p.ToParty.Label))
		if !(fromMe && toPeer || fromPeer && toMe) {
			continue
		}
		seen[key] = true
		if _, err := fmt.Fprintf(out, "%s\t%s\t%s\n", p.At, bus.DisplayAccountSeat(p.From, profile), p.Body); err != nil {
			return err
		}
	}
	return nil
}
