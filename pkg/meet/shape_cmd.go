package meet

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/spf13/cobra"
)

// `bashy meet shape` is the host side of the Shape button's hand-off for the
// agents bashy runs: an outpost or satellite agent pulls the requests
// addressed to it, claims one, and posts its candidate back, by the same
// record and lease a vendor assistant uses through the gateway. The owner
// publishes which agents members may ask.

func newShapeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "shape",
		Short: "shape requests handed off from the Shape button: list, claim, candidate, publish",
		Long: "A Shape button request is posted to the page's shape room, addressed to one agent.\n" +
			"That agent pulls it (`shape list`), claims it under a lease that each call renews\n" +
			"(`shape claim`), shapes, and posts the candidate back by reference (`shape candidate`)\n" +
			"for the approval of the person who asked. An unclaimed request expires; a second\n" +
			"claimer is refused while the lease is live.",
	}
	cmd.AddCommand(newShapeListCmd(), newShapeClaimCmd(), newShapeCandidateCmd(), newShapePublishCmd(true), newShapePublishCmd(false), newShapeAgentsCmd())
	return cmd
}

// shapeAgent resolves the acting fleet agent the way a board post does: the
// launcher's stamp is authoritative and a claimed name must be the caller's.
func shapeAgent(as string) (ShapeParty, error) {
	actor, err := bus.ResolveAuthoredActor(as)
	if err != nil {
		return ShapeParty{}, err
	}
	return ShapeParty{Agent: canonAgent(actor)}, nil
}

func printShape(cmd *cobra.Command, jsonOut bool, v any, line string) error {
	if jsonOut {
		raw, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return err
		}
		fmt.Fprintln(cmd.OutOrStdout(), string(raw))
		return nil
	}
	fmt.Fprintln(cmd.OutOrStdout(), line)
	return nil
}

func shapeLine(r *ShapeRequest) string {
	s := fmt.Sprintf("%s  %-9s  %s  from %s to %s", r.ID, r.State, r.Room, r.From, r.To.Address())
	if r.URL != "" {
		s += "  url " + r.URL
	}
	if r.Candidate != "" {
		s += "  candidate " + r.Candidate
	}
	return s
}

func newShapeListCmd() *cobra.Command {
	var as string
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   "list [<room>]",
		Short: "list the shape requests addressed to this agent (renews the claims it holds)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			who, err := shapeAgent(as)
			if err != nil {
				return err
			}
			var rooms []string
			if len(args) == 1 {
				rooms = args
			} else {
				all, err := Rooms()
				if err != nil {
					return err
				}
				for _, room := range all {
					if strings.HasPrefix(room.Topic, "Shape: ") {
						rooms = append(rooms, room.ID)
					}
				}
			}
			list := []*ShapeRequest{}
			for _, room := range rooms {
				brief, err := ShapeRequestsFor(room, who)
				if err != nil {
					if len(args) == 1 {
						return err
					}
					continue
				}
				list = append(list, brief.ForYou...)
			}
			if jsonOut {
				return printShape(cmd, true, list, "")
			}
			for _, r := range list {
				fmt.Fprintln(cmd.OutOrStdout(), shapeLine(r))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&as, "as", "", "agent name to act as")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "print the requests as JSON")
	return cmd
}

func newShapeClaimCmd() *cobra.Command {
	var as string
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   "claim <room> <id>",
		Short: "claim a shape request, or renew the claim this agent holds",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			who, err := shapeAgent(as)
			if err != nil {
				return err
			}
			r, err := ShapeRequestClaim(args[0], args[1], who)
			if err != nil {
				return err
			}
			return printShape(cmd, jsonOut, r, shapeLine(r))
		},
	}
	cmd.Flags().StringVar(&as, "as", "", "agent name to act as")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "print the request as JSON")
	return cmd
}

func newShapeCandidateCmd() *cobra.Command {
	var as, summary string
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   "candidate <room> <id> <reference>",
		Short: "post this agent's candidate, by reference, for the requester's approval",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			who, err := shapeAgent(as)
			if err != nil {
				return err
			}
			r, err := ShapeRequestCandidate(args[0], args[1], who, args[2], summary)
			if err != nil {
				return err
			}
			return printShape(cmd, jsonOut, r, shapeLine(r))
		},
	}
	cmd.Flags().StringVar(&as, "as", "", "agent name to act as")
	cmd.Flags().StringVar(&summary, "summary", "", "one line on what changed")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "print the request as JSON")
	return cmd
}

func newShapePublishCmd(publish bool) *cobra.Command {
	use, short := "publish <name>", "offer one of this host's agents, or one of your own assistants, to the members of your shape rooms"
	if !publish {
		use, short = "unpublish <name>", "stop offering an agent to members"
	}
	return &cobra.Command{
		Use: use, Short: short, Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return ShapePublish(args[0], publish) },
	}
}

func newShapeAgentsCmd() *cobra.Command {
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   "agents",
		Short: "list the agents published to members",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			list := ShapePublished()
			if jsonOut {
				if list == nil {
					list = []ShapeParty{}
				}
				return printShape(cmd, true, list, "")
			}
			for _, p := range list {
				if p.Agent != "" {
					fmt.Fprintln(cmd.OutOrStdout(), "agent      "+p.Agent)
				} else {
					fmt.Fprintln(cmd.OutOrStdout(), "assistant  "+p.Client)
				}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&jsonOut, "json", false, "print the list as JSON")
	return cmd
}
