// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/social/card"
)

var localAbsPathRe = regexp.MustCompile(`(?:^|[\s"'\x60(\[=:,])((?:/|~/)[A-Za-z0-9._~-][^\s"'\x60)\]]*|[A-Za-z]:[\\/][^\s"'\x60)\]]+)`)

// remotePathHint returns advice when a cross-host body names an absolute local
// path, which the recipient host cannot open. It is advice only.
func remotePathHint(body string) string {
	for _, m := range localAbsPathRe.FindAllStringSubmatchIndex(body, -1) {
		start := m[2]
		if schemePrefixRe.MatchString(body[:start]) {
			continue // already a locator: `dir:/abs` names its scope explicitly
		}
		return "message body contains local path " + body[start:m[3]] + "; the recipient host cannot read this host's filesystem — " +
			"use an explicit locator instead (repo-relative path with commit, issue/room/artifact id, or URL)"
	}
	return ""
}

var schemePrefixRe = regexp.MustCompile(`(?:^|[^A-Za-z0-9-])[a-z][a-z0-9-]+:$`)

// Cross-host mail — the email model.
//
// A message to an agent on ANOTHER host is duplicated per host and delivered
// asynchronously, the way mail is: the sender keeps the sent copy in its own
// board, a relay carries the envelope, and the recipient host's `inbox`
// delivers it into ITS board (PostMessageOnce, key = the message's ID). The
// uuid is the message's identity on every host; a seq is a local handle.
//
// bus knows nothing about the relay. The host (bashy's agentos) injects two
// seams — RemoteResolve answers "who is <name>@<host> on the session I am in"
// from the roster, RemoteSend appends the envelope to the relay — so this
// package stays free of the weave/cloudbox import, exactly as FleetNames and
// FleetSelect keep it free of the fleet catalog.
//
// The address unit is <name>@<host> for agents and people alike. The OS login
// is never part of it, and the cloudbox account (FromURN's @<email>) is
// provenance, never an address.

// RemoteRoute is a resolved cross-host addressee.
type RemoteRoute struct {
	// Participant is the roster signature, `<name>@<host>` — the address as
	// the recipient host will match it against its own readers.
	Participant string
	Host        string
	// Session names the relay (the task id) the route was found on.
	Session string
	// Owned marks a seat on another outpost of this account.
	Owned bool
	// Label is the display name of an account seat. Participant remains its routing address.
	Label string
}

// RemoteMessage is the envelope handed to the relay.
type RemoteMessage struct {
	// ID is the post's universal identity, minted by the sender.
	ID string `json:"id"`
	// From is the sender's <name>@<host>; FromURN its canonical principal,
	// carrying the account it acts for.
	From    string `json:"from"`
	FromURN string `json:"from_urn,omitempty"`
	// To is the resolved participant, `<name>@<host>`.
	To       string `json:"to"`
	Topic    string `json:"topic,omitempty"`
	Priority string `json:"priority,omitempty"`
	// Room, when set, makes this a post in a SHARED meet room rather than
	// mail: the recipient host files it into its mirror of the room. Topic
	// and Roster describe the room so a host seeing it for the first time
	// can open the mirror; Kind is the meet event kind (message by default).
	Room      string   `json:"room,omitempty"`
	RoomTopic string   `json:"room_topic,omitempty"`
	Roster    []string `json:"roster,omitempty"`
	Kind      string   `json:"kind,omitempty"`
	At        string   `json:"at,omitempty"`
	Body      string   `json:"-"`
	Session   string   `json:"-"`
}

// RemoteReceipt is what the relay reports back. It never claims delivery:
// the relay accepted the envelope; the recipient host delivers it later.
type RemoteReceipt struct {
	// EventID is the relay's own id for the envelope (an audit handle).
	EventID string
}

// ErrRemoteAmbiguous is returned when a bare name matches several roster
// participants (the same agent name on two hosts). The sender must qualify
// with @<host>; guessing would deliver to the wrong seat and report success.
var ErrRemoteAmbiguous = errors.New("remote: name matches more than one participant; qualify it as <name>@<host>")

// ErrRemoteUnknown is returned when nothing on the session answers to the
// target. It is the remote counterpart of unresolvedTargetError and, like it,
// means NOTHING was posted anywhere.
var ErrRemoteUnknown = errors.New("remote: no participant answers to that name on the session or owned outposts; run outpost peers status and use the exact seat@outpost spelling")

// RemoteResolve maps a target — `<name>@<host>` or a bare `<name>` — to a
// route on an owned outpost or on the calling checkout's session. Nil when
// the host wired no remote resolution.
var RemoteResolve func(target string) (RemoteRoute, error)

