// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/team"
	"github.com/qiangli/yoke/pkg/weave"
)

// teamChainRow is one row of who reports to whom. The page draws it; the
// wording is the page's.
type teamChainRow struct {
	team.ReportLine
	CanChange bool `json:"can_change,omitempty"`
}

// teamRoleOption is one member in the list behind Change. Reason says in plain
// words why a member cannot be chosen; without one the member can be. Warning
// names work the member already has in hand so the confirmation can tell the
// owner before changing the role.
type teamRoleOption struct {
	Reuse   bool        `json:"reuse,omitempty"`
	Name    string      `json:"name"`
	Label   string      `json:"label"`
	Current bool        `json:"current,omitempty"`
	Reason  string      `json:"reason,omitempty"`
	Warning string      `json:"warning,omitempty"`
	Badge   *team.Badge `json:"badge,omitempty"`
}

var (
	teamReporting     = team.Reporting
	teamHandoffSprint = weave.HandoffFromConsole
	teamSprintReview  = weave.SprintReviewer
	teamChangeSteward = meet.ChangeSteward
)

// teamChain is who reports to whom for this reader. A phone reads the roles
// and names, never a sprint's title or a task, and changes nothing.
func teamChain(owner string, phone bool) ([]teamChainRow, error) {
	lines, err := teamReporting()
	if err != nil {
		return nil, err
	}
	rows := make([]teamChainRow, 0, len(lines))
	for _, l := range lines {
		row := teamChainRow{ReportLine: l}
		if l.Kind == "owner" {
			row.Name = owner
		}
		if phone {
			row.SprintTitle, row.Task = "", ""
		} else {
			row.CanChange = l.Kind == "assistant" || l.Kind == "steward" || l.Kind == "manager"
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// teamRoleOwner admits only the owner's own sign-in on this computer. The
// roles decide for the owner, so a phone that may start and stop members may
// not change them.
func (s *server) teamRoleOwner(w http.ResponseWriter, r *http.Request, write bool) (string, bool) {
	if _, paired := pairedDevice(r); paired {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "Change this on your computer."})
		return "", false
	}
	if !s.teamGate(w, r, write) {
		return "", false
	}
	owner, _ := s.boardAnswerer(r)
	if owner == "" {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "Change this on your computer."})
		return "", false
	}
	return owner, true
}

func teamRoleSprint(role string) (int64, bool) {
	raw, ok := strings.CutPrefix(role, "conductor:")
	n, err := strconv.ParseInt(raw, 10, 64)
	return n, ok && err == nil && n > 0
}

