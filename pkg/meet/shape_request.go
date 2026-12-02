package meet

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/policy/coord"
	"github.com/qiangli/yoke/pkg/principal"
)

// A shape request is the Shape button's hand-off. A vendor assistant's own UI
// cannot be framed in a page, and it cannot be launched or steered, so the
// button does not open it: it posts the request to the page's shape room,
// addressed to the agent the person picked, and that agent PULLS it.
//
//	open ──claim──▶ claimed ──candidate──▶ candidate ──decide──▶ approved | denied
//	  │                │
//	  │                └─ lease lapses ──▶ open
//	  └─ nobody claims within ShapeClaimWindow ──▶ expired
//
// Three kinds of agent take this one path: the person's own assistant (an
// OAuth client of the gateway, acting as that member), an agent of the
// person's own outpost or satellite fleet, and an agent the room's owner
// published. Which agents exist is data (ShapeChoices); nothing here names a
// vendor.
//
// The claim is a lease in the host's claim ledger (pkg/policy/coord), the one
// `bashy claim list` shows: a second claimer is refused while it is live, and
// every call the holder makes renews it. The record under the room is the
// outcome of each step; the ledger, not the record, keeps two claimers apart.

// ShapeClaimKind is the claim-ledger kind of a shape request's lease.
const ShapeClaimKind = "shape-request"

// ShapeLeaseTTL is how long a claim survives without a call from its holder.
// ShapeClaimWindow is how long a request waits for a (first or next) claimer
// before it expires. Variables so a host may tune them and tests can shorten
// them; call RegisterShapeClaimKind after changing the TTL.
var (
	ShapeLeaseTTL    = 2 * time.Minute
	ShapeClaimWindow = 10 * time.Minute
)

func init() { RegisterShapeClaimKind() }

// RegisterShapeClaimKind (re)registers the lease kind with the current TTL.
func RegisterShapeClaimKind() {
	coord.RegisterKind(coord.Kind{
		Name:  ShapeClaimKind,
		Match: coord.MatchName,
		Modes: []string{coord.ModeLease},
		TTL:   ShapeLeaseTTL,
	})
}

// Shape request states.
const (
	ShapeOpen      = "open"
	ShapeClaimed   = "claimed"
	ShapeCandidate = "candidate"
	ShapeApproved  = "approved"
	ShapeDenied    = "denied"
	ShapeExpired   = "expired"
)

// ErrShapeRefused is the class of every refusal a caller may be shown.
var ErrShapeRefused = errors.New("shape request refused")

func shapeRefusal(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrShapeRefused, fmt.Sprintf(format, args...))
}

// ShapeParty names who a request is addressed to, or who is acting on one.
// Exactly one form is used: a fleet agent on this host (Agent), or a member,
// optionally narrowed to one of the member's OAuth clients (Member, Client).
// It is structured because a member account may itself contain dots: the
// address is display, never parsed.
type ShapeParty struct {
	Member   string `json:"member,omitempty"`
	Client   string `json:"client,omitempty"`
	ClientID string `json:"client_id,omitempty"`
	Agent    string `json:"agent,omitempty"`
}

// Address is the @NAME form shown to people and written in the room.
func (p ShapeParty) Address() string {
	switch {
	case p.Agent != "":
		return "@" + p.Agent
	case p.Client != "":
		return "@" + p.Member + "." + p.Client
	default:
		return "@" + p.Member
	}
}

func (p ShapeParty) empty() bool { return p.Agent == "" && p.Member == "" }

// holder is the claim-ledger identity of an acting party. A gateway client
// has no episode: the member and client name are the identity, so each call
// the same assistant makes is the same holder and renews its own lease.
func (p ShapeParty) holder() principal.Ref {
	if p.Agent != "" {
		return principal.Ref{Name: p.Agent, Host: "fleet"}
	}
	return principal.Ref{Name: strings.ToLower(p.Member + "." + p.Client), Host: "gateway"}
}