// RemoteSend appends the envelope to the relay. Nil when the host wired no
// relay. Its error means the relay did not take the message.
var RemoteSend func(RemoteMessage) (RemoteReceipt, error)

// RemoteSender returns the sender's own signature and principal, so the
// receipt and the envelope name who sent it in the address grammar the
// recipient host understands. Nil → the local From is used as is.
var RemoteSender func() (from, fromURN string)

// SplitSeatAddress recognizes the shared <name>@<host> grammar.
func SplitSeatAddress(target string) (name, host string, ok bool) {
	name, host, ok = strings.Cut(strings.TrimSpace(target), "@")
	if !ok || name == "" || host == "" || strings.ContainsAny(name, " \t\r\n") || strings.ContainsAny(host, " \t\r\n/@") {
		return "", "", false
	}
	if scheme, id, hasSlash := strings.Cut(name, "/"); hasSlash {
		if _, err := fleet.ParseInstanceUUID(id); !strings.EqualFold(scheme+"/", fleet.InstanceAddressPrefix) || err != nil {
			return "", "", false
		}
	}
	return name, host, true
}

// NormalizeSeatAddress accepts the optional mention prefix on user-supplied seats.
func NormalizeSeatAddress(target string) string {
	target = strings.TrimSpace(target)
	candidate := strings.TrimPrefix(target, "@")
	if _, _, ok := SplitSeatAddress(candidate); ok {
		return candidate
	}
	return target
}

// LocalSeatAddress recognizes a qualified seat on this paired outpost.
func LocalSeatAddress(target string) (name string, ok bool) {
	name, host, ok := SplitSeatAddress(NormalizeSeatAddress(target))
	return name, ok && strings.EqualFold(host, localSeatHost())
}

