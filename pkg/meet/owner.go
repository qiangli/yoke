// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

package meet

import (
	"context"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/social"
)

// roomView is the room state AS A READER SEES IT — the stored State plus the
// two things a reader cannot derive for itself.
//
// It is a PROJECTION and never a stored shape. State is persisted with
// json.MarshalIndent, so a resolved holder written onto State would be written
// to disk, and a copied holder is exactly what State.DefaultTo exists to
// prevent: the address is the seat, the holder is decided every time somebody
// reads it, and a handover re-targets mail already in flight. Resolving here —
// at the moment the state is sent — keeps that property while still letting a
// browser say who is accountable right now.
type roomView struct {
	*State
	MemberLabels map[string]string `json:"member_labels,omitempty"`
	HumanProfile string            `json:"human_profile,omitempty"`
	HumanDisplay string            `json:"human_display,omitempty"`
	// Owner is the seat accountable for this room, resolved to a name.
	Owner string `json:"owner,omitempty"`
	// OwnerTitle is what that owner is CALLED here: "project manager" in a
	// sprint's room, "facilitator" in an ordinary meeting. The words come from
	// role.Title so meet, sprint and todo cannot drift on how an owner is named.
	OwnerTitle string `json:"owner_title,omitempty"`
}

// viewOf projects a room for a reader. A nil state projects to nil so a caller
// can hand it straight to writeJSON.
func viewOf(st *State) any {
	if st == nil {
		return nil
	}
	owner, title := ownerOf(st)
	stateCopy := *st
	if stateCopy.Participants == nil {
		stateCopy.Participants = []string{}
	}
	view := roomView{State: &stateCopy, Owner: owner, OwnerTitle: title}
	cat := fleet.New()
	view.MemberLabels = map[string]string{}
	for _, name := range append(append([]string{}, st.Participants...), st.Chair, st.Secretary, owner) {
		if name == "" {
			continue
		}
		if a, ok := cat.Agent(name); ok {
			label := fleet.DisplayMember(cat, name, "")
			for _, alias := range append([]string{name, a.Name, a.ID}, a.Previous...) {
				view.MemberLabels[alias] = label
			}
		} else if label := fleet.DisplayMember(cat, name, ""); label != name {
			view.MemberLabels[name] = label
		}
	}
	person, ok := cat.Person(st.Human)
	if ok {
		view.HumanDisplay = person.Display
	}
	// Resolve only the paired owner's public label, never a different
	// organizer's. A disconnected profile must not block room replay.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	profile, err := bus.PairedSeatProfile(ctx)
	if err == nil && profile.ID != "" && (st.Human == humanName() || st.Human == profile.ID ||
		(profile.Email != "" && (strings.EqualFold(st.Human, profile.Email) || ok && strings.EqualFold(person.Email, profile.Email)))) {
		view.HumanProfile = profile.ID
		if name := strings.TrimSpace(profile.Cards[social.PublicAudience].DisplayName); name != "" {
			view.HumanDisplay = name
		}
	}
	return view
}

// ownerOf answers "who is accountable for this room, and what are they called".
//
// Two sources, in precedence order, and the order is the point:
//
//   - DefaultTo names the SEAT this room advertises for — `conductor:99` for a
//     sprint's room. That seat outranks the facilitator because it is what the
//     room is FOR: unaddressed mail already lands there, so a reader who is
//     shown anyone else is being pointed at the wrong person.
//   - Chair is the meeting's facilitator, which is what `--owner` sets on an
//     ordinary meeting ("ONE FLAG, DOMAIN TITLES").
//
// A seat with no holder returns an empty name and a non-empty title: the room
// still HAS a project manager's seat, it is just vacant, and saying so is more
// honest than naming the facilitator instead.
func ownerOf(st *State) (name, title string) {
	if label := strings.TrimSpace(st.DefaultTo); label != "" {
		holder, _ := bus.RoleHolderFor(label)
		return canonAgent(strings.TrimSpace(holder)), titleForRoleLabel(label)
	}
	if chair := strings.TrimSpace(st.Chair); chair != "" {
		return chair, string(role.Facilitator)
	}
	return "", ""
}

// titleForRoleLabel names the seat a role label addresses.
//
// A conductor label is a SPRINT's seat, and the domain's word for that owner is
// "project manager" — not "conductor", which is the internal kind. Anything
// else keeps its own label ("steward"), because inventing a title for a seat
// this package does not own would be a guess presented as a fact.
func titleForRoleLabel(label string) string {
	kind := label
	if i := strings.IndexByte(label, ':'); i > 0 {
		kind = label[:i]
	}
	if strings.EqualFold(kind, string(role.Conductor)) {
		return string(role.ProjectManager)
	}
	return strings.ToLower(strings.TrimSpace(kind))
}