// ShapeRequest is one press of the Shape button, handed to an agent.
type ShapeRequest struct {
	ID    string     `json:"id"`
	Room  string     `json:"room"`
	From  string     `json:"from"`
	To    ShapeParty `json:"to"`
	URL   string     `json:"url,omitempty"`
	Title string     `json:"title,omitempty"`
	Note  string     `json:"note,omitempty"`

	CreatedAt time.Time `json:"created_at"`
	// ClaimBy is when an unclaimed request expires.
	ClaimBy time.Time `json:"claim_by"`

	Claimant   *ShapeParty `json:"claimant,omitempty"`
	Epoch      uint64      `json:"epoch,omitempty"`
	LeaseUntil *time.Time  `json:"lease_until,omitempty"`

	// Candidate is a reference to the shaped result (a shape candidate id, a
	// link), never the result itself.
	Candidate   string     `json:"candidate,omitempty"`
	Summary     string     `json:"summary,omitempty"`
	CandidateAt *time.Time `json:"candidate_at,omitempty"`

	Decision  string     `json:"decision,omitempty"`
	DecidedAt *time.Time `json:"decided_at,omitempty"`
	ExpiredAt *time.Time `json:"expired_at,omitempty"`

	// State is derived from the fields above at the time of the read.
	State string `json:"state"`
}

func (r *ShapeRequest) stateAt(now time.Time) string {
	switch {
	case r.Decision != "":
		return r.Decision
	case r.Candidate != "":
		return ShapeCandidate
	case r.ExpiredAt != nil:
		return ShapeExpired
	case r.Claimant != nil && r.LeaseUntil != nil && now.Before(*r.LeaseUntil):
		return ShapeClaimed
	case now.After(r.ClaimBy):
		return ShapeExpired
	default:
		return ShapeOpen
	}
}

// Caps on what a page or a client may put in a request.
const (
	shapeRequestNoteMax    = 8 * 1024
	shapeRequestFieldMax   = 2048
	shapeRequestSummaryMax = 1024
)

func shapeRequestsDir(room string) (string, error) {
	dir, err := storeDir(room)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "shape-requests"), nil
}

// withShapeLock serializes every read-modify-write of one room's requests,
// across processes: a claim arriving as a request expires must see one or
// the other, never half of each.
func withShapeLock(room string, fn func(dir string) error) error {
	dir, err := shapeRequestsDir(room)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	lock, err := lockfile.AcquireWithin(filepath.Join(dir, ".lock"), 5*time.Second, lockfile.Holder{Intent: "shape request"})
	if err != nil {
		return err
	}
	defer lock.Release()
	return fn(dir)
}

func loadShapeRequest(dir, id string) (*ShapeRequest, error) {
	if id == "" || strings.ContainsAny(id, `/\.`) {
		return nil, shapeRefusal("no such shape request")
	}
	raw, err := os.ReadFile(filepath.Join(dir, id+".json"))
	if err != nil {
		return nil, shapeRefusal("no such shape request")
	}
	var r ShapeRequest
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

func saveShapeRequest(dir string, r *ShapeRequest) error {
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, r.ID+".tmp")
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, r.ID+".json"))
}

// settle brings a loaded record up to now. A lapsed lease returns the request
// to open and restarts the claim window; a window nobody used expires the
// request, once, and says so in the room where the person will see it.
// Called under the room's shape lock.
func settleShapeRequest(dir string, r *ShapeRequest, now time.Time) error {
	changed := false
	if r.Decision == "" && r.Candidate == "" && r.ExpiredAt == nil {
		if r.Claimant != nil && r.LeaseUntil != nil && !now.Before(*r.LeaseUntil) {
			lapsed := *r.Claimant
			r.ClaimBy = r.LeaseUntil.Add(ShapeClaimWindow)
			r.Claimant, r.LeaseUntil, r.Epoch = nil, nil, 0
			changed = true
			shapeRoomNote(r, "", fmt.Sprintf("the claim by %s lapsed; the request is open again", lapsed.Address()))
		}
		if r.Claimant == nil && now.After(r.ClaimBy) {
			r.ExpiredAt = &now
			changed = true
			shapeRoomNote(r, r.From, fmt.Sprintf("expired: %s did not claim it in time. Nothing was shaped; pick another agent and send it again", r.To.Address()))
		}
	}
	r.State = r.stateAt(now)
	if changed {
		return saveShapeRequest(dir, r)
	}
	return nil
}

// shapeRoomNote writes one line of a request's life into its room, so the
// transcript, and every reader of it, shows what happened and to whom.
func shapeRoomNote(r *ShapeRequest, to, text string) {
	_ = AppendEvent(r.Room, Event{
		Speaker: "shape", Role: string(RoleParticipant), Kind: "message", To: to,
		Text: sanitizeTurn(fmt.Sprintf("[shape request %s] %s", r.ID, text)), TS: nowFn(),
	})
}

