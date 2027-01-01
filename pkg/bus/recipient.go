// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package bus

// ONE recipient resolver for every sender (mb send, ping, Meet DM and
// directed posts).
//
// A human types a NAME; a name is held, released and re-issued, so it is never
// what a queued message is addressed to. Resolution happens exactly once, at
// send time, BEFORE anything is appended, and what is stored is the identity it
// resolved to:
//
//	instance   its UUID address (instance/<uuid>) — a retired Esme-2 never
//	           receives, or hands its mail to, whoever holds the label next
//	role       the role address (conductor:22, steward) — the seat, so mail
//	           survives a holder handoff; the holder is decided at READ time
//	agent/...  the legacy roster, reader and principal ladder, unchanged
//
// A UUID is identity, not authentication and not a route: nothing here proves
// who is reading, and delivery still rides the existing board and relay.

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/room"
)

// TargetInstance is a personal recipient resolved to one conversation's UUID.
const TargetInstance = "instance"

// Party is a fixed snapshot of an identity as it was when a post was written:
// the UUID that is the identity plus the display and family binding it ran as.
// It is additive provenance — a later label reuse or catalog edit cannot
// change what an old post says it was sent to or from.
type Party struct {
	UUID     string   `json:"uuid"`
	Label    string   `json:"label,omitempty"`
	FamilyID string   `json:"family_id,omitempty"`
	Family   string   `json:"family,omitempty"`
	Policy   string   `json:"policy,omitempty"`
	Bindings []string `json:"bindings,omitempty"`
	// Selected is the binding a SENDER ran as, from the frozen set. Empty for a
	// recipient, and for a sender that did not say.
	Selected string `json:"selected,omitempty"`
}

// SelectedBindingEnv is the binding the launcher exported for this session. It is validated against the instance's frozen set.
const SelectedBindingEnv = "BASHY_AGENT_BINDING"

func partyOf(i fleet.Instance) *Party {
	return &Party{
		UUID: i.UUID, Label: i.Label, FamilyID: i.FamilyID, Family: i.Family, Policy: i.Policy,
		Bindings: append([]string(nil), i.Bindings...),
	}
}

// Recipient is a resolved send target.
type Recipient struct {
	// Addr is what Post.To stores.
	Addr string
	// Kind is a Target* constant.
	Kind string
	// Label is the addressee as the sender should see it.
	Label string
	// Party snapshots an instance recipient; nil for every other kind.
	Party *Party
	// Contact names a cached profile and its published seat.
	Contact *book.Recipient
	// RoleHolder and RoleHolderInstance name the current occupant of a
	// TargetRole seat at send time so deliverDirect steers and checks its
	// cursor while Addr keeps the durable seat topic.
	RoleHolder         string
	RoleHolderInstance string
	// HuntGroup marks a main-line NAME address whose messages wait when no
	// instance is live and are claimed atomically once by the first live
	// instance on that line.
	HuntGroup bool
	// Warning is a caveat known at resolve time, e.g. a vacant seat.
	Warning string
}

// Reasons a recipient fails to resolve. All are definitive except
// ReasonUnresolved, which a caller may still try on the cross-host relay or,
// in Meet, on the legacy roster. An unreadable instance store and a UUID with
// no record are definitive: a failure validating a local instance must never
// degrade into a remote or legacy name guess.
const (
	ReasonUnresolved = "recipient-unknown"
	ReasonAmbiguous  = "ambiguous"
	ReasonRetired    = "retired"
	ReasonRole       = "role"
	ReasonUnknownID  = "unknown-instance"
	ReasonStore      = "store"
)

// RecipientError is a refusal that wrote nothing.
type RecipientError struct {
	Reason string
	Target string
	Next   string
	msg    string
}

func (e *RecipientError) Error() string { return e.msg }

// Refusal reports whether err is a RecipientError that no other route can fix.
func Refusal(err error) bool {
	var re *RecipientError
	return errors.As(err, &re) && re.Reason != ReasonUnresolved
}

// LegacyName reports a failure that means only "no instance or role by this
// name": the one case where a genuinely legacy person, reader or agent name may
// still be tried by a caller with its own compatibility roster.
func LegacyName(err error) bool {
	var re *RecipientError
	return errors.As(err, &re) && re.Reason == ReasonUnresolved
}

func storeError(err error) error {
	return &RecipientError{Reason: ReasonStore, msg: fmt.Sprintf(
		"failed: instance store unreadable (%v) — the recipient cannot be validated, so nothing was posted\n"+
			"  check the instance records: bashy instance list", err)}
}

