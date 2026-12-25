// Package contacts implements a local contact book backed by selected profile cards.
package contacts

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/qiangli/yoke/pkg/boundary"
	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/social"
	"github.com/spf13/cobra"
)

func connection(master, token string) (book.Cache, *boundary.Client, *social.Client, error) {
	base, credential, _ := fleet.ResolveSocialAccount(master, token)
	store, err := book.NewCache(base, credential)
	public := &social.Client{BaseURL: base}
	if credential == "" {
		return store, nil, public, err
	}
	return store, &boundary.Client{BaseURL: base, Token: credential, HTTP: social.AccountHTTPClient()}, public, err
}

// NewContactsCmd constructs the contacts verb tree.
func NewContactsCmd() *cobra.Command {
	var master, token, format string
	var asJSON, addToHerald bool
	root := &cobra.Command{Use: "contacts", Short: "Keep a local contact book from shared profile cards", SilenceUsage: true, SilenceErrors: true}
	root.CompletionOptions.DisableDefaultCmd = true
	root.PersistentFlags().StringVar(&master, "master", "", "profile API base URL")
	root.PersistentFlags().StringVar(&token, "token", "", "owner credential")
	root.PersistentFlags().BoolVar(&asJSON, "json", false, "machine-readable output")

	root.AddCommand(&cobra.Command{
		Use: "list", Short: "List cached contacts", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cached, err := book.Load(master, token)
			if err != nil {
				return err
			}
			return printList(cmd, cached, asJSON)
		},
	}, &cobra.Command{
		Use: "show NAME", Short: "Show a contact by name or profile ID", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			view, err := find(master, token, args[0])
			if err != nil {
				return err
			}
			return printView(cmd, view, asJSON)
		},
	}, &cobra.Command{
		Use: "sync", Short: "Refresh cards from active memberships and public follows", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			store, member, public, err := connection(master, token)
			if err != nil {
				return err
			}
			cached, err := store.Update(func(book *book.Book) error {
				return refresh(cmd.Context(), book, member, public)
			})
			if err != nil {
				return err
			}
			return printList(cmd, cached, asJSON)
		},
	}, &cobra.Command{
		Use: "add ID|URL", Short: "Follow a public profile", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := profileID(args[0])
			if err != nil {
				return err
			}
			store, _, public, err := connection(master, token)
			if err != nil {
				return err
			}
			var view social.View
			_, err = store.Update(func(book *book.Book) error {
				selected, err := getProfile(cmd.Context(), public, id)
				if social.IsNotFound(err) {
					return errors.New("contacts: profile not visible")
				}
				if err != nil {
					return err
				}
				view = selected
				book.Following[id] = true
				if _, ok := book.Cards[id]; !ok {
					book.Cards[id] = view
				}
				return nil
			})
			if err != nil {
				return err
			}
			return printView(cmd, view, asJSON)
		},
	})

	export := &cobra.Command{
		Use: "export", Short: "Export cached contacts as vCard or JSON", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if asJSON {
				format = "json"
			}
			if format != "vcard" && format != "json" {
				return fmt.Errorf("contacts: unknown export format %q (vcard or json)", format)
			}
			cached, err := book.Load(master, token)
			if err != nil {
				return err
			}
			if format == "json" {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(cached.Views())
			}
			for _, view := range cached.Views() {
				if _, err := fmt.Fprint(cmd.OutOrStdout(), social.RenderVCard(view)); err != nil {
					return err
				}
			}
			return nil
		},
	}
	export.Flags().StringVar(&format, "format", "vcard", "export format (vcard or json)")

	reach := &cobra.Command{
		Use: "reach NAME", Short: "Show the best published route to a contact", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			route, err := Reach(cmd.Context(), master, token, args[0], addToHerald, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(route)
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), route)
			return err
		},
	}
	reach.Flags().BoolVar(&addToHerald, "herald", false, "add the first published A2A route to herald")
	root.AddCommand(export, reach, scopeCommand(&asJSON), logCommand(&asJSON))
	return root
}

func printView(cmd *cobra.Command, view social.View, asJSON bool) error {
	if asJSON {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(view)
	}
	_, err := fmt.Fprint(cmd.OutOrStdout(), social.RenderMarkdown(view))
	return err
}

func printList(cmd *cobra.Command, cached book.Book, asJSON bool) error {
	if asJSON {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(cached.Views())
	}
	nameless := 0
	for _, view := range cached.Views() {
		name := strings.Join(strings.Fields(view.Card.DisplayName), " ")
		if name == "" {
			name = book.NamelessContact
			nameless++
		}
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\n", view.ID, name); err != nil {
			return err
		}
	}
	if nameless > 0 {
		_, err := fmt.Fprintf(cmd.OutOrStdout(), "Nameless cards: %d\n", nameless)
		return err
	}
	return nil
}
