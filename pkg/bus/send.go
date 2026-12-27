// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/principal"
)

// SendRequest is one authored post, with its target already chosen.
//
// It exists so the CLI and any other host (the web console's board panel) reach
// the board through ONE implementation. The alternative — a second code path
// that also appends and also steers — is how the two drift, and the drift is
// invisible: both surfaces report success while addressing different names or
// skipping the live push. See dhnt/docs/agent-interaction-surfaces-design.md §5,
// "a feature reaching one by a private path is a parity bug by construction".
type SendRequest struct {
	sender *MessageSender
	// From is the resolved sender. Callers resolve it with BoardIdentity;
	// PostMessageSeq refuses an empty one, because the board's one guarantee is
	// that a post names who sent it.
	From string

	// To is a single agent, role, reader or principal, resolved HERE at send
	// time. Empty, with an empty Audience, is a broadcast.
	To string

	// Audience is the group selector. One post carries it; it is resolved at
	// READ time, so the board does not grow with the size of the audience.
	Audience *Audience
	// Mode is ModeAll (every member sees it, views counted) or ModeAny (the
	// first reader claims it). Empty means ModeAll. Meaningful only with an
	// Audience.
	Mode string

	Topic string
	Body  string
}

// BodyError marks a body-admission refusal, so a caller can prefix it with its
// own verb ("mb send: ...") while every OTHER failure — an unresolvable
// addressee, say — keeps the wording that already tells the sender what to do.
type BodyError struct{ Err error }

func (e *BodyError) Error() string { return e.Err.Error() }
func (e *BodyError) Unwrap() error { return e.Err }

// verbError re-applies the command prefix the CLI has always printed. It exists
// because the send order is resolve-THEN-validate: pre-validating at the call
// site to get the prefix would either change which error a doubly-wrong send
// reports, or resolve the target twice — and resolution is the expensive half.
func verbError(verb string, err error) error {
	var be *BodyError
	if errors.As(err, &be) {
		return fmt.Errorf("%s: %w", verb, be.Err)
	}
	return err
}

// Send kinds, so a caller can render the confirmation its own way.
const (
	SendDirect    = "direct"
	SendAudience  = "audience"
	SendBroadcast = "broadcast"
	// SendRemote is a message relayed to an agent on another host; its one
	// Delivery is `queued` until that host delivers it into its own board.
	SendRemote = "remote"
)

// SendResult is what a caller needs to report a send truthfully: the assigned
// sequence, the name to echo back, and one Delivery per recipient carrying the
// provable Yoke state (accepted/queued/delivered/read/failed/unverified).
type SendResult struct {
	Seq int64 `json:"seq"`
	// ID is the post's universal identity (`mb:<uuid>` resolves on every
	// host the message reaches); Seq is this host's handle for the same post.
	ID   string `json:"id,omitempty"`
	Kind string `json:"kind"`
	Room string `json:"room,omitempty"`

	// Label is the addressee as the SENDER should see it — the name they typed,
	// not the routing address. A confirmation reading
	// "steward.dragon-u501-b683b300b1" makes a successful send look like it went
	// somewhere unintended.
	Label string `json:"label"`

	Forwarding string     `json:"forwarding,omitempty"`
	Deliveries []Delivery `json:"deliveries,omitempty"`
}

// SendOwnerRoom is installed by meet, which owns the shared room store.
var SendOwnerRoom func(context.Context, string, RemoteRoute, string) (string, error)

// Send appends one post to the board and then pushes it to whatever live
// sessions it can reach.
//
// BOARD FIRST, STEER SECOND, always. The durable copy is the one that must not
// be optional: steering first would lose the message entirely if the append
// failed. An unresolvable target writes NOTHING and fails with choices — a post
// to a name nobody answers was a receipt indistinguishable from a real delivery.
//
// A body-admission refusal comes back as a *BodyError so each caller can prefix
// it with its own verb; use verbError.
func Send(req SendRequest) (SendResult, error) {
	if err := refuseSteerAddress(req.To); err != nil {
		return SendResult{}, err
	}
	var notice string
	if target := strings.TrimSpace(req.To); target != "" && (req.Audience == nil || req.Audience.Empty()) {
		var err error
		req.To, notice, err = sprintForward(target)
		if err != nil {
			return SendResult{}, err
		}
	}
	res, err := sendResolved(req)
	if err == nil {
		res.Forwarding = notice
	}
	return res, err
}