// InstanceStoreFn opens the instance store; a var so tests can pin it.
var InstanceStoreFn = func() *fleet.InstanceStore { return fleet.NewInstanceStore("") }

// CheckRecipientStore verifies that a caller can safely resolve a name from
// its own roster. An unreadable instance store must fail closed.
func CheckRecipientStore() error {
	if _, err := InstanceStoreFn().List(); err != nil {
		return storeError(err)
	}
	return nil
}

// ExplicitInstanceID extracts a UUID from the spellings that can only mean an
// instance: a bare UUID, instance/<uuid>, instance:<uuid> or dhnt:agent/<uuid>.
func ExplicitInstanceID(s string) (string, bool) {
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), "@"))
	for _, p := range []string{fleet.InstanceAddressPrefix, "instance:", "dhnt:agent/"} {
		if rest, ok := strings.CutPrefix(s, p); ok {
			s = rest
			break
		}
	}
	id, err := fleet.ParseInstanceUUID(s)
	return id, err == nil
}

// SenderParty snapshots the sender when it is an instance; nil otherwise.
//
// The sender is an instance when it SPELLS a UUID, or when the session's own
// ambient instance (BASHY_PRINCIPAL / BASHY_INSTANCE) is the one speaking: from
// is empty or is that instance's label or handle. An explicit --as naming
// somebody else never inherits the ambient identity. The record is read once,
// now, so a later label reuse or catalog edit cannot rewrite who sent an old
// post.
func SenderParty(from string) *Party {
	store := InstanceStoreFn()
	var inst fleet.Instance
	if id, ok := ExplicitInstanceID(from); ok {
		got, err := store.Get(id)
		if err != nil {
			return nil
		}
		inst = got
	} else {
		id, ok := principal.SelfInstanceUUID()
		if !ok {
			return nil
		}
		got, err := store.Get(id)
		if err != nil {
			return nil
		}
		f := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(from), "@"))
		if f != "" && !strings.EqualFold(f, strings.TrimSpace(got.Label)) && !strings.EqualFold(f, strings.TrimSpace(got.Handle)) {
			return nil
		}
		inst = got
	}
	if inst.UUID == "" && strings.TrimSpace(from) != "" {
		f := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(from), "@"))
		if found, ok, err := ResolveLiveInstanceByLabel(f); err == nil && ok {
			inst = found
		} else {
			return nil
		}
	}
	if inst.UUID == "" {
		return nil
	}
	p := partyOf(inst)
	if want := strings.TrimSpace(os.Getenv(SelectedBindingEnv)); want != "" {
		if sel, err := inst.Select(want); err == nil {
			p.Selected = sel
		}
	}
	return p
}

// RecipientRoster looks up established names in a caller's existing roster.
type RecipientRoster func(name string) (addr string, found bool)

// ResolveRecipient resolves what a sender typed to the identity a post is
// addressed to. It never writes. Errors are *RecipientError with choices.
func ResolveRecipient(target string, rosters ...RecipientRoster) (Recipient, error) {
	t := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(target), "@"))
	if name, ok := LocalSeatAddress(t); ok {
		if rec, err := resolveContact(t); err != nil || rec.Kind != "" {
			return rec, err
		}
		t = name
	}
	if t == "" {
		return Recipient{}, unresolvedTargetError(t)
	}
	if id, ok := ExplicitInstanceID(t); ok {
		return recipientForUUID(t, id)
	}
	if rr, ok := resolveRoleRecipient(t); ok {
		return rr, nil
	}
	store := InstanceStoreFn()
	all, lerr := store.List()
	if lerr != nil {
		return Recipient{}, storeError(lerr)
	}
	if _, _, isExt := ParseExtensionLabel(t); isExt {
		if inst, found, err := resolveExactInstanceName(t, all); err != nil {
			return Recipient{}, err
		} else if found {
			return instanceRecipient(inst), nil
		}
		return Recipient{}, unresolvedTargetError(t)
	}
	if rec, isHunt := resolveMainLineRecipient(t, all); isHunt {
		return rec, nil
	}
	if rec, found, err := managedRecipient(t, all); found || err != nil {
		return rec, err
	}
	if inst, found, err := resolveInstanceName(t, all); err != nil {
		return Recipient{}, err
	} else if found {
		return instanceRecipient(inst), nil
	}
	if name, isAgent := resolveAgentName(t); isAgent {
		return Recipient{Addr: name, Kind: TargetAgent, Label: name}, nil
	}
	// An email-shaped name can also be a board cursor or a relay address.
	// Look for the actual contact before trusting either of those spellings.
	email := book.Email(t) != ""
	if email {
		if rec, err := resolveContact(t); err != nil || rec.Kind != "" {
			return rec, err
		}
	}
	if _, has := CursorSeq(t); has {
		return Recipient{Addr: t, Kind: TargetReader, Label: t}, nil
	}
	if addr, kind, ok := resolvePrincipalTarget(t); ok {
		return Recipient{Addr: addr, Kind: kind, Label: addr}, nil
	}
	if err := roleReferenceError(t); err != nil {
		return Recipient{}, err
	}
	for _, roster := range rosters {
		if name, ok := roster(t); ok {
			return Recipient{Addr: name, Kind: TargetAgent, Label: name}, nil
		}
	}
	if !email {
		if rec, err := resolveContact(t); err != nil || rec.Kind != "" {
			return rec, err
		}
	}
	return Recipient{}, unresolvedTargetError(t)
}

