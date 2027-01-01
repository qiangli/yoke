package teamctl

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/foreman"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
	"github.com/qiangli/yoke/pkg/teamrun"
	"github.com/qiangli/yoke/pkg/userprefs"
)

const waitGoal = "This session is being restored. Do nothing and answer only: waiting. The next message tells you what to do."

// leftToOwner: not started and no failure; the agent stays on the list.
type leftToOwner string

func (l leftToOwner) Error() string { return string(l) }

// bringBack starts one agent and puts its old conversation into the new
// session. Without a conversation it goes on from its note.
func bringBack(a teamrun.Agent) (string, error) {
	return restoreLaunch(a, "bashy team start --steward-from-note")
}
func restoreLaunch(a teamrun.Agent, recovery string) (string, error) {
	if a.Gated {
		// A background session has nobody to ask, and must not get more rights.
		where := ""
		if a.Conversation != "" {
			where = ", conversation " + a.Conversation
		}
		return "", leftToOwner(fmt.Sprintf("left to the owner: it had limits that need a person at the terminal; open it with: bashy chat -i --agent %s (folder %s%s)", a.Name, a.Cwd, where))
	}
	var fallback string
	if a.Kind == "steward" && a.Conversation != "" && !chat.StewardResumeSupported(a.Name, a.Tool) {
		fallback = ": " + cmp.Or(a.Tool, "the current tool") + " cannot load a conversation at launch"
		a.Conversation = ""
	}
	first := waitGoal
	if a.Conversation == "" {
		first = welcome(a)
	}
	var out string
	var err error
	if a.Kind == "steward" {
		args := []string{"steward", "start", "--agent", a.Name}
		if a.Conversation != "" {
			args = append(args, "--resume-conversation", a.Conversation)
		}
		if a.Unsafe {
			args = append(args, "--yolo")
		}
		out, err = self(a.Cwd, args...)
	} else {
		args := []string{"foreman", "start", "--detach", "--agent", a.Name, "--goal", cmp.Or(a.Task, "restored session")}
		if a.Limit != "" {
			args = append(args, "--max-runtime", a.Limit)
		} else {
			args = append(args, "--no-max-runtime")
		}
		if a.Unsafe {
			args = append(args, "--yolo")
		}
		if a.Sandbox != "" {
			args = append(args, "--sandbox", a.Sandbox)
		}
		for _, r := range a.Roots {
			args = append(args, "--writable-root", r)
		}
		out, err = self(a.Cwd, args...)
	}
	if err != nil {
		if a.Kind == "steward" && a.Conversation != "" {
			return "", fmt.Errorf("steward conversation was not restored: %w: %s. If it is gone, run %s to start a new steward conversation", err, strings.TrimSpace(out), recovery)
		}
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(out))
	}
	if a.Kind != "steward" {
		// The service launches its agent with the first message.
		id := foremanID.FindString(out)
		if id == "" {
			return "", fmt.Errorf("foreman start named no session: %s", strings.TrimSpace(out))
		}
		if err := tell(id, first); err != nil {
			// An empty service left behind would look like the agent.
			return "", errors.Join(err, foreman.Terminate("", id, "bashy team start: its agent did not start"))
		}
	}
	// The service takes the message before its agent runs. Wait for the agent.
	c, err := newCard(a, out)
	if err != nil {
		if id := foremanID.FindString(out); a.Kind != "steward" && id != "" {
			err = errors.Join(err, foreman.Terminate("", id, "bashy team start: its agent did not start"))
		}
		return "", err
	}
	if a.Conversation == "" {
		if a.Kind == "steward" && a.Note != "" {
			if _, err := chat.SteerSystem(c.ID, "bashy", welcome(a)); err != nil {
				return "", fmt.Errorf("steward started new but could not receive its note: %w", err)
			}
		}
		return "started new, from its note" + fallback, nil
	}
	if a.Kind == "steward" {
		// Only the restarted program can identify the active conversation.
		// Do not write the requested ID into its ledger or type /resume.
		records, err := teamrun.Tracked()
		if err != nil {
			return "", err
		}
		for _, r := range records {
			if r.Kind == "steward" && r.ID == c.ID && r.PID == c.PID && r.Start == c.HolderStart && r.Conversation == a.Conversation {
				if _, err := chat.SteerSystem(c.ID, "bashy", welcome(a)); err != nil {
					return "", fmt.Errorf("conversation restored but could not send the note: %w", err)
				}
				return "restored its conversation as " + c.ID, nil
			}
		}
		return "", fmt.Errorf("could not confirm the steward's saved conversation on %s", c.ID)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := chat.CommandSystem(ctx, c, "resume", a.Conversation); err != nil {
		return "", fmt.Errorf("it runs, but its conversation could not be loaded: %w", err)
	}
	if err := teamrun.KeepConversation(c.ID, c.PID, a.Conversation); err != nil {
		return "", fmt.Errorf("it runs, but its conversation could not be recorded: %w", err)
	}
	if _, err := chat.SteerSystem(c.ID, "bashy", welcome(a)); err != nil {
		return "", fmt.Errorf("it runs, but could not be told to go on: %w", err)
	}
	return "asked to load its conversation as " + c.ID, nil
}