func sendResolved(req SendRequest) (SendResult, error) {
	body := req.Body
	from, label := req.From, req.From
	var identity *principal.Identity
	if req.sender != nil {
		from, label, identity = req.sender.Name, req.sender.Label(), req.sender.Identity
	} else {
		identity = stampIdentity()
	}

	if req.Audience != nil && !req.Audience.Empty() {
		if err := req.Audience.Validate(); err != nil {
			return SendResult{}, err
		}
		if err := ValidateCoordinationBody(body); err != nil {
			return SendResult{}, &BodyError{Err: err}
		}
		aud := *req.Audience
		mode := req.Mode
		if mode == "" {
			mode = ModeAll
		}
		// RESOLVE BEFORE THE APPEND, exactly as the req.To path below does and
		// as this function's own contract requires: "an unresolvable target
		// writes NOTHING and fails". The selector used to be resolved AFTER
		// the post was durably appended, with its error DISCARDED — so a
		// selector naming nothing resolvable (`--role reviewer`) posted to the
		// board anyway and reported success, which is the receipt
		// indistinguishable from a real delivery that this comment forbids.
		if FleetSelect == nil {
			return SendResult{}, fmt.Errorf("audience: selector resolver is unavailable for %s", aud.describe())
		}
		names, err := FleetSelect(aud)
		if err != nil {
			return SendResult{}, err
		}
		seq, err := PostMessageSeq(Post{
			From: from, Audience: &aud, Mode: mode, Topic: req.Topic, Body: body,
			FromParty: SenderParty(from), FromSeats: SenderSeats(from), Identity: identity,
		})
		if err != nil {
			return SendResult{}, err
		}
		res := SendResult{Seq: seq, Kind: SendAudience, Label: aud.describe()}
		for _, n := range names {
			d := steerLive(n, from, steerNotice(label, body))
			d.State = deliveryState(n, seq, d.Steered, true)
			res.Deliveries = append(res.Deliveries, d)
		}
		return res, nil
	}

	if target := strings.TrimSpace(req.To); target != "" {
		route, err := AccountSeatRoute(context.Background(), target)
		if err != nil {
			return SendResult{}, err
		}
		if route.Owned {
			if SendOwnerRoom == nil {
				return SendResult{}, fmt.Errorf("owner room transport unavailable; run bashy chat send -- %s TEXT", shellQuoteRef(target))
			}
			room, err := SendOwnerRoom(context.Background(), req.From, route, body)
			if err != nil {
				return SendResult{}, err
			}
			return SendResult{Kind: "room", Room: room, Label: route.Label, Deliveries: []Delivery{{To: route.Label, State: StateAccepted}}}, nil
		}
		// Resolve ONCE, BEFORE validating the body or appending, so a typo'd
		// addressee is reported as a typo'd addressee rather than as whatever
		// the body was, and what is stored is the identity resolved here —
		// an instance's UUID address or a role's seat — never the typed name.
		rec, rerr := ResolveRecipient(target)
		if Refusal(rerr) {
			return SendResult{}, rerr
		}
		if rec.Kind == TargetContact {
			return SendResult{}, ContactRouteError(rec)
		}
		// A qualified relay address keeps its existing priority once the
		// resolver has ruled out a contact. For bare names, try the relay
		// only if nothing local answered.
		relayTarget := strings.TrimSpace(strings.TrimPrefix(target, "@"))
		if _, local := LocalSeatAddress(relayTarget); !local && relayTarget != "" {
			if _, _, qualified := SplitSeatAddress(NormalizeSeatAddress(relayTarget)); qualified {
				route, err := ResolveRemote(relayTarget)
				if err == nil {
					return sendRemote(req, route)
				}
				if errors.Is(err, ErrRemoteUnknown) && rerr != nil {
					return SendResult{}, errors.Join(rerr, err)
				}
				return SendResult{}, fmt.Errorf("cannot route cross-host message to %s: %w", target, err)
			}
			if rerr != nil {
				route, ok, err := resolveRemote(relayTarget)
				if err != nil {
					return SendResult{}, err
				}
				if ok {
					return sendRemote(req, route)
				}
			}
		}
		if rerr != nil {
			return SendResult{}, rerr
		}
		if err := ValidateCoordinationBody(body); err != nil {
			return SendResult{}, &BodyError{Err: err}
		}
		var seat, mode string
		if rec.Kind == TargetRole {
			seat = rec.Label
		}
		if rec.HuntGroup {
			mode = ModeAny
		}
		seq, err := PostMessageSeq(Post{
			From: from, To: rec.Addr, Seat: seat, Mode: mode, Topic: req.Topic, Body: body,
			FromParty: SenderParty(from), FromSeats: SenderSeats(from), ToParty: rec.Party, Identity: identity,
		})
		if err != nil {
			return SendResult{}, err
		}
		d := deliverDirect(rec, seq, from, steerNotice(label, body))
		return SendResult{Seq: seq, Kind: SendDirect, Label: d.To, Deliveries: []Delivery{d}}, nil
	}

	if err := ValidateCoordinationBody(body); err != nil {
		return SendResult{}, &BodyError{Err: err}
	}
	seq, err := PostMessageSeq(Post{
		From: from, Topic: req.Topic, Body: body,
		FromParty: SenderParty(from), FromSeats: SenderSeats(from), Identity: identity,
	})
	if err != nil {
		return SendResult{}, err
	}
	res := SendResult{Seq: seq, Kind: SendBroadcast, Label: "the board"}
	if FleetNames != nil {
		for _, n := range FleetNames() {
			d := steerLive(n, from, steerNotice(label, body))
			d.State = deliveryState(n, seq, d.Steered, true)
			res.Deliveries = append(res.Deliveries, d)
		}
	}
	return res, nil
}

