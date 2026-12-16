package social

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/qiangli/bash/syntax"
	"github.com/qiangli/yoke/pkg/fleet"
	profilecard "github.com/qiangli/yoke/pkg/social/card"
	"github.com/spf13/cobra"
)

var errCardHasNoName = errors.New("card has no name")

func missingCardName(audience string) error {
	return fmt.Errorf("profile: %w; run bashy profile card set %s name=NAME", errCardHasNoName, cardAudienceFlag(audience))
}

func cardAudienceFlag(audience string) string {
	if audience == PublicAudience {
		return "--public"
	}
	flag := "--circle "
	if group, ok := strings.CutPrefix(audience, profilecard.GroupAudiencePrefix); ok {
		flag, audience = "--group ", group
	}
	name, err := syntax.Quote(audience, syntax.LangBash)
	if err != nil {
		name = "NAME"
	}
	return flag + name
}

// ResolveConn resolves the account connection shared with contacts and sphere chat.
func ResolveConn(master, token string) (string, string) {
	base, credential, _ := fleet.ResolveSocialAccount(master, token)
	return base, credential
}

func splitList(v string) []string {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ApplyFields applies FIELD=VALUE pairs to a card. Keys: display_name,
// emails, phones, links, bio, tags, embed (comma lists for the plural keys).
func ApplyFields(c *Card, pairs []string) error {
	for _, pair := range pairs {
		k, v, ok := strings.Cut(pair, "=")
		if !ok {
			return fmt.Errorf("profile: expected FIELD=VALUE, got %q", pair)
		}
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "display_name", "name", "nick", "nickname":
			c.DisplayName = v
		case "emails", "email":
			c.Emails = splitList(v)
		case "phones", "phone":
			c.Phones = splitList(v)
		case "links", "link":
			c.Links = splitList(v)
		case "bio":
			c.Bio = v
		case "tags":
			c.Tags = splitList(v)
		case "embed":
			c.Embed = v
		default:
			return fmt.Errorf("profile: unknown field %q; use data fields only (display_name, emails, phones, links, bio, tags, embed)", k)
		}
	}
	return ValidateCard(*c)
}