func instanceRecipient(i fleet.Instance) Recipient {
	return Recipient{Addr: i.MailAddress(), Kind: TargetInstance, Label: instanceLabel(i), Party: partyOf(i)}
}

func instanceLabel(i fleet.Instance) string {
	if l := strings.TrimSpace(i.Label); l != "" {
		return l
	}
	return i.UUID
}

func recipientForUUID(typed, id string) (Recipient, error) {
	inst, err := InstanceStoreFn().Get(id)
	if err != nil {
		if errors.Is(err, fleet.ErrInstanceUnknown) {
			if strings.EqualFold(typed, id) {
				cached, loadErr := book.Load("", "")
				if view, ok := cached.Cards[typed]; loadErr == nil && ok && strings.TrimSpace(view.Card.DisplayName) == "" {
					return Recipient{}, namelessContactError(typed)
				}
			}
			return Recipient{}, &RecipientError{Reason: ReasonUnknownID, Target: typed, msg: fmt.Sprintf(
				"failed: %q names no instance record on this host — a UUID is identity, not a route, so it was not tried as a name or sent to the relay; nothing was posted\n"+
					"  list live instances: bashy instance list", typed)}
		}
		return Recipient{}, storeError(err)
	}
	if !inst.Active() {
		return Recipient{}, retiredError(typed, inst, nil)
	}
	return instanceRecipient(inst), nil
}

// ResolveLiveInstanceByLabel resolves an active instance by exact Label or Handle
// match. Unlike resolveInstanceName it never falls back to family matching.
func ResolveLiveInstanceByLabel(label string) (fleet.Instance, bool, error) {
	all, err := InstanceStoreFn().List()
	if err != nil {
		return fleet.Instance{}, false, storeError(err)
	}
	return resolveExactInstanceName(label, all)
}

func resolveExactInstanceName(name string, all []fleet.Instance) (fleet.Instance, bool, error) {
	want := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(name), "@")))
	var live, gone []fleet.Instance
	for _, i := range all {
		if strings.ToLower(strings.TrimSpace(i.Label)) != want && strings.ToLower(strings.TrimSpace(i.Handle)) != want {
			continue
		}
		if i.Active() {
			live = append(live, i)
		} else {
			gone = append(gone, i)
		}
	}
	if len(live) == 1 {
		return live[0], true, nil
	}
	if len(live) > 1 {
		return fleet.Instance{}, false, ambiguousError(name, live)
	}
	if len(gone) > 0 {
		sort.SliceStable(gone, func(a, b int) bool { return gone[a].Retired > gone[b].Retired })
		return fleet.Instance{}, false, retiredError(name, gone[0], all)
	}
	return fleet.Instance{}, false, nil
}

func resolveMainLineRecipient(name string, all []fleet.Instance) (Recipient, bool) {
	t := strings.TrimSpace(name)
	if t == "" {
		return Recipient{}, false
	}
	if hasNonLineFamilyAmbiguity(t, all) {
		return Recipient{}, false
	}
	canon, isAgent := resolveAgentName(t)
	isTool := IsMainLineTool != nil && IsMainLineTool(t)
	hasPlus := hasPlusExtensions(t, all)
	if !hasPlus && !isTool {
		return Recipient{}, false
	}
	if isTool && !hasPlus {
		// Preserve direct/ambiguous resolution when live family instances use
		// distinct non-line labels (e.g. Esme on family claude-opus5.5).
		want := strings.ToLower(t)
		canonLow := strings.ToLower(canon)
		for _, i := range all {
			if !i.Active() {
				continue
			}
			f := strings.ToLower(strings.TrimSpace(i.Family))
			if (f != "" && (f == want || f == canonLow)) && !instanceBelongsToLine(i, t) {
				return Recipient{}, false
			}
		}
	}
	addr := t
	if isAgent && canon != "" {
		addr = canon
	}
	return Recipient{Addr: addr, Kind: TargetAgent, Label: addr, HuntGroup: true}, true
}

