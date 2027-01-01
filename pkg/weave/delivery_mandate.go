package weave

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/src/home"
	"github.com/qiangli/yoke/pkg/steward"
	"github.com/qiangli/yoke/pkg/team"
	todopkg "github.com/qiangli/yoke/pkg/todo"
	"github.com/spf13/cobra"
)

// Personal execution is a single use, owner-issued exception at a delivery
// boundary. It never substitutes for review, approval or a release decision.
type deliveryMandate struct {
	Sprint                                       int64
	Story, Role, Holder, Action, Scope, Revision string
	OwnerDecision                                string
	Issued                                       time.Time
}

var deliveryScope steward.ScopeProvider = steward.OSScope{}
var deliveryCaller = bus.ProveCaller
var deliveryConfirm = ask.OwnerYes

func (m deliveryMandate) file() string {
	key := team.ConversationKey(fmt.Sprintf("%d/%s/%s/%s", m.Sprint, m.Story, m.Role, m.Action))
	return filepath.Join(home.Home(), "team", "personal", key+".json")
}

// Read the committed snapshot without reacquiring a sprint lock held by
// claim, assignment or dispatch. A transfer or changed task invalidates a yes.
func (m deliveryMandate) revision() (string, error) {
	dir, err := sprintStoreDir()
	if err != nil {
		return "", err
	}
	q, err := loadWeaveQueue(dir)
	if err != nil {
		return "", err
	}
	s := findWeaveStory(q, m.Sprint)
	if s == nil || s.Column == "done" {
		return "", errors.New("choose an open sprint")
	}
	// Profiles can share a sprint board or be copied with timestamps
	// preserved. Bind a personal order to this profile and the OS-backed
	// machine/account identity, independent of user and host display names.
	scope, err := deliveryScope.Scope()
	if err != nil {
		return "", err
	}
	profile, err := filepath.Abs(home.Home())
	if err != nil {
		return "", err
	}
	stamp := fmt.Sprintf("%s/%q/%s/%s/%d/%s", scope.Digest(), profile, s.UUID, s.Owner, s.LeaseEpoch, s.Created)
	if m.Story != "" {
		root, it, err := resolveSprintStoryFor(s, "", m.Story)
		if err != nil {
			return "", err
		}
		if it.ID != m.Story || todopkg.IsClosed(it.Status) {
			return "", errors.New("choose an open story by its full ID")
		}
		path, err := filepath.Glob(filepath.Join(todopkg.RepoStore(root).Dir(), it.ID+"-*"))
		if err != nil || len(path) != 1 {
			return "", errors.New("cannot identify a unique story record")
		}
		info, err := os.Stat(path[0])
		if err != nil {
			return "", err
		}
		stamp += fmt.Sprintf("/%s/%d/%s/%s", root, info.ModTime().UnixNano(), it.Status, it.Assignee)
	}
	if m.Role == "assistant" {
		info, err := os.Stat(filepath.Join(home.Home(), "team", "roles.json"))
		if err == nil {
			stamp += fmt.Sprint("/", info.ModTime().UnixNano())
		} else if !os.IsNotExist(err) {
			return "", err
		}
	} else {
		dir, err := steward.DefaultDir()
		if err != nil {
			return "", err
		}
		authority, err := steward.PeekAuthority(dir)
		if err != nil {
			return "", err
		}
		stamp += fmt.Sprint("/", authority.Epoch)
	}
	return team.ConversationKey(stamp), nil
}

func (m deliveryMandate) change(op string) error {
	path := m.file()
	if op == "issue" {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
	}
	l, err := lockfile.Acquire(path+".lock", lockfile.Holder{Intent: "personal task " + op})
	if err != nil {
		return err
	}
	defer l.Release()
	if op == "cancel" {
		return os.Rename(path, path+".cancelled")
	}
	if op == "use" {
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var saved deliveryMandate
		if json.Unmarshal(b, &saved) != nil || saved.Sprint != m.Sprint || saved.Story != m.Story || saved.Role != m.Role || saved.Action != m.Action || saved.Holder != m.Holder || saved.OwnerDecision == "" || saved.Scope == "" || time.Since(saved.Issued) < 0 || time.Since(saved.Issued) > ask.OwnerYesFor {
			return errors.New("no current personal request")
		}
		m = saved
	}
	_, current := deliverySeat("role:" + m.Role)
	rev, err := m.revision()
	if err != nil {
		return err
	}
	if current != m.Holder || m.Revision != rev {
		return errors.New("the holder, sprint or story changed")
	}
	if op == "use" {
		return os.Rename(path, path+".used")
	}
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0600)
}