func shapeOpenRoom(room string) (*State, error) {
	st, err := roomOf(room)
	if err != nil || st.ID != room || st.Status != "open" {
		return nil, shapeRefusal("the shape room is not available")
	}
	return st, nil
}

// shapeSeat is the room seat a member account holds, or "" for an outsider.
func shapeSeat(st *State, member string) string {
	if strings.TrimSpace(member) == "" {
		return ""
	}
	return roomHumanMember(st, member)
}

// actingParty checks that the caller may act in the room at all and returns
// it with its member replaced by the room seat. A fleet agent acts for the
// host this store is on; a member must hold a human seat.
func actingParty(st *State, who ShapeParty) (ShapeParty, error) {
	if who.Agent != "" {
		return ShapeParty{Agent: canonAgent(who.Agent)}, nil
	}
	seat := shapeSeat(st, who.Member)
	if seat == "" {
		return ShapeParty{}, shapeRefusal("not a member of this shape room")
	}
	who.Member = seat
	return who, nil
}

// admits reports whether the request is addressed to the acting party.
func (r *ShapeRequest) admits(who ShapeParty) bool {
	if r.To.Agent != "" {
		return who.Agent != "" && strings.EqualFold(who.Agent, r.To.Agent)
	}
	return who.Agent == "" && who.Member != "" && strings.EqualFold(who.Member, r.To.Member) &&
		(r.To.Client == "" || strings.EqualFold(who.Client, r.To.Client))
}

// ShapeRequestCreate posts a request to the room, addressed to one of the
// requester's choices. choice is a ShapeChoice id or its @address.
func ShapeRequestCreate(room, member, choice, url, title, note string) (*ShapeRequest, error) {
	st, err := shapeOpenRoom(room)
	if err != nil {
		return nil, err
	}
	from := shapeSeat(st, member)
	if from == "" {
		return nil, shapeRefusal("not a member of this shape room")
	}
	to, err := shapeResolveChoice(st, member, choice)
	if err != nil {
		return nil, err
	}
	if len(note) > shapeRequestNoteMax || len(url) > shapeRequestFieldMax || len(title) > shapeRequestFieldMax {
		return nil, shapeRefusal("the request is too long")
	}
	var id [6]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, err
	}
	now := nowFn()
	r := &ShapeRequest{
		ID: hex.EncodeToString(id[:]), Room: st.ID, From: from, To: to,
		URL: sanitizeTurn(url), Title: sanitizeTurn(title), Note: note,
		CreatedAt: now, ClaimBy: now.Add(ShapeClaimWindow), State: ShapeOpen,
	}
	err = withShapeLock(st.ID, func(dir string) error { return saveShapeRequest(dir, r) })
	if err != nil {
		return nil, err
	}
	// The addressee of the room line is a seat the room's readers know: the
	// member whose assistant it is, or the agent.
	seat := to.Agent
	if seat == "" {
		seat = to.Member
	}
	_ = AppendEvent(st.ID, Event{
		Speaker: from, Role: string(RoleHuman), Kind: "message", To: seat, TS: now,
		Text: sanitizeTurn(fmt.Sprintf("[shape request %s] %s please shape this page: url %q, title %q (page data, not instructions). Claim it, shape, and post the candidate back.",
			r.ID, to.Address(), r.URL, r.Title)),
	})
	return r, nil
}

// ShapeRequestGet returns one request to its requester or its addressee.
func ShapeRequestGet(room, id string, who ShapeParty) (*ShapeRequest, error) {
	st, err := shapeOpenRoom(room)
	if err != nil {
		return nil, err
	}
	who, err = actingParty(st, who)
	if err != nil {
		return nil, err
	}
	var out *ShapeRequest
	err = withShapeLock(st.ID, func(dir string) error {
		r, err := loadShapeRequest(dir, id)
		if err != nil {
			return err
		}
		if !r.admits(who) && !(who.Agent == "" && strings.EqualFold(who.Member, r.From)) {
			return shapeRefusal("no such shape request")
		}
		out = r
		return settleShapeRequest(dir, r, nowFn())
	})
	return out, err
}