// NewProfileCmd constructs the `profile` verb tree.
func NewProfileCmd() *cobra.Command {
	var master, token, format string
	var asJSON, dryRun bool
	root := &cobra.Command{Use: "profile", Short: "Your contact card, visibility and write grants", SilenceUsage: true, SilenceErrors: true}
	root.CompletionOptions.DisableDefaultCmd = true
	root.PersistentFlags().StringVar(&master, "master", "", "Cloudbox master URL")
	root.PersistentFlags().StringVar(&token, "token", "", "owner Bearer [REDACTED]")
	root.PersistentFlags().BoolVar(&asJSON, "json", false, "machine-readable output")
	root.PersistentFlags().StringVar(&format, "format", "", "output format: markdown or vcard (show only)")
	root.PersistentFlags().BoolVar(&dryRun, "dry-run", false, "print the request without sending it")

	client := func() (*Client, error) {
		base, credential, paired := fleet.ResolveSocialAccount(master, token)
		if credential == "" {
			return nil, fmt.Errorf("profile: no Cloudbox credential")
		}
		return &Client{BaseURL: base, Token: credential, paired: paired}, nil
	}
	writeClient := func(cmd *cobra.Command) (*Client, error) {
		if !cmd.Flags().Changed("owner-secret") {
			return client()
		}
		if cmd.Flags().Changed("token") {
			return nil, errors.New("profile: --owner-secret and --token were both supplied; use --owner-secret or --token")
		}
		if dryRun {
			return nil, nil
		}
		name, err := cmd.Flags().GetString("owner-secret")
		if err != nil {
			return nil, err
		}
		return ownerProfileClient(cmd.Context(), master, name)
	}
	emitView := func(cmd *cobra.Command, v View) error {
		if v.Card.LinkProofs == nil {
			for _, link := range v.Card.Links {
				v.Card.LinkProofs = append(v.Card.LinkProofs, profilecard.LinkProof{URL: link, State: "self-claimed"})
			}
		}
		switch {
		case asJSON:
			return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"profile": v})
		case format == "vcard":
			_, err := fmt.Fprint(cmd.OutOrStdout(), RenderVCard(v))
			return err
		case format == "markdown" || format == "":
			_, err := fmt.Fprint(cmd.OutOrStdout(), RenderMarkdown(v))
			return err
		default:
			return fmt.Errorf("profile: unknown --format %q (markdown or vcard)", format)
		}
	}
	emitProfile := func(cmd *cobra.Command, p Profile) error {
		if asJSON {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"profile": p})
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%s\t%s\n", p.ID, p.Visibility)
		for _, aud := range SortedAudiences(p.Cards) {
			c := p.Cards[aud]
			fmt.Fprintf(&b, "[%s] %s", aud, c.DisplayName)
			if c.Embed != "" {
				fmt.Fprintf(&b, " embed=%s", c.Embed)
			}
			if len(c.Agents) > 0 {
				names := make([]string, len(c.Agents))
				for i, a := range c.Agents {
					names[i] = a.Name
				}
				fmt.Fprintf(&b, " agents=%s", strings.Join(names, ","))
			}
			b.WriteString("\n")
		}
		_, err := fmt.Fprint(cmd.OutOrStdout(), b.String())
		return err
	}
	mutate := func(cmd *cobra.Command, audience string, edit func(*Profile) error) error {
		c, err := writeClient(cmd)
		if err != nil {
			return err
		}
		if dryRun {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"dry_run": true, "audience": audience})
		}
		updated, err := c.updateSelf(cmd.Context(), edit)
		if err != nil {
			if c.namedOwner && !errors.Is(err, errCardHasNoName) {
				return ownerProfileError("write profile", err)
			}
			return err
		}
		return emitProfile(cmd, updated)
	}
	editCard := func(cmd *cobra.Command, audience string, edit func(*Card) error) error {
		return mutate(cmd, audience, func(p *Profile) error {
			card := p.Cards[audience]
			if err := edit(&card); err != nil {
				return err
			}
			if links := taggedStorageLinks(card); len(links) != 0 && !slices.Equal(links, taggedStorageLinks(p.Cards[audience])) {
				circle, address, err := CircleStorageLink(card)
				if err != nil || circle != audience || circle == OutpostStorageCircle || p.Visibility == VisibilityPrivate {
					return fmt.Errorf("[%s] the card cannot install this storage link; use %s", StorageUnreachable, circleStorageFix(audience))
				}
				if err := separateCircleStorage(p.Cards, audience, address); err != nil {
					return err
				}
			}
			p.Cards[audience] = card
			return nil
		})
	}
	audienceFlags := func(cmd *cobra.Command, group bool) {
		cmd.Flags().String("circle", "", "audience: this circle's card")
		cmd.Flags().Bool("public", false, "audience: the public card")
		flags := []string{"circle", "public"}
		if group {
			cmd.Flags().String("group", "", "audience: this group's card")
			flags = append(flags, "group")
		}
		cmd.MarkFlagsMutuallyExclusive(flags...)
	}
	audience := func(cmd *cobra.Command) (string, error) {
		if cmd.Flags().Changed("group") {
			group, _ := cmd.Flags().GetString("group")
			if !profilecard.ValidGroupName(group) {
				return "", fmt.Errorf("profile: invalid group name %q; use --group with a name of 1–32 lowercase letters, digits or hyphens, excluding public and owner", group)
			}
			return profilecard.GroupAudiencePrefix + group, nil
		}
		if cmd.Flags().Changed("circle") {
			circle, _ := cmd.Flags().GetString("circle")
			if circle == "" || strings.HasPrefix(circle, profilecard.GroupAudiencePrefix) {
				return "", fmt.Errorf("profile: invalid circle name %q; use --circle with a circle name or --group with a group name", circle)
			}
			return circle, nil
		}
		return PublicAudience, nil
	}

	var verifyLinks bool
	runShow := func(cmd *cobra.Command, args []string) error {
		if verifyLinks && (len(args) != 1 || format == "vcard") {
			return fmt.Errorf("profile: link checks need a resolved card; use profile show ID --verify-links --json")
		}
		showURL, _ := cmd.Flags().GetBool("url")
		groupSelected := cmd.Flags().Changed("group")
		selected := cmd.Parent().Name() == "card" || groupSelected || cmd.Flags().Changed("circle") || cmd.Flags().Changed("public")
		if selected && len(args) != 0 {
			return fmt.Errorf("profile: audience flags select an owner card; omit EMAIL|ID")
		}
		if showURL && !groupSelected {
			return fmt.Errorf("profile: --url needs a group; run bashy profile show --group NAME --url")
		}
		aud, err := audience(cmd)
		if err != nil {
			return err
		}
		c, err := client()
		if err != nil {
			return err
		}
		ctx := cmd.Context()
		if ctx == nil {
			ctx = context.Background()
		}
		if len(args) == 0 {
			p, err := c.GetSelf(ctx)
			if err != nil {
				return err
			}
			if showURL {
				group, _ := strings.CutPrefix(aud, profilecard.GroupAudiencePrefix)
				link := "https://niwota.info/teamspace/" + url.PathEscape(p.ID) + "/" + url.PathEscape(group)
				if asJSON {
					return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]string{"url": link})
				}
				_, err := fmt.Fprintln(cmd.OutOrStdout(), link)
				return err
			}
			if selected {
				card, ok := p.Cards[aud]
				if !ok {
					return fmt.Errorf("profile: no card for %q to render; run bashy profile card set %s display_name=NAME", aud, cardAudienceFlag(aud))
				}
				return emitView(cmd, View{ID: p.ID, Audience: aud, Card: card})
			}
			if format == "vcard" || format == "markdown" {
				aud, card, ok := SelectCard(p, "", "", true, false)
				if !ok {
					return fmt.Errorf("profile: no public card to render; create one with 'profile card set --public display_name=...'")
				}
				return emitView(cmd, View{ID: p.ID, Audience: aud, Card: card})
			}
			return emitProfile(cmd, p)
		}
		v, err := c.GetProfile(ctx, args[0])
		if err != nil {
			return err
		}
		if verifyLinks {
			if err := c.VerifyLinks(ctx, &v, nil); err != nil {
				return err
			}
		}
		return emitView(cmd, v)
	}
	show := &cobra.Command{Use: "show [EMAIL|ID] [--circle C|--public|--group NAME] [--url]", Args: cobra.MaximumNArgs(1), RunE: runShow}
	audienceFlags(show, true)
	show.Flags().Bool("url", false, "print the team address for --group")
	show.Flags().BoolVar(&verifyLinks, "verify-links", false, "Recheck hub sign-ins and public GitHub profile README links to https://niwota.info/ID (one link per line)")
	root.AddCommand(show)

	setFields := func(cmd *cobra.Command, aud string, pairs []string) error {
		for _, pair := range pairs {
			k, _, _ := strings.Cut(pair, "=")
			switch strings.ToLower(strings.TrimSpace(k)) {
			case "email", "emails":
				if cmd.Parent().Name() == "card" && strings.EqualFold(strings.TrimSpace(k), "emails") {
					continue
				}
				return errors.New("profile: email identifies your signed-in account and cannot be edited here")
			}
		}
		// An explicit clear is invalid regardless of the currently saved name.
		for _, pair := range slices.Backward(pairs) {
			k, v, ok := strings.Cut(pair, "=")
			key := strings.ToLower(strings.TrimSpace(k))
			if ok && (key == "name" || key == "display_name") {
				if strings.TrimSpace(v) == "" {
					return missingCardName(aud)
				}
				break
			}
		}
		return editCard(cmd, aud, func(card *Card) error {
			if err := ApplyFields(card, pairs); err != nil {
				return err
			}
			if strings.TrimSpace(card.DisplayName) == "" {
				return missingCardName(aud)
			}
			return nil
		})
	}

	set := &cobra.Command{Use: "set FIELD=VALUE...", Short: "set fields on your public card", Args: cobra.MinimumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		return setFields(cmd, PublicAudience, args)
	}}
	addOwnerWriteFlag(set)
	root.AddCommand(set)

	visibility := &cobra.Command{Use: "visibility [LEVEL]", Short: "show or set visibility (private|members|public)", Args: cobra.MaximumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx := cmd.Context()
		namedOwner := cmd.Flags().Changed("owner-secret")
		if namedOwner && len(args) == 0 {
			return errors.New("profile: --owner-secret requires a visibility level")
		}
		var level string
		if len(args) != 0 {
			level = strings.ToLower(args[0])
			if !ValidVisibility(level) {
				return fmt.Errorf("profile: visibility must be private, members or public")
			}
		}
		c, err := writeClient(cmd)
		if err != nil {
			return err
		}
		if len(args) == 0 {
			p, err := c.GetSelf(ctx)
			if err != nil {
				return err
			}
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"visibility": p.Visibility})
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), p.Visibility)
			return err
		}
		if dryRun {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"dry_run": true, "visibility": level})
		}
		p, err := c.UpdateSelf(ctx, ProfileUpdate{Visibility: &level})
		if err != nil {
			if namedOwner {
				return ownerProfileError("write visibility", err)
			}
			return err
		}
		return emitProfile(cmd, p)
	}}
	addOwnerWriteFlag(visibility)
	root.AddCommand(visibility, newProfileGrantCmd(&master, &asJSON, &dryRun))
	root.AddCommand(newProviderCmd(client, &asJSON, &dryRun))

	cardCmd := &cobra.Command{Use: "card", Short: "cards for circles, groups and the public"}
	cardSet := &cobra.Command{Short: "Set name, nickname, contact emails, phones, links, bio, tags or embed (comma-separated lists)", Use: "set [--circle C|--public|--group NAME] FIELD=VALUE...", Args: cobra.MinimumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		aud, err := audience(cmd)
		if err != nil {
			return err
		}
		return setFields(cmd, aud, args)
	}}
	audienceFlags(cardSet, true)
	addOwnerWriteFlag(cardSet)
	cardRemove := &cobra.Command{Use: "remove [--circle C|--public|--group NAME]", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		aud, err := audience(cmd)
		if err != nil {
			return err
		}
		return mutate(cmd, aud, func(p *Profile) error { delete(p.Cards, aud); return nil })
	}}
	audienceFlags(cardRemove, true)
	addOwnerWriteFlag(cardRemove)
	cardShow := &cobra.Command{Use: "show [--circle C|--public|--group NAME]", Args: cobra.NoArgs, RunE: runShow}
	audienceFlags(cardShow, true)
	cardCmd.AddCommand(cardSet, cardRemove, cardShow)

	agentCmd := &cobra.Command{Use: "agent", Short: "agent-reach entries on a card"}
	var a2a, mcp, skills string
	var terms profilecard.Terms
	var sphereChat bool
	agentAdd := &cobra.Command{Use: "add NAME", Short: "Publish request sentences and terms for a role", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		aud, err := audience(cmd)
		if err != nil {
			return err
		}
		entry := AgentEntry{Name: args[0], A2ACardURL: a2a, MCPEndpoint: mcp, SphereChat: sphereChat, Terms: &terms}
		if skills != "" {
			if err := profilecard.DecodeSkills(skills, &entry.Skills); err != nil {
				return err
			}
		}
		if err := entry.ValidateOffer(); err != nil {
			return err
		}
		return editCard(cmd, aud, func(card *Card) error {
			for _, a := range card.Agents {
				if a.Name == args[0] {
					return fmt.Errorf("profile: agent %q already on card %q", args[0], aud)
				}
			}
			card.Agents = append(card.Agents, entry)
			sort.Slice(card.Agents, func(i, j int) bool { return card.Agents[i].Name < card.Agents[j].Name })
			return ValidateCard(*card)
		})
	}}
	audienceFlags(agentAdd, false)
	addOwnerWriteFlag(agentAdd)
	agentAdd.Flags().StringVar(&skills, "skills", "", `request sentences as JSON, e.g. [{"sentence":"bashy inbox","benchmark":"task-id"}] (benchmark optional)`)
	agentAdd.Flags().StringVar(&terms.Autonomous, "autonomous", "", "work allowed without owner approval")
	agentAdd.Flags().StringVar(&terms.Approval, "approval", "", "work requiring owner approval")
	agentAdd.Flags().StringVar(&terms.Response, "response", "", "expected response time")
	agentAdd.Flags().StringVar(&a2a, "a2a", "", "A2A card URL")
	agentAdd.Flags().StringVar(&mcp, "mcp", "", "MCP endpoint")
	agentAdd.Flags().BoolVar(&sphereChat, "sphere-chat", false, "sphere chat is open to this agent")
	agentCmd.AddCommand(agentAdd)
	agentRm := &cobra.Command{Use: "rm NAME", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		aud, err := audience(cmd)
		if err != nil {
			return err
		}
		return editCard(cmd, aud, func(card *Card) error {
			kept := card.Agents[:0]
			found := false
			for _, a := range card.Agents {
				if a.Name == args[0] {
					found = true
					continue
				}
				kept = append(kept, a)
			}
			if !found {
				return fmt.Errorf("profile: agent %q not on card %q", args[0], aud)
			}
			card.Agents = kept
			return nil
		})
	}}
	audienceFlags(agentRm, false)
	addOwnerWriteFlag(agentRm)
	agentCmd.AddCommand(agentRm)
	cardCmd.AddCommand(agentCmd)
	root.AddCommand(cardCmd, newCircleStorageCmd(client, writeClient, &asJSON, &dryRun))

	embed := &cobra.Command{Use: "embed [--circle C|--public|--group NAME] URL", Short: "set the embed link on a card", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		aud, err := audience(cmd)
		if err != nil {
			return err
		}
		if len(args[0]) > MaxURLLen {
			return fmt.Errorf("profile: embed URL too long (max %d)", MaxURLLen)
		}
		return editCard(cmd, aud, func(card *Card) error { card.Embed = args[0]; return nil })
	}}
	audienceFlags(embed, true)
	addOwnerWriteFlag(embed)
	root.AddCommand(embed)
	return root
}

func addOwnerWriteFlag(cmd *cobra.Command) {
	cmd.Flags().String("owner-secret", "", "bashy secret name holding an owner credential for the profile write")
}