// teamRoleOptions lists every member for a role, with the reason beside each
// one who cannot take it. confirm is the number the person types first.
func (s *server) teamRoleOptions(r *http.Request, role string) (options []teamRoleOption, confirm string, err error) {
	rows, err := teamReporting()
	if err != nil {
		return nil, "", err
	}
	i := slices.IndexFunc(rows, func(l team.ReportLine) bool { return l.Role == role })
	if i < 0 {
		return nil, "", errTeamRoleGone
	}
	holder := rows[i].Member
	var sprintReviewer string
	sprint, isManager := teamRoleSprint(role)
	var steward meet.StewardStatus
	switch {
	case role == "assistant":
	case role == "steward":
		if meet.StewardHost == nil {
			return nil, "", errTeamNoSteward
		}
		if steward, err = meet.StewardHost.Status(r.Context()); err != nil {
			return nil, "", err
		}
		if want, _ := meet.StewardConfirm(steward); !steward.Running {
			confirm = want
		}
	case isManager:
		if _, sprintReviewer, err = teamSprintReview(sprint); err != nil {
			return nil, "", err
		}
	default:
		return nil, "", errTeamRoleGone
	}
	current, _, err := team.TeamMemberList()
	if err != nil {
		return nil, "", err
	}
	now := time.Now()
	seen := map[string]int{}
	for _, m := range current {
		if !m.Bench {
			continue
		}
		o := teamRoleOption{Name: m.Name, Label: m.Label, Current: m.Name == holder, Badge: team.MemberBadge(m, rows)}
		if role == "steward" && !steward.Running {
			o.Reuse = steward.ReusesSeat(m.Name)
			o.Current = false
		}
		if o.Label == "" {
			o.Label = m.Nick
		}
		if o.Label == "" {
			o.Label = m.Name
		}
		switch {
		case o.Current:
			o.Reason = "Has this role now."
		case role == "steward" && !steward.CanSteward(m.Name):
			o.Reason = stewardRefusal(steward, m.Name)
		case isManager && strings.EqualFold(m.Name, sprintReviewer):
			o.Reason = "Checks this sprint's work, so cannot also manage it."
		case role != "steward" && m.OneShot && bus.CheckRoleSession(m.Name) != nil:
			o.Reason = "This background task cannot take messages. Open a conversation with this member first."
		case isManager && m.State == "leased":
			o.Reason = busyManagerRefusal(m)
		case isManager && m.Turn.Active(now):
			o.Reason = "Stopped for now: the plan's limit is used up or the agent ran into a problem."
		}
		if o.Reason == "" && memberIsBusy(m) {
			o.Warning = busyMemberWarning(m)
		}
		// A member with several sessions has one row for each. One reason is
		// enough to refuse it.
		if at, ok := seen[m.Name]; ok {
			if options[at].Reason == "" {
				options[at].Reason = o.Reason
				if o.Reason != "" {
					options[at].Warning = ""
				} else if options[at].Warning == "" {
					options[at].Warning = o.Warning
				}
			}
			continue
		}
		seen[m.Name] = len(options)
		options = append(options, o)
	}
	return options, confirm, nil
}

func busyWorkLabel(m team.Member) string {
	if task := strings.TrimSpace(m.Task); task != "" && !strings.EqualFold(task, "Task unknown") {
		return task
	}
	if m.Sprint > 0 {
		return fmt.Sprintf("Sprint %d", m.Sprint)
	}
	return ""
}

func memberIsBusy(m team.Member) bool {
	if m.State == "leased" {
		return true
	}
	return m.Working() && m.Activity != "idle" && m.Activity != "free" && m.Activity != "stopped"
}

func busyManagerRefusal(m team.Member) string {
	reason := "Busy with other work"
	if work := busyWorkLabel(m); work != "" {
		reason += ": " + work
	}
	return reason + ". End its work under Members first, or wait until it finishes."
}

func busyMemberWarning(m team.Member) string {
	if work := busyWorkLabel(m); work != "" {
		return "Currently working on " + work + "."
	}
	return "Currently working on another task."
}

func stewardRefusal(st meet.StewardStatus, name string) string {
	switch {
	case st.Members[name] == meet.StewardMemberNotReady:
		return "Its tool is not installed on this computer."
	case st.Members[name] == meet.StewardMemberNoQuota:
		return "Its plan's limit is used up for now."
	case st.Members == nil:
		return "Cannot run as steward here."
	}
	return "Not strong enough to be the steward."
}

var (
	errTeamRoleGone  = errors.New("this role is no longer there")
	errTeamNoSteward = errors.New("this computer cannot run a steward")
)