// resolveInstanceName places a human name among the instance records.
//
// Order is the safety argument: a LIVE label/handle wins; otherwise a name that
// only RETIRED instances ever held fails as retired (never falling through to
// the legacy roster or a stale reader cursor, which would resurrect the label);
// otherwise a family name selects its instance only when exactly one is live.
func resolveInstanceName(name string, all []fleet.Instance) (fleet.Instance, bool, error) {
	want := strings.ToLower(strings.TrimSpace(name))
	var live, gone []fleet.Instance
	for _, i := range all {
		if strings.ToLower(strings.TrimSpace(i.Label)) != want && strings.ToLower(strings.TrimSpace(i.Handle)) != want {
			continue
		}
		if i.Active() {
			live = append(live, i)
		} else {
			gone = append(gone, i)
		}
	}
	if len(live) == 1 {
		return live[0], true, nil
	}
	if len(live) > 1 {
		return fleet.Instance{}, false, ambiguousError(name, live)
	}
	if len(gone) > 0 {
		sort.SliceStable(gone, func(a, b int) bool { return gone[a].Retired > gone[b].Retired })
		return fleet.Instance{}, false, retiredError(name, gone[0], all)
	}
	canon := strings.ToLower(resolveBoardName(name))
	var fam []fleet.Instance
	for _, i := range all {
		if !i.Active() {
			continue
		}
		f := strings.ToLower(strings.TrimSpace(i.Family))
		if (f != "" && (f == want || f == canon)) || strings.EqualFold(i.FamilyID, name) {
			fam = append(fam, i)
		}
	}
	switch len(fam) {
	case 0:
		return fleet.Instance{}, false, nil
	case 1:
		return fam[0], true, nil
	}
	return fleet.Instance{}, false, ambiguousError(name, fam)
}

func listInstances(is []fleet.Instance) string {
	byInst := map[string][]string{}
	if HostRoles != nil {
		for _, r := range HostRoles() {
			label := strings.TrimSpace(r.Label)
			if label == "" {
				continue
			}
			for _, raw := range []string{r.HolderInstance, r.Holder} {
				if id, ok := ExplicitInstanceID(raw); ok {
					key := strings.ToLower(id)
					if !containsFold(byInst[key], label) {
						byInst[key] = append(byInst[key], label)
					}
				}
			}
		}
	}
	var b strings.Builder
	for _, i := range is {
		seats := byInst[strings.ToLower(i.UUID)]
		sort.Strings(seats)
		suffix := ""
		if len(seats) > 0 {
			suffix = "  [seat: " + strings.Join(seats, ", ") + "]"
		}
		fmt.Fprintf(&b, "\n    %s  %s  (%s)%s", i.UUID, instanceLabel(i), i.Family, suffix)
	}
	return b.String()
}

func containsFold(ss []string, want string) bool {
	for _, s := range ss {
		if strings.EqualFold(s, want) {
			return true
		}
	}
	return false
}

func heldSeatsForAmbiguousTarget(name string, is []fleet.Instance) []string {
	if HostRoles == nil {
		return nil
	}
	candidates := []string{strings.TrimSpace(name)}
	if canon := strings.TrimSpace(resolveBoardName(name)); canon != "" && !containsFold(candidates, canon) {
		candidates = append(candidates, canon)
	}
	for _, i := range is {
		if f := strings.TrimSpace(i.Family); f != "" && !containsFold(candidates, f) {
			candidates = append(candidates, f)
		}
		if i.UUID != "" && !containsFold(candidates, i.UUID) {
			candidates = append(candidates, i.UUID)
		}
	}
	var seats []string
	for _, c := range candidates {
		for _, s := range SenderSeats(c) {
			if !containsFold(seats, s) {
				seats = append(seats, s)
			}
		}
	}
	sort.Strings(seats)
	return seats
}

