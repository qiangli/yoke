package weave

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/social"
	"github.com/spf13/cobra"
)

type circleHost struct {
	dir     string
	open    poolOpener
	approve func(context.Context, circleLink, circleMessage) error
}

func circleApproval(ctx context.Context, l circleLink, q circleMessage) error {
	terms, _ := json.Marshal(q.Offer.Terms)
	argv := []string{"pool-lease", l.Peer, l.Email, l.Circle, l.Repo, q.Offer.Binding, q.Offer.Tool, q.Offer.Model, fmt.Sprint(q.Sprint), q.Story, string(terms), q.Brief}
	req, err := ask.Raise(ask.ApprovalSpec{Source: ask.SourceGatewayMember, Argv: argv, Effects: []string{"exec", "spend"}, Session: q.ID, Token: ask.GatewayDigest(argv, l.Self, q.ID), Prompt: "Circle worker lease and branch push " + strings.Join(argv[1:], " ")})
	if err != nil {
		return err
	}
	wait, cancel := context.WithTimeout(ctx, gatewayApprovalWait)
	defer cancel()
	d, err := ask.WaitDecision(wait, req.ID)
	if err != nil {
		ask.DenyUnanswered(req.ID, "lease approval unanswered")
		return errors.New("owner approval unanswered")
	}
	if !d.Allowed() {
		return errors.New("owner denied lease approval")
	}
	return nil
}
func (h circleHost) capacity(ctx context.Context, l circleLink) (*agentpool.Pool, []agentpool.Offer, error) {
	links, err := circleLinks(h.dir)
	if err != nil {
		return nil, nil, err
	}
	enabled := false
	for _, v := range links {
		if v == l && v.Share {
			enabled = true
		}
	}
	if !enabled {
		return nil, nil, errors.New("sharing disabled")
	}
	contacts, err := book.Load("", "")
	if err != nil || l.Email == "" || !strings.EqualFold(contacts.Members[l.Peer], l.Email) || !meet.GatewayCircleAdmitted(ctx, l.Email, l.Circle) {
		return nil, nil, errors.New("not an admitted member of this circle or group")
	}
	profile, err := social.CircleStorageProfile(ctx)
	if err != nil || profile.ID != l.Self || profile.Visibility == "private" {
		return nil, nil, errors.New("owner card unavailable")
	}
	pool, err := h.open(ctx)
	if err != nil {
		return nil, nil, err
	}
	offers, err := pool.Offers(true, enabled, profile.Cards[l.Circle])
	if policy, ok := pool.Backend.(interface{ CheckCircleBinding(tool, repo string) error }); ok && err == nil {
		allowed := offers[:0]
		for _, offer := range offers {
			if e := policy.CheckCircleBinding(offer.Tool, l.Repo); e != nil {
				err = e
				continue
			}
			allowed = append(allowed, offer)
		}
		if len(allowed) > 0 {
			err = nil
		}
		offers = allowed
	}
	return pool, offers, err
}
func (h circleHost) apply(ctx context.Context, l circleLink, q circleMessage) (circleMessage, error) {
	var out circleMessage
	if q.Op == "release" {
		return h.release(ctx, l, q)
	}
	check := func() (*agentpool.Pool, error) {
		pool, offers, err := h.capacity(ctx, l)
		if err != nil {
			return nil, err
		}
		if q.Op == "offers" {
			// Return one matching offer so the encrypted reply fits the
			// existing bounded buffer even with many enabled bindings.
			for _, a := range offers {
				if a.Band < q.Band {
					continue
				}
				if len(out.Offers) == 0 || strings.EqualFold(a.Tool, q.Vendor) {
					out.Offers = []agentpool.Offer{a}
				}
			}
			return pool, nil
		}
		for _, a := range offers {
			if a.Binding == q.Offer.Binding {
				if err := ask.CheckCircleLease(l.Circle, l.Peer, a.Binding); err != nil {
					return nil, err
				}
			}
			if a.Binding == q.Offer.Binding && a.Tool == q.Offer.Tool && a.Model == q.Offer.Model && a.Band == q.Offer.Band && a.Terms == q.Offer.Terms {
				return pool, nil
			}
		}
		return nil, errors.New("binding unavailable, quota exhausted or terms changed")
	}
	if _, err := check(); err != nil || q.Op == "offers" {
		return out, err
	}
	if q.Op != "lease" || q.Sprint <= 0 || q.Story == "" || q.Brief == "" || l.Repo == "" {
		return out, errors.New("invalid lease request or missing host repository")
	}
	if err := checkCircleBrief(ctx, l, q); err != nil {
		return out, err
	}
	if err := h.approve(ctx, l, q); err != nil {
		return out, err
	}
	if _, err := check(); err != nil {
		return out, err
	}
	dir, err := os.MkdirTemp(h.dir, "worker-")
	if err != nil {
		return out, err
	}
	started := false
	defer func() {
		if !started {
			_ = os.RemoveAll(dir)
		}
	}()
	branch := fmt.Sprintf("sprint-%d/%s", q.Sprint, strings.ToLower(rand.Text()))
	repo, err := git.PlainCloneContext(ctx, dir, false, &git.CloneOptions{URL: l.Repo})
	if err != nil {
		return out, errors.New("host clone failed")
	}
	wt, err := repo.Worktree()
	if err != nil {
		return out, err
	}
	if err = wt.Checkout(&git.CheckoutOptions{Create: true, Branch: plumbing.NewBranchReferenceName(branch)}); err != nil {
		return out, err
	}
	// Cloning can take time. Re-read the owner policy and quota
	// immediately before reserving the selected binding.
	pool, err := check()
	if err != nil {
		return out, err
	}
	brief := fmt.Sprintf("Sprint %d story %s. Work in this clone. Push branch %s to origin for independent review. Owner terms %+v.\n%s", q.Sprint, q.Story, branch, q.Offer.Terms, q.Brief)
	s, err := pool.Lease(ctx, agentpool.Request{Branch: branch, Brief: brief, Band: q.Offer.Band, Binding: q.Offer.Binding, Workspace: dir, Repo: l.Repo, Role: "worker", Sprint: q.Sprint})
	if err != nil {
		return out, err
	}
	started = true
	out = circleMessage{Lease: s.Lease, Seat: s.ID, Branch: branch, Offer: q.Offer, Sprint: q.Sprint, Story: q.Story}
	t := circleTicket{Host: l.Self, Member: l.Peer, Circle: l.Circle, Job: out}
	if err = saveCircle(h.dir, "lease", s.Lease, t); err != nil {
		return circleMessage{}, errors.Join(err, pool.Release(context.WithoutCancel(ctx), s.Lease))
	}
	return out, nil
}