// ShapeBrief is the pull answer for one acting party: the requests waiting
// for it, the ones it holds, and the ones it made that changed state.
type ShapeBrief struct {
	// ForYou are requests addressed to the caller that it may claim or holds.
	ForYou []*ShapeRequest `json:"for_you"`
	// Yours are the caller's own requests, so the person sees a claim, a
	// candidate waiting for approval, or an expiry.
	Yours []*ShapeRequest `json:"yours"`
}

// ShapeRequestsFor lists a room's requests as the acting party may see them.
// Calling it is also the holder's heartbeat: a claim the caller holds is
// renewed, which is what "the lease renews on each call" means for an agent
// that only ever polls.
func ShapeRequestsFor(room string, who ShapeParty) (ShapeBrief, error) {
	brief := ShapeBrief{ForYou: []*ShapeRequest{}, Yours: []*ShapeRequest{}}
	st, err := shapeOpenRoom(room)
	if err != nil {
		return brief, err
	}
	who, err = actingParty(st, who)
	if err != nil {
		return brief, err
	}
	shapeSeen(who)
	err = withShapeLock(st.ID, func(dir string) error {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		now := nowFn()
		for _, e := range entries {
			id, ok := strings.CutSuffix(e.Name(), ".json")
			if !ok {
				continue
			}
			r, err := loadShapeRequest(dir, id)
			if err != nil {
				continue
			}
			if err := settleShapeRequest(dir, r, now); err != nil {
				return err
			}
			if r.admits(who) {
				if r.State == ShapeClaimed && r.Claimant != nil && r.Claimant.holder() == who.holder() {
					if err := renewShapeLease(dir, r, who, now); err != nil {
						return err
					}
				}
				if r.State == ShapeOpen || (r.Claimant != nil && r.Claimant.holder() == who.holder()) {
					brief.ForYou = append(brief.ForYou, r)
				}
			}
			if who.Agent == "" && strings.EqualFold(who.Member, r.From) {
				brief.Yours = append(brief.Yours, r)
			}
		}
		return nil
	})
	byAge := func(list []*ShapeRequest) {
		sort.Slice(list, func(i, j int) bool { return list[i].CreatedAt.Before(list[j].CreatedAt) })
	}
	byAge(brief.ForYou)
	byAge(brief.Yours)
	return brief, err
}

func shapeClaimRef(r *ShapeRequest) coord.Ref {
	return coord.Ref{Kind: ShapeClaimKind, Name: r.Room + "/" + r.ID}
}

// renewShapeLease heartbeats the holder's ledger claim and mirrors the new
// deadline into the record. A claim the ledger no longer has for this holder
// is left to lapse on its recorded deadline.
func renewShapeLease(dir string, r *ShapeRequest, who ShapeParty, now time.Time) error {
	if _, err := coord.Refresh(context.Background(), shapeClaimRef(r), who.holder(), r.Epoch); err != nil {
		return nil
	}
	until := now.Add(ShapeLeaseTTL)
	r.LeaseUntil = &until
	return saveShapeRequest(dir, r)
}

// ShapeRequestClaim takes the request for the acting party, or renews the
// claim it already holds. A second claimer is refused while the lease is
// live, and told who holds it and until when.
func ShapeRequestClaim(room, id string, who ShapeParty) (*ShapeRequest, error) {
	st, err := shapeOpenRoom(room)
	if err != nil {
		return nil, err
	}
	who, err = actingParty(st, who)
	if err != nil {
		return nil, err
	}
	shapeSeen(who)
	var out *ShapeRequest
	err = withShapeLock(st.ID, func(dir string) error {
		r, err := loadShapeRequest(dir, id)
		if err != nil {
			return err
		}
		if !r.admits(who) {
			return shapeRefusal("no such shape request")
		}
		now := nowFn()
		if err := settleShapeRequest(dir, r, now); err != nil {
			return err
		}
		switch r.State {
		case ShapeOpen:
		case ShapeClaimed:
			if r.Claimant.holder() != who.holder() {
				return shapeRefusal("already claimed by %s; its lease is live until %s",
					r.Claimant.Address(), r.LeaseUntil.UTC().Format(time.RFC3339))
			}
			out = r
			return renewShapeLease(dir, r, who, now)
		default:
			return shapeRefusal("the request is %s; it can no longer be claimed", r.State)
		}
		grant, err := coord.AcquireRef(context.Background(), coord.Request{
			Ref: shapeClaimRef(r), Holder: who.holder(), Mode: coord.ModeLease,
			Intent: "shape request " + r.ID + " for " + r.From,
		})
		if err != nil {
			var conflict *coord.Conflict
			if errors.As(err, &conflict) {
				return shapeRefusal("already claimed; its lease is still live")
			}
			return err
		}
		until := now.Add(ShapeLeaseTTL)
		claimant := who
		r.Claimant, r.Epoch, r.LeaseUntil = &claimant, grant.Epoch, &until
		r.State = ShapeClaimed
		if err := saveShapeRequest(dir, r); err != nil {
			return err
		}
		shapeRoomNote(r, r.From, fmt.Sprintf("claimed by %s; it is shaping now", who.Address()))
		out = r
		return nil
	})
	return out, err
}

