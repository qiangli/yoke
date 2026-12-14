package standing

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/qiangli/yoke/pkg/feed"
	"github.com/qiangli/yoke/pkg/ladder"
	"github.com/spf13/cobra"
)

// The reviewer selects a completed story, never an arbitrary rating. The
// ledger records the worker binding at delivery, even if the seat changed.
func reviewedWork(events []ladder.Event, sprint int, story string) (Work, error) {
	removed := map[string]bool{}
	for _, e := range events {
		if e.Kind == ladder.EventKindCorrection && e.Supersedes != "" {
			removed[e.Supersedes] = true
		}
	}
	var w Work
	for _, e := range events {
		if e.Kind != ladder.EventKindDelivery || e.Sprint != sprint || e.Story != story || removed[e.ID] || e.Outcome == 0 {
			continue
		}
		// Zero also denotes a failed, reopened delivery. It cannot attest completion.
		vendor, model, ok := strings.Cut(e.Agent, ":")
		if !ok || !validField(vendor) || !validField(model) || !validField(e.Reviewer) || e.At.IsZero() || !ladder.ValidPoints(e.Points) || (e.Outcome != 1 && e.Outcome != 0.5) {
			return Work{}, errors.New("standing: incomplete delivery evidence; check the sprint review ledger and tool:model binding")
		}
		if w.ID != "" {
			return Work{}, errors.New("standing: ambiguous delivery; correct superseded events in the ladder ledger")
		}
		w = Work{ID: fmt.Sprintf("sprint:%d:story:%s", sprint, story), Source: "review", Score: e.Outcome, Vendor: vendor, Model: model}
	}
	if w.ID == "" {
		return Work{}, errors.New("standing: no completed delivery; select a rated, accepted sprint and full story ID")
	}
	return w, nil
}

func ReviewCommand() *cobra.Command {
	var owner, seat, peer, artifact string
	var sprint int
	cmd := &cobra.Command{Use: "review STORY", Short: "Sign a rated sprint delivery from the reviewer's local ledger", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if sprint <= 0 || !validField(args[0]) {
				return errors.New("standing: specify a positive --sprint and full story ID")
			}
			events, err := ladder.ReadEvents(ladder.DefaultStorePath())
			if err != nil {
				return fmt.Errorf("standing: read the reviewer's delivery ledger: %w", err)
			}
			w, err := reviewedWork(events, sprint, args[0])
			if err != nil {
				return err
			}
			w.Owner, w.Seat, w.Peer, w.Artifact = owner, seat, peer, artifact
			r := Record{Work: w}
			if err := r.Validate(); err != nil {
				return err
			}
			key, err := feed.LoadOrCreateKey(feed.KeyDir())
			if err != nil {
				return err
			}
			if err := r.Sign(peer, key); err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(r)
		}}
	cmd.Flags().IntVar(&sprint, "sprint", 0, "sprint containing the reviewed story")
	cmd.Flags().StringVar(&owner, "owner", "", "worker owner ID")
	cmd.Flags().StringVar(&seat, "seat", "", "worker seat on the card")
	cmd.Flags().StringVar(&peer, "reviewer", "", "reviewing owner ID")
	cmd.Flags().StringVar(&artifact, "artifact", "", "reviewed artifact reference, e.g. a commit or pull request")
	for _, name := range []string{"sprint", "owner", "seat", "reviewer", "artifact"} {
		_ = cmd.MarkFlagRequired(name)
	}
	return cmd
}