func circlePath(dir, kind, key string) string {
	return filepath.Join(dir, fmt.Sprintf("%s-%x.json", kind, sha256.Sum256([]byte(key))))
}
func saveCircle(dir, kind, key string, v any) error {
	f, err := os.CreateTemp(dir, ".circle-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = errors.Join(json.NewEncoder(f).Encode(v), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), circlePath(dir, kind, key))
}

// Persist an exclusive claim before approval and cache the reply before
// posting it. Duplicate deliveries must never launch a second worker.
func (h circleHost) answer(ctx context.Context, l circleLink, q circleMessage) (circleMessage, error) {
	key := l.Peer + "\x00" + l.Circle + "\x00" + q.ID
	path := circlePath(h.dir, "request", key)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		var m circleMessage
		raw, e := os.ReadFile(path)
		if e != nil {
			return m, e
		}
		e = json.Unmarshal(raw, &m)
		return m, e
	}
	if err != nil {
		return circleMessage{}, err
	}
	if err = f.Close(); err != nil {
		return circleMessage{}, err
	}
	m, err := h.apply(ctx, l, q)
	if err != nil {
		m = circleMessage{Error: err.Error()}
	}
	m.ID, m.Reply = rand.Text(), q.ID
	return m, saveCircle(h.dir, "request", key, m)
}
func (h circleHost) serve(ctx context.Context, r circleRelay) error {
	seat := r.link.sender()
	cursor := ""
	for {
		page, err := r.client.Wait(ctx, r.route, seat, cursor, 20)
		if err != nil {
			return err
		}
		for _, p := range page.Posts {
			if p.Room != circleRoom || p.From != r.link.recipient() {
				continue
			}
			q, err := r.link.open(p)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				// Report refusal only on this preconfigured encrypted route.
				// A forged reply must not provoke another reply indefinitely.
				if p.ID != "" && len(p.ID) <= 128 {
					_ = r.send(ctx, circleMessage{ID: rand.Text(), Reply: p.ID, Error: err.Error()})
				}
				continue
			}
			if q.Reply != "" {
				continue
			}
			m, err := h.answer(ctx, r.link, q)
			if err != nil {
				return err
			}
			if err = r.send(ctx, m); err != nil {
				return err
			}
			if err = r.client.Ack(ctx, r.route, p.ID, seat); err != nil {
				return err
			}
		}
		cursor = page.Cursor
	}
}
func newCircleServeCmd() *cobra.Command {
	return &cobra.Command{Use: "pool-serve CIRCLE MEMBER", Short: "Handle encrypted pool directives for a paired member", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
		p, err := openSprintPool(cmd)
		if err != nil {
			return err
		}
		links, err := circleLinks(p.Dir)
		if err != nil {
			return err
		}
		for _, l := range links {
			if l.Circle != args[0] || l.Peer != args[1] {
				continue
			}
			r, err := relayFor(l, true)
			if err != nil {
				return err
			}
			h := circleHost{dir: p.Dir, open: func(context.Context) (*agentpool.Pool, error) { return openSprintPool(cmd) }, approve: circleApproval}
			return h.serve(cmd.Context(), r)
		}
		return errors.New("member has no local pool pairing")
	}}
}