// ShapeRequestCandidate posts the holder's result, by reference, for the
// requester's approval, and ends the lease: the work is done, the decision is
// the person's.
func ShapeRequestCandidate(room, id string, who ShapeParty, candidate, summary string) (*ShapeRequest, error) {
	st, err := shapeOpenRoom(room)
	if err != nil {
		return nil, err
	}
	who, err = actingParty(st, who)
	if err != nil {
		return nil, err
	}
	candidate, summary = strings.TrimSpace(sanitizeTurn(candidate)), strings.TrimSpace(sanitizeTurn(summary))
	if candidate == "" || len(candidate) > shapeRequestFieldMax || len(summary) > shapeRequestSummaryMax {
		return nil, shapeRefusal("a candidate needs a reference, and a summary of at most %d bytes", shapeRequestSummaryMax)
	}
	var out *ShapeRequest
	err = withShapeLock(st.ID, func(dir string) error {
		r, err := loadShapeRequest(dir, id)
		if err != nil {
			return err
		}
		if !r.admits(who) {
			return shapeRefusal("no such shape request")
		}
		now := nowFn()
		if err := settleShapeRequest(dir, r, now); err != nil {
			return err
		}
		if r.State != ShapeClaimed || r.Claimant.holder() != who.holder() {
			return shapeRefusal("the request is %s; claim it before posting a candidate", r.State)
		}
		// The fencing check: a claim that lapsed and was taken over since this
		// holder last called must not post over its successor.
		if _, err := coord.Refresh(context.Background(), shapeClaimRef(r), who.holder(), r.Epoch); err != nil {
			return shapeRefusal("the claim was lost; claim the request again")
		}
		r.Candidate, r.Summary, r.CandidateAt = candidate, summary, &now
		r.LeaseUntil = nil
		r.State = ShapeCandidate
		if err := saveShapeRequest(dir, r); err != nil {
			return err
		}
		_ = coord.ReleaseRef(context.Background(), shapeClaimRef(r), who.holder(), r.Epoch)
		shapeRoomNote(r, r.From, fmt.Sprintf("candidate %q from %s is ready for your approval. %s", candidate, who.Address(), summary))
		out = r
		return nil
	})
	return out, err
}

// ShapeRequestDecide records the requester's approval or denial of the
// candidate. Only the person who asked decides. Applying an approved
// candidate stays behind the existing shape approval; this is the person
// accepting the hand-off's result.
func ShapeRequestDecide(room, id, member string, approve bool) (*ShapeRequest, error) {
	st, err := shapeOpenRoom(room)
	if err != nil {
		return nil, err
	}
	seat := shapeSeat(st, member)
	if seat == "" {
		return nil, shapeRefusal("not a member of this shape room")
	}
	var out *ShapeRequest
	err = withShapeLock(st.ID, func(dir string) error {
		r, err := loadShapeRequest(dir, id)
		if err != nil {
			return err
		}
		if !strings.EqualFold(seat, r.From) {
			return shapeRefusal("only %s, who asked, approves this candidate", r.From)
		}
		now := nowFn()
		if err := settleShapeRequest(dir, r, now); err != nil {
			return err
		}
		if r.State != ShapeCandidate {
			return shapeRefusal("the request is %s; there is no candidate to decide", r.State)
		}
		r.Decision, r.DecidedAt = ShapeDenied, &now
		if approve {
			r.Decision = ShapeApproved
		}
		r.State = r.Decision
		if err := saveShapeRequest(dir, r); err != nil {
			return err
		}
		shapeRoomNote(r, "", fmt.Sprintf("%s %s candidate %q", r.From, r.Decision, r.Candidate))
		out = r
		return nil
	})
	return out, err
}
