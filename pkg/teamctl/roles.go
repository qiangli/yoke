package teamctl

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/resources"
	"github.com/qiangli/yoke/pkg/team"
	"github.com/qiangli/yoke/pkg/weave"
	"github.com/spf13/cobra"
)

var listMembers = team.TeamMemberList
var editMembership = func(ctx context.Context, verb, name string) error {
	pool, err := resources.OpenAgentPool(ctx)
	if err != nil {
		return err
	}
	if verb == "add" {
		_, err = pool.Bind(ctx, name)
	} else {
		_, err = pool.Unbind(ctx, name)
	}
	return err
}

// A question can stay open for a day. Check eligibility before asking
// and again immediately before the change, without holding a pool lock.
func approveChange(cmd *cobra.Command, action, question, name, confirm string) error {
	caller, err := proveCaller()
	if err != nil {
		return err
	}
	if !caller.Person {
		if _, ok := mayOrder(caller); !ok {
			return errors.New("ask your supervisor or the personal assistant to request this change")
		}
	}
	check := func() error {
		members, available, err := listMembers()
		if err != nil {
			return err
		}
		found := false
		for _, m := range members {
			if m.Name != name {
				continue
			}
			found = found || m.Bench
			if strings.HasPrefix(action, "conductor:") && (m.State == "leased" || m.Turn.Active(time.Now())) {
				return errors.New("that member is busy or stopped for now")
			}
		}
		if action == "member add" {
			if found || !slices.ContainsFunc(available, func(a team.AssistantCandidate) bool { return a.Name == name }) {
				return errors.New("that member is unavailable to add")
			}
			return nil
		}
		if !found || name == "" {
			return errors.New("choose a current team member with bashy team show")
		}
		if action == "steward" {
			if meet.StewardHost == nil {
				return errors.New("this host cannot run a steward")
			}
			st, err := meet.StewardHost.Status(cmd.Context())
			if err != nil {
				return err
			}
			if !st.CanSteward(name) {
				return fmt.Errorf("%s cannot be the steward here", name)
			}
			if st.Running && strings.EqualFold(st.Agent, name) {
				return errors.New("this member is already steward")
			}
			if n, _ := meet.StewardConfirm(st); !st.Running && !st.ReusesSeat(name) && strings.TrimSpace(confirm) != n {
				return fmt.Errorf("confirm starting %s by adding --confirm %s", name, n)
			}
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	verb := action
	if !strings.HasPrefix(action, "member ") {
		verb = "assign " + action + " --to"
	}
	if err := new(order).allow(cmd, verb+" "+name, question); err != nil {
		return err
	}
	return check()
}

func memberCmd() *cobra.Command {
	root := &cobra.Command{Use: "member", Short: "Add or remove a member of this team"}
	for _, verb := range []string{"add", "rm"} {
		root.AddCommand(&cobra.Command{Use: verb + " NAME", Args: cobra.ExactArgs(1), SilenceUsage: true, RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			question := "Add " + name + " to the team?"
			if verb == "rm" {
				question = "Remove " + name + " from the team?"
			}
			if err := approveChange(cmd, "member "+verb, question, name, ""); err != nil {
				return err
			}
			if err := editMembership(cmd.Context(), verb, name); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), verb, name)
			return nil
		}})
	}
	return root
}

// Register keeps the custom role writer intact. Protected roles use the
// same handover operations as the signed-in owner on the Team page.
func Register(root *cobra.Command) {
	root.AddCommand(Commands()...)
	for _, cmd := range root.Commands() {
		if cmd.Name() != "assign" {
			continue
		}
		original := cmd.RunE
		cmd.Flags().String("confirm", "", "number for starting a new steward")
		cmd.RunE = func(cmd *cobra.Command, args []string) error {
			role := args[0]
			raw, manager := strings.CutPrefix(role, "conductor:")
			if !manager && role != "assistant" && role != "steward" {
				return original(cmd, args)
			}
			name, _ := cmd.Flags().GetString("to")
			confirm, _ := cmd.Flags().GetString("confirm")
			var sprint int64
			if manager {
				n, err := strconv.ParseInt(raw, 10, 64)
				if err != nil || n <= 0 {
					return errors.New("use conductor:NUMBER")
				}
				sprint = n
			}
			question := "Make " + name + " the " + role + "?"
			if manager {
				question = fmt.Sprintf("Make %s the manager of Sprint %d?", name, sprint)
			}
			if err := approveChange(cmd, role, question, name, confirm); err != nil {
				return err
			}
			how, err := assignRole(cmd.Context(), role, name, confirm, sprint)
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), role, name, how)
			return nil
		}
	}
}

var assignRole = func(ctx context.Context, role, name, confirm string, sprint int64) (string, error) {
	owner := meet.HostHuman()
	switch role {
	case "assistant":
		_, err := meet.AssignTodayAssistant(owner, name)
		return "assigned", err
	case "steward":
		how, err := meet.ChangeSteward(ctx, owner, name, confirm)
		if errors.Is(err, meet.ErrStewardConfirm) && meet.StewardHost != nil {
			if st, e := meet.StewardHost.Status(ctx); e == nil {
				if n, ok := meet.StewardConfirm(st); ok {
					return "", fmt.Errorf("confirm starting %s by adding --confirm %s", name, n)
				}
			}
		}
		return how, err
	default:
		return "handed over", weave.HandoffFromConsole(ctx, resources.OpenAgentPool, owner, sprint, name)
	}
}