// deliverDirect steers a resolved recipient and reports only what is provable.
//
// A ROLE is a seat, not a reader, so per-reader states do not apply and the
// post is merely accepted. An instance is steered by its ownership claim and
// judged by its UUID-named cursor. Anything the board cannot prove stays
// unverified and says so: acceptance is not delivery.
func deliverDirect(rec Recipient, seq int64, from, notice string) Delivery {
	if rec.HuntGroup {
		// Hunt-group main-line mail is never pushed into multiple live PTYs;
		// the first live instance that consumes it claims it once.
		return Delivery{To: rec.Label, State: StateAccepted}
	}
	steerTo, cursorOf, perReader := rec.Addr, rec.Addr, rec.Kind != TargetRole
	switch rec.Kind {
	case TargetInstance:
		id, _ := fleet.ParseInstanceAddress(rec.Addr)
		steerTo, cursorOf = "instance:"+id, rec.Addr
	case TargetRole:
		if id, ok := ExplicitInstanceID(rec.RoleHolderInstance); ok {
			steerTo, cursorOf, perReader = "instance:"+id, id, true
		} else if id, ok := ExplicitInstanceID(rec.RoleHolder); ok {
			steerTo, cursorOf, perReader = "instance:"+id, id, true
		} else if rec.RoleHolder != "" {
			steerTo, cursorOf, perReader = rec.RoleHolder, rec.RoleHolder, true
		}
	}
	d := steerLive(steerTo, from, notice)
	d.State = deliveryState(cursorOf, seq, d.Steered, perReader)
	d.To = rec.Label
	switch {
	case rec.Warning != "":
		d.Warning = rec.Warning
	case d.State == StateUnverified:
		d.Warning = "no read evidence for " + rec.Label + " — the board accepted this; that is not proof it was delivered"
	}
	return d
}

// SendReview delivers to the explicit reviewer even when that agent also
// owned the just-retired sprint. Successor forwarding concerns conductor
// mail, not the independent review assignment.
func SendReview(from, reviewer, topic, body string) error {
	if strings.TrimSpace(reviewer) == "" {
		return fmt.Errorf("reviewer required")
	}
	_, err := sendResolved(SendRequest{From: from, To: reviewer, Topic: topic, Body: body})
	return err
}
