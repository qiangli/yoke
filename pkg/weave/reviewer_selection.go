package weave

import (
	"fmt"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/ladder"
	"github.com/qiangli/yoke/pkg/team"
)

// The handoff names a contact for a new manager's work. Each submission
// still needs a separate verdict qualified against its actual author.
var managerReviewRoster = func() ([]ladder.Entrant, error) {
	events, err := sprintAssignReadEvents()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	pool, _, err := seatPool("", events, now)
	if err != nil {
		return nil, err
	}
	rows, err := team.PeekMembers()
	if err != nil {
		return nil, err
	}
	enabled, busy := map[string]bool{}, map[string]bool{}
	for _, m := range rows {
		enabled[m.Name] = enabled[m.Name] || m.Bench
		if m.State == "leased" || m.OneShot || m.Activity == "working" || m.Turn.Active(now) {
			busy[m.Name] = true
		}
	}
	cat := fleetCatalog()
	for i, e := range pool {
		a, ok := cat.Agent(e.Agent)
		pool[i].Free = e.Free && enabled[e.Agent] && !busy[e.Agent] && ok && !a.IsRetired() && cat.AgentActive(a)
	}
	return pool, nil
}

func reviewMember(name string) string {
	name = strings.TrimPrefix(strings.TrimSpace(name), "member:")
	name = sprintReviewerHolder(name)
	if a, ok := fleetCatalog().Agent(name); ok {
		return a.Name
	}
	return name
}

func selectManagerReviewer(manager, previous string, pool []ladder.Entrant) (string, error) {
	manager = reviewMember(manager)
	last := reviewMember(previous)
	if last != "" && fleet.SameMember(last, manager) {
		return "", ErrSprintReviewer
	}
	author := rosterEntry(manager, pool)
	if author.Vendor == "" || author.Band <= 0 {
		return "", ErrSprintNoReviewer
	}
	var eligible []ladder.Entrant
	for _, e := range pool {
		if !independentReviewer(author, e) {
			continue
		}
		if role, _ := deliverySeat(e.Agent); role != "" {
			continue
		}
		if strings.EqualFold(e.Agent, last) {
			return e.Agent, nil
		}
		eligible = append(eligible, e)
	}
	choices := seatPanel(eligible, 1, author.Vendor)
	if len(choices) == 0 {
		return "", ErrSprintNoReviewer
	}
	return choices[0].Agent, nil
}

func rosterEntry(manager string, pool []ladder.Entrant) ladder.Entrant {
	for _, e := range pool {
		if strings.EqualFold(e.Agent, manager) {
			return e
		}
	}
	return ladder.Entrant{}
}

func independentReviewer(author, reviewer ladder.Entrant) bool {
	return author.Vendor != "" && author.Band > 0 && reviewer.Free && reviewer.Vendor != "" &&
		!strings.EqualFold(reviewer.Vendor, author.Vendor) && reviewer.Band >= author.Band &&
		!fleet.SameMember(reviewer.Agent, author.Agent)
}

// Capture the protected assignments before launch. A new manager session
// may take time to start, during which a member could change roles.
type handoffRole struct{ label, holder string }

func handoffRoleOf(name string) handoffRole {
	label, holder := deliverySeat(name)
	return handoffRole{label, holder}
}

// A role on an old card is not a personal request. A named exception
// still has to qualify against a known manager, before either can start.
func checkHandoffReviewer(id int64, manager, reviewer, previous string, console bool) error {
	name := reviewMember(reviewer)
	if reviewer == "" {
		name = reviewMember(previous)
	}
	// A handback to an existing reviewer names no new reviewer.
	if reviewer != "" && fleet.SameMember(manager, name) {
		return fmt.Errorf("%w. Choose distinct worker and reviewer seats", ErrSprintReviewer)
	}
	if !console && reviewer != "" && previous != "" && !strings.EqualFold(previous, reviewer) {
		if role, _ := deliverySeat(reviewMember(previous)); role == "" {
			return fmt.Errorf("reviewer already set to %s", previous)
		}
	}
	if role, _ := deliverySeat(name); role != "" {
		if reviewer == "" && !console {
			return fmt.Errorf("the saved reviewer now coordinates work as %s. Pass --reviewer NAME with an independent member from another vendor at the required level", role)
		}
		if console {
			return ErrSprintNoReviewer
		}
		pool, err := managerReviewRoster()
		if err != nil {
			return err
		}
		if !independentReviewer(rosterEntry(manager, pool), rosterEntry(name, pool)) {
			return ErrSprintNoReviewer
		}
		return checkDeliveryMandate(id, "", name, "review")
	}
	return nil
}