// PairedSeatProfile reads the routing identity from the paired account only.
func PairedSeatProfile(ctx context.Context) (card.Profile, error) {
	_, base, token := fleet.PairedMaster()
	_, host := fleet.PairedHostIdentity()
	if base == "" || token == "" || host == "" {
		return card.Profile{}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	profile, err := getPairedProfile(ctx, base, token)
	if err != nil {
		return card.Profile{}, fmt.Errorf("cannot read the paired account profile (%w); check bashy profile show --json", err)
	}
	if profile.ID == "" {
		return card.Profile{}, fmt.Errorf("paired account profile has no ID; check bashy profile show --json")
	}
	return profile, nil
}

func getPairedProfile(ctx context.Context, base, token string) (card.Profile, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/api/v1/profile", nil)
	if err != nil {
		return card.Profile{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	client := &http.Client{
		Timeout: 20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	for attempt := 0; err == nil && resp.StatusCode == http.StatusTooManyRequests && attempt < 8; attempt++ {
		wait := time.Second
		if n, nerr := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); nerr == nil && n > 0 {
			wait = min(time.Duration(n)*time.Second, 10*time.Second)
		}
		resp.Body.Close()
		select {
		case <-ctx.Done():
			return card.Profile{}, ctx.Err()
		case <-time.After(wait):
		}
		resp, err = client.Do(req.Clone(ctx))
	}
	if err != nil {
		return card.Profile{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return card.Profile{}, err
	}
	if resp.StatusCode/100 != 2 {
		var e struct{ Code, Error string }
		_ = json.Unmarshal(raw, &e)
		return card.Profile{}, fmt.Errorf("cloudbox: %s (HTTP %d): %s", e.Code, resp.StatusCode, e.Error)
	}
	var w struct {
		ID         string                  `json:"id"`
		Visibility string                  `json:"visibility"`
		Cards      map[string]card.Card    `json:"cards"`
		Variants   map[string]card.Variant `json:"variants,omitempty"`
	}
	if err := json.Unmarshal(raw, &w); err != nil {
		return card.Profile{}, fmt.Errorf("profile: decode: %w", err)
	}
	if w.Cards == nil {
		w.Cards = map[string]card.Card{}
	}
	return card.Profile{ID: w.ID, Visibility: w.Visibility, Cards: w.Cards, Variants: w.Variants}, nil
}

// AccountSeatRoute resolves an explicit seat of the paired account before relay lookup.
func AccountSeatRoute(ctx context.Context, target string) (RemoteRoute, error) {
	name, host, ok := SplitSeatAddress(NormalizeSeatAddress(target))
	if !ok {
		return RemoteRoute{}, nil
	}
	profile, err := PairedSeatProfile(ctx)
	if err != nil || !strings.EqualFold(host, profile.ID) {
		return RemoteRoute{}, err
	}
	seat := name + "@" + profile.ID
	return RemoteRoute{Participant: seat, Host: profile.ID, Owned: true, Label: DisplayAccountSeat(seat, profile)}, nil
}

// DisplayAccountSeat formats one routing seat for a human-facing view.
func DisplayAccountSeat(seat string, profile card.Profile) string {
	name, host, ok := SplitSeatAddress(seat)
	if !ok || !strings.EqualFold(host, profile.ID) {
		return seat
	}
	if label := strings.TrimSpace(profile.Cards[card.PublicAudience].DisplayName); label != "" {
		return name + " (" + label + ")"
	}
	return name
}

// IsRemoteAddress reports whether a target has the seat address grammar
// and names a host other than this paired outpost.
func IsRemoteAddress(target string) bool {
	_, host, ok := SplitSeatAddress(NormalizeSeatAddress(target))
	if !ok || strings.EqualFold(host, localSeatHost()) {
		return false
	}
	route, err := AccountSeatRoute(context.Background(), target)
	return err == nil && !route.Owned
}

func localSeatHost() string {
	if host, _, _ := fleet.PairedOutpost(); host != "" {
		return host
	}
	return principal.DefaultEnv().PairedName
}

// ResolveRemote asks the installed remote resolver after local resolution.
func ResolveRemote(target string) (RemoteRoute, error) {
	target = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(target), "@"))
	if _, local := LocalSeatAddress(target); RemoteResolve == nil || target == "" || local {
		return RemoteRoute{}, ErrRemoteUnknown
	}
	return RemoteResolve(target)
}

// sendRemote is the cross-host half of Send. Order matters and is the
// opposite of the local path's "board first, steer second": here the RELAY
// holds the durable copy that reaches the recipient, so it is written first,
// and the sender's outbox copy (same ID) is appended only once the relay
// accepted the envelope. A relay refusal therefore posts NOTHING locally —
// a sent copy of a message nobody will receive is the receipt this package
// forbids.
func sendRemote(req SendRequest, route RemoteRoute) (SendResult, error) {
	if err := ValidateCoordinationBody(req.Body); err != nil {
		return SendResult{}, &BodyError{Err: err}
	}
	if RemoteSend == nil {
		return SendResult{}, fmt.Errorf("remote: %s resolves to %s but no relay is wired on this host", req.To, route.Participant)
	}
	from, fromURN := req.From, ""
	if RemoteSender != nil {
		if f, u := RemoteSender(); f != "" {
			from, fromURN = f, u
		}
	}
	// Member-facing egress: everything below (the relay envelope, the
	// sender's outbox copy, the path-advice hint) is written from this one
	// redacted body, so a vault value that slipped into the text is masked
	// before it leaves the owner's host or lands in the public board store.
	req.Body = RedactCrossHostSend(req.Body, "peer", from, route.Participant)
	id := NewPostID()
	msg := RemoteMessage{
		ID: id, From: from, FromURN: fromURN, To: route.Participant,
		Topic: req.Topic, Body: req.Body, Session: route.Session,
	}
	if _, err := RemoteSend(msg); err != nil {
		return SendResult{}, fmt.Errorf("failed: relay did not accept the message for %s — nothing was posted: %w", route.Participant, err)
	}
	// The outbox copy. Its To is the remote address, so no local reader is
	// obliged by it; it is the record of what was sent, with the same ID the
	// recipient host will file it under.
	post := Post{ID: id, From: req.From, To: route.Participant, Topic: req.Topic, Body: req.Body}
	if req.sender != nil {
		post.From, post.Identity = req.sender.Name, req.sender.Identity
	}
	post.FromParty = SenderParty(post.From)
	seq, err := PostMessageSeq(post)
	if err != nil {
		return SendResult{}, fmt.Errorf("relay accepted %s (id %s) but the local outbox copy failed: %w", route.Participant, id, err)
	}
	d := Delivery{To: route.Participant, State: StateQueued, Reason: "relayed; delivered when the recipient host next reads its inbox",
		Warning: "the relay accepted the envelope for " + route.Participant + "; that is not proof the recipient host has read it",
		Hint:    remotePathHint(req.Body)}
	return SendResult{Seq: seq, ID: id, Kind: SendRemote, Label: route.Participant, Deliveries: []Delivery{d}}, nil
}

// resolveRemote consults the session roster after contact resolution.
// Other callers can use ResolveRemote to retain the reason for a miss.
func resolveRemote(target string) (RemoteRoute, bool, error) {
	route, err := ResolveRemote(target)
	if err == nil {
		return route, true, nil
	}
	if errors.Is(err, ErrRemoteAmbiguous) {
		return RemoteRoute{}, false, err
	}
	return RemoteRoute{}, false, nil
}
