package weave

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/qiangli/yoke/pkg/feed"
	"github.com/qiangli/yoke/pkg/ladder"
	"github.com/qiangli/yoke/pkg/standing"
	"github.com/spf13/cobra"
)

type circleTicket struct {
	Host, Member, Circle string
	Job                  circleMessage
}

func readTicket(dir, key string) (circleTicket, error) {
	var t circleTicket
	raw, err := os.ReadFile(circlePath(dir, "lease", key))
	if err != nil {
		return t, err
	}
	err = json.Unmarshal(raw, &t)
	return t, err
}
func (t circleTicket) matches(w standing.Work) bool {
	j := t.Job
	return w.Source == "review" && w.Owner == t.Host && w.Peer == t.Member && w.Seat == j.Seat && w.Vendor == j.Offer.Tool && w.Model == j.Offer.Model && w.Artifact == j.Branch && w.ID == fmt.Sprintf("sprint:%d:story:%s", j.Sprint, j.Story)
}
func circleReview(t circleTicket, events []ladder.Event, key ed25519.PrivateKey) (standing.Record, error) {
	w, err := standing.ReviewedWork(events, int(t.Job.Sprint), t.Job.Story)
	if err != nil {
		return standing.Record{}, err
	}
	w.Owner, w.Peer, w.Seat, w.Artifact = t.Host, t.Member, t.Job.Seat, t.Job.Branch
	if !t.matches(w) {
		return standing.Record{}, errors.New("review binding differs from leased worker")
	}
	r := standing.Record{Work: w}
	err = r.Sign(t.Member, key)
	return r, err
}

func (h circleHost) release(ctx context.Context, l circleLink, q circleMessage) (circleMessage, error) {
	var m circleMessage
	t, err := readTicket(h.dir, q.Lease)
	if err != nil || t.Host != l.Self || t.Member != l.Peer || t.Circle != l.Circle || t.Job.Lease != q.Lease {
		return m, errors.New("not this member's lease")
	}
	if q.Record != nil {
		if !t.matches(q.Record.Work) || len(q.Record.Signatures) != 1 {
			return m, errors.New("review does not match lease")
		}
		key, err := feed.LoadOrCreateKey(feed.KeyDir())
		if err != nil {
			return m, err
		}
		if err = q.Record.Sign(l.Self, key); err != nil {
			return m, err
		}
		if err = saveCircle(h.dir, "standing", q.Lease, q.Record); err != nil {
			return m, err
		}
		m.Record = q.Record
	}
	p, err := h.open(ctx)
	if err != nil {
		return m, err
	}
	return m, p.Release(ctx, q.Lease)
}
func finishCircle(cmd *cobra.Command, ref string, review bool) error {
	pool, err := openSprintPool(cmd)
	if err != nil {
		return err
	}
	t, err := readTicket(pool.Dir, ref)
	if err != nil {
		return err
	}
	links, err := circleLinks(pool.Dir)
	if err != nil {
		return err
	}
	for _, l := range links {
		if l.Circle != t.Circle || l.Self != t.Member || l.Peer != t.Host {
			continue
		}
		relay, err := relayFor(l, false)
		if err != nil {
			return err
		}
		q := circleMessage{Op: "release", Lease: t.Job.Lease}
		if review {
			events, err := ladder.ReadEvents(ladder.DefaultStorePath())
			if err != nil {
				return err
			}
			key, err := feed.LoadOrCreateKey(feed.KeyDir())
			if err != nil {
				return err
			}
			record, err := circleReview(t, events, key)
			if err != nil {
				return err
			}
			q.Record = &record
		}
		result, err := relay.call(cmd.Context(), q)
		if err != nil {
			return err
		}
		if review {
			r := result.Record
			if r == nil || r.Verify() != nil || r.Work != q.Record.Work || r.Signatures[0] != q.Record.Signatures[0] {
				return errors.New("invalid standing countersignature")
			}
			return saveCircle(pool.Dir, "standing", t.Job.Lease, r)
		}
		return nil
	}
	return errors.New("missing circle pairing for release")
}
func circleAcceptance(cmd *cobra.Command, ref, story, held, evidence string, skip bool) (string, error) {
	if !strings.HasPrefix(ref, "circle:") {
		return "", nil
	}
	p, err := openSprintPool(cmd)
	if err != nil {
		return "", err
	}
	t, err := readTicket(p.Dir, ref)
	if err != nil {
		return "", err
	}
	if story != t.Job.Story {
		return "", nil
	}
	if held != t.Job.Seat+"@"+t.Host {
		return "", errors.New("story is no longer held by the remote worker")
	}
	points, _ := cmd.Flags().GetInt("points")
	if skip || !ladder.ValidPoints(ladder.Points(points)) || !strings.Contains(evidence, t.Job.Branch) {
		return "", fmt.Errorf("remote review needs --points and -m evidence naming reviewed branch %s", t.Job.Branch)
	}
	binding := t.Job.Offer.Tool + ":" + t.Job.Offer.Model
	if a, _ := cmd.Flags().GetString("agent"); a != "" && a != binding {
		return "", errors.New("wrong remote worker binding")
	}
	return binding, cmd.Flags().Set("agent", binding)
}