func ambiguousError(name string, is []fleet.Instance) error {
	seatHint := ""
	if seats := heldSeatsForAmbiguousTarget(name, is); len(seats) > 0 {
		seatHint = fmt.Sprintf("\n  or address a role seat it holds: bashy mb send %s \"...\" (held seats: %s)",
			seats[0], strings.Join(seats, ", "))
	}
	return &RecipientError{Reason: ReasonAmbiguous, Target: name, msg: fmt.Sprintf(
		"failed: %q matches %d live instances — a family or shared name is not a personal mailbox, and no instance was guessed; nothing was posted%s\n"+
			"  address one by label or UUID: bashy mb send <uuid> \"...\"%s\n"+
			"  or reach the whole family as a selector: bashy mb send --family <name> \"...\"",
		strings.TrimSpace(name), len(is), listInstances(is), seatHint)}
}

func retiredError(typed string, gone fleet.Instance, all []fleet.Instance) error {
	msg := fmt.Sprintf("failed: %q is the retired instance %s (%s, retired %s) — retired recipients receive no new mail; nothing was posted",
		strings.TrimSpace(typed), gone.UUID, instanceLabel(gone), gone.Retired)
	if gone.MailArchive != "" {
		msg += "\n  its archived mail: " + gone.MailArchive
	}
	var live []fleet.Instance
	for _, i := range all {
		if i.Active() && i.FamilyID == gone.FamilyID {
			live = append(live, i)
		}
	}
	if len(live) > 0 {
		msg += "\n  live instances of the same family (address one explicitly; the label was not redirected):" + listInstances(live)
	}
	return &RecipientError{Reason: ReasonRetired, Target: typed, msg: msg}
}

var roleLike = regexp.MustCompile(`^([a-z][a-z-]*):[A-Za-z0-9._-]+$`)

// roleReferenceError rejects an invalid role address by name. A role address
// (conductor:316) is a seat reference, never an agent name or a tool:model
// binding, so one that names no existing seat fails rather than posting.
func roleReferenceError(t string) error {
	m := roleLike.FindStringSubmatch(strings.ToLower(t))
	if m == nil {
		return nil
	}
	var seats []string
	known := map[string]bool{"conductor": true, "deputy": true, "steward": true}
	if HostRoles != nil {
		for _, r := range HostRoles() {
			if p, _, ok := strings.Cut(strings.ToLower(r.Label), ":"); ok {
				known[p] = true
				if p == m[1] {
					seats = append(seats, r.Label)
				}
			}
		}
	}
	if !known[m[1]] {
		return nil
	}
	msg := fmt.Sprintf("failed: %q is not an existing %s role address on this host — nothing was posted", t, m[1])
	if len(seats) > 0 {
		msg += "\n  existing: " + strings.Join(seats, ", ")
	}
	return &RecipientError{Reason: ReasonRole, Target: t, msg: msg}
}

// A managed launch reads the subscriber's name, while its room ID is
// punctuation-normalized. Require both the original name and BindInstance.
// Merely converting a dot to a dash could target a different agent.
func managedReader(c room.Card, name string) bool {
	if (c.Mode != "foreman" && c.Mode != "steward") || !strings.EqualFold(c.Nick, name) || c.CtlSock == "" {
		return false
	}
	sub, err := LoadSubscription(c.Nick)
	return err == nil && sub.Instance == c.ID
}

func managedRecipient(name string, all []fleet.Instance) (Recipient, bool, error) {
	canon, ok := resolveAgentName(name)
	if !ok {
		canon = name
	}
	cards, err := room.PeekMembers()
	if err != nil {
		return Recipient{}, false, nil
	}
	var reader string
	for _, c := range cards {
		if managedReader(c, canon) {
			reader = c.Nick
			break
		}
	}
	if reader == "" {
		return Recipient{}, false, nil
	}
	for _, i := range all {
		if !strings.EqualFold(i.Family, canon) && !strings.EqualFold(i.Family, name) && !strings.EqualFold(i.FamilyID, name) {
			// An explicit label or handle of a different family still wins.
			if strings.EqualFold(i.Label, name) || strings.EqualFold(i.Handle, name) {
				return Recipient{}, false, nil
			}
			continue
		}
		if !i.Active() {
			continue
		}
		for _, c := range cards {
			id, _ := ExplicitInstanceID(c.Principal)
			if id == i.UUID || c.ID == i.ClaimID() || c.Instance == i.UUID {
				return Recipient{}, false, &RecipientError{Reason: ReasonAmbiguous, Target: name, msg: fmt.Sprintf("failed: %q has both a running named session and a live window %s. Choose a window by UUID. Nothing was posted", name, i.UUID)}
			}
		}
	}
	return Recipient{Addr: reader, Kind: TargetAgent, Label: reader}, true, nil
}