func checkDeliveryMandate(sprint int64, story, target, action string) error {
	label, holder := deliverySeat(target)
	if label == "" {
		return nil
	}
	m := deliveryMandate{Sprint: sprint, Story: story, Role: label, Holder: holder, Action: action}
	if holder != "" && m.change("use") == nil {
		return nil
	}
	return fmt.Errorf("the %s coordinates this work. Choose an independent delegate or report the blocker. Personal %s requires the owner's explicit request for this task (bashy sprint personal --help)", label, action)
}

func newSprintPersonalCmd() *cobra.Command {
	var m deliveryMandate
	var cancel bool
	cmd := &cobra.Command{Use: "personal SPRINT STORY", Short: "Record one explicit owner request for personal delivery by the assistant or steward", Long: `Use a full story ID, or - for a sprint management or reviewer appointment.
The owner issues this order personally or answers a separate owner-only question.
One use within 15 minutes. A handover or change to the task ends it earlier.
Use the same role and action with --cancel to withdraw an unused request.
Access, independent review and publication rules still apply.`, Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
		var err error
		var flags weaveOutputFlags
		m.Sprint, err = sprintArg(cmd, flags.mode(), "sprint personal", args[0])
		if err != nil {
			return err
		}
		if m.Role != "assistant" && m.Role != "steward" {
			return errors.New("choose --role assistant or steward")
		}
		if args[1] != "-" {
			m.Story = args[1]
		}
		switch m.Action {
		case "manage":
			if m.Story != "" {
				return errors.New("use - for the sprint appointment")
			}
		case "review":
		case "claim", "dispatch", "assign":
			if m.Story == "" {
				return errors.New("supply a story ID")
			}
		default:
			return errors.New("choose --action claim, assign, dispatch, manage or review")
		}
		m.Scope = strings.TrimSpace(m.Scope)
		if !cancel && (m.Scope == "" || len(m.Scope) > 240 || strings.ContainsAny(m.Scope, "\r\n")) {
			return errors.New("identify one task with --scope (one line, up to 240 bytes)")
		}
		_, m.Holder = deliverySeat("role:" + m.Role)
		if m.Holder == "" {
			return fmt.Errorf("the %s is vacant. Arrange a replacement", m.Role)
		}
		m.Revision, err = m.revision()
		if err != nil {
			return err
		}
		op := "issue"
		if cancel {
			op = "cancel"
		}
		title := fmt.Sprintf("%s one personal %s order for %s (%s) on sprint %d, story %s, scope %q?", op, m.Action, m.Role, m.Holder, m.Sprint, args[1], m.Scope)
		caller, proof := deliveryCaller()
		if proof == nil && caller.Person {
			m.OwnerDecision = "owner terminal"
		} else {
			m.OwnerDecision, err = deliveryConfirm(cmd.Context(), "sprint-personal-"+m.Revision, title, func(r ask.Request) { fmt.Fprintln(cmd.ErrOrStderr(), "Waiting for the owner on request", r.ID) })
			if err != nil {
				return err
			}
			if m.OwnerDecision == "" {
				return errors.New("the owner has not confirmed this request")
			}
		}
		m.Issued = time.Now().UTC()
		if err = m.change(op); err != nil {
			return err
		}
		fmt.Fprintln(cmd.OutOrStdout(), "Personal order recorded", op, m.Role, m.Action, args[1])
		return nil
	}}
	cmd.Flags().StringVar(&m.Role, "role", "", "current role")
	cmd.Flags().StringVar(&m.Action, "action", "", "one delivery operation")
	cmd.Flags().StringVar(&m.Scope, "scope", "", "exact task the owner wants this holder to perform personally")
	cmd.Flags().BoolVar(&cancel, "cancel", false, "withdraw this order")
	return cmd
}