// teamRoleError says in plain words what stopped a change. The full cause goes
// to the log, because it can name sessions and folders.
func teamRoleError(role, nick string, err error) (int, string) {
	log.Printf("webconsole: change of %s: %v", role, err)
	switch {
	case errors.Is(err, errTeamRoleGone):
		return http.StatusNotFound, "This role is no longer there. Reload the page."
	case errors.Is(err, errTeamNoSteward):
		return http.StatusServiceUnavailable, "This computer cannot run a steward."
	case errors.Is(err, meet.ErrAssistantAnswering):
		return http.StatusConflict, err.Error()
	case errors.Is(err, meet.ErrStewardConfirm):
		return http.StatusBadRequest, "Type the number shown to confirm. Nothing was changed."
	case errors.Is(err, weave.ErrCoordinatorManager):
		return http.StatusConflict, "The assistant and steward need your explicit personal request to manage a sprint. Choose another member or report the blocker."
	case errors.Is(err, weave.ErrSprintNoReviewer):
		return http.StatusConflict, "No independent reviewer is available. Enable a member from a different vendor at or above the manager’s level, then try again."
	case errors.Is(err, weave.ErrSprintReviewer):
		return http.StatusConflict, nick + " checks this sprint's work, so cannot also manage it."
	case errors.Is(err, weave.ErrSprintManagerChanged):
		return http.StatusConflict, "This sprint got another manager in the meantime. Reload the page."
	case errors.Is(err, weave.ErrSprintNoFolder):
		return http.StatusConflict, "This sprint's folder is missing, so a new manager cannot start."
	case strings.Contains(err.Error(), "already leased"):
		return http.StatusConflict, nick + " is busy with other work. End its work under Members first, or wait until it finishes."
	case strings.Contains(err.Error(), "unanswered message"):
		return http.StatusConflict, "The current manager has unread messages. Ask them to read those first, then try again."
	case strings.Contains(err.Error(), "capacity"):
		return http.StatusConflict, "There is no room for another running agent. Stop one, then try again."
	}
	if nick == "" {
		return http.StatusServiceUnavailable, "Could not load the choices right now."
	}
	return http.StatusConflict, "Could not give this role to " + nick + ". Nothing was changed."
}

func (s *server) handleTeamRoleOptions(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.teamRoleOwner(w, r, false); !ok {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	role := r.URL.Query().Get("role")
	options, confirm, err := s.teamRoleOptions(r, role)
	if err != nil {
		code, msg := teamRoleError(strconv.Quote(role), "", err)
		writeJSON(w, code, map[string]any{"ok": false, "error": msg})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "role": role, "options": options, "confirm": confirm})
}

func (s *server) handleTeamRoleChange(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.teamRoleOwner(w, r, true)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	var in struct{ Role, Name, Confirm string }
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, teamMaxBody))
	dec.DisallowUnknownFields()
	if dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF || in.Role == "" || in.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Could not read your choice."})
		return
	}
	refuse := func(nick string, err error) {
		code, msg := teamRoleError(strconv.Quote(in.Role), nick, err)
		writeJSON(w, code, map[string]any{"ok": false, "error": msg})
	}
	options, _, err := s.teamRoleOptions(r, in.Role)
	if err != nil {
		refuse("", err)
		return
	}
	i := slices.IndexFunc(options, func(o teamRoleOption) bool { return o.Name == in.Name })
	if i < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "That member is not on your team."})
		return
	}
	who := options[i]
	if who.Reason != "" {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": who.Label + ": " + who.Reason})
		return
	}
	var message string
	switch sprint, isManager := teamRoleSprint(in.Role); {
	case isManager:
		// A start outlives a closed page: half a handoff helps nobody.
		err = teamHandoffSprint(s.opts.Ctx, teamPoolOpen, owner, sprint, who.Name)
		message = fmt.Sprintf("%s takes over Sprint %d.", who.Label, sprint)
		if errors.Is(err, weave.ErrHandoffRecorded) {
			// The change stands, so it is reported and recorded as one.
			log.Printf("webconsole: change of %q: %v", in.Role, err)
			err = nil
			message = fmt.Sprintf("%s is now the manager of Sprint %d but did not get the message about it. Open their chat and ask them to read the sprint.", who.Label, sprint)
		}
	case in.Role == "steward":
		var how string
		how, err = teamChangeSteward(s.opts.Ctx, owner, who.Name, in.Confirm)
		message = who.Label + " starts as steward. This can take a minute."
		if how == "handover" {
			message = who.Label + " becomes steward when the current one has written its notes. This can take a few minutes."
		}
	default:
		_, err = meet.AssignTodayAssistant(owner, who.Name)
		message = who.Label + " is now your personal assistant."
	}
	if err != nil {
		refuse(who.Label, err)
		return
	}
	auditPairEvent("team.role.change", map[string]string{"by": owner, "role": in.Role, "member": who.Name})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "role": in.Role, "name": who.Name, "message": message})
}