func welcome(a teamrun.Agent) string {
	text := "You are back after bashy team stop, as " + a.Name + ". Subagents and background jobs of before are gone; start again only what is still needed. Check the state first (git status, claims, bashy inbox), then go on with your own work where you stopped; without any, wait"
	if len(a.Workers) > 0 {
		text = "You are back as " + a.Name + ". Check the worker report and your inbox before proceeding. Do not repeat completed work."
	}
	if a.Task != "" {
		text += ". You worked on: " + room.Brief(a.Task, 300)
	}
	if a.Note != "" {
		text += ". Your note at the stop: " + a.Note
	}
	return resumeBrief(a, text)
}

func resumeBrief(a teamrun.Agent, text string) string {
	// A saved rank records shutdown order. A role may have been transferred
	// either to or from this member while the session was stopped.
	switch a.Kind {
	case "", "interactive", "foreman", "steward":
	default:
		return text
	}
	name, instance := a.Name, a.MailInstance
	if a.ID != "" && a.PID > 0 && a.Start != "" {
		if c, ok := room.PeekMember(a.ID); ok && c.PID == a.PID && c.HolderStart == a.Start {
			name = cmp.Or(c.Member, name)
			instance = cmp.Or(c.Instance, instance)
		}
	}
	holds := func(holder string) bool {
		if id, ok := bus.ExplicitInstanceID(holder); ok {
			return instance == id
		}
		return holder != "" && fleet.SameMember(name, holder)
	}
	assistant, _ := team.CurrentAssistant()
	if holds(assistant) || holds(team.RunningSteward()) {
		return userprefs.PrependOnce("Verify your current role before acting. If still assistant or steward, follow these rules.\n" + role.DeliveryBrief + text)
	}
	return userprefs.PrependOnce(text)
}

// tell waits for the new service to listen: foreman start returns before that.
var tell = func(id, text string) error {
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		_, err := foreman.Tell("", id, text)
		notYet := errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)
		if !notYet || time.Now().After(end) {
			return err
		}
	}
}

var foremanID = regexp.MustCompile(`\d{8}-\d{6}\.\d+`)

// newCard waits for the live session of the agent that was just started.
var newCard = func(a teamrun.Agent, out string) (room.Card, error) {
	id := foremanID.FindString(out)
	for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
		cards, err := room.PeekMembers()
		if err != nil {
			return room.Card{}, err
		}
		pid := 0
		if id != "" {
			st, err := foreman.NewStore("", id).LoadState()
			if err != nil {
				continue
			}
			pid = st.ServePID
		}
		for _, c := range cards {
			// The card is there before the program: it names the program once it runs.
			if c.CtlSock != "" && (c.HarnessPID > 0 || c.Events) && (pid != 0 && c.PID == pid || a.Kind == "steward" && c.Mode == "steward" && (c.ID == a.ID || c.Nick == a.Name)) {
				return c, nil
			}
		}
	}
	return room.Card{}, fmt.Errorf("%s was started but its session did not appear within a minute; look with: bashy team status", a.Name)
}
