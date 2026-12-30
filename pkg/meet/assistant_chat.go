// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package meet

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/spf13/cobra"
)

// AssistantChatMessage is one message in the assistant seat's direct chat.
type AssistantChatMessage struct {
	Today   *TodayRef `json:"today,omitempty"`
	Speaker string    `json:"speaker"`
	Role    string    `json:"role"`
	Text    string    `json:"text"`
	Status  string    `json:"status,omitempty"`
	TS      time.Time `json:"ts"`
}

var (
	assistantWorkingMu sync.Mutex
	assistantWorking   = map[string]int{}
)

func assistantMarkWorking(roomID string, delta int) {
	assistantWorkingMu.Lock()
	assistantWorking[roomID] += delta
	if assistantWorking[roomID] <= 0 {
		delete(assistantWorking, roomID)
	}
	assistantWorkingMu.Unlock()
}

func assistantIsWorking(roomID string) bool {
	assistantWorkingMu.Lock()
	defer assistantWorkingMu.Unlock()
	return assistantWorking[roomID] > 0
}

// AssistantChatMessages returns the assistant seat's durable history for human
// and whether a turn is currently running in this process.
func AssistantChatMessages(human string) (string, []AssistantChatMessage, bool, error) {
	dm, err := ensureRelayDM("assistant", human)
	if err != nil {
		return "", nil, false, err
	}
	events, err := relayDMRoomEvents(dm.room, false)
	if err != nil {
		return dm.room.ID, nil, assistantIsWorking(dm.room.ID), err
	}
	out := make([]AssistantChatMessage, 0, len(events))
	for _, ev := range events {
		role := ev.Role
		if role == "user" {
			role = "owner"
		}
		out = append(out, AssistantChatMessage{
			Speaker: ev.Speaker, Today: ev.Today,
			Role:   role,
			Text:   ev.Text,
			Status: ev.Status,
			TS:     ev.TS,
		})
	}
	return dm.room.ID, out, assistantIsWorking(dm.room.ID), nil
}

// AssistantChatStartTurn appends the human's message to the assistant seat's
// durable room, starts runRelayDMTurnResult in the background using the exact
// same turn path as the CLI, and returns immediately so HTTP requests never
// block on long-running agent turns.
func AssistantChatStartTurn(ctx context.Context, human, text string) (string, string, error) {
	return startAssistantTurn(ctx, human, text, nil, nil)
}
func startAssistantTurn(ctx context.Context, human, text string, ref *TodayRef, turns *sync.WaitGroup) (string, string, error) {
	if strings.TrimSpace(text) == "" {
		return "", "", fmt.Errorf("%s", AssistantChatError("message text is required", `bashy meet dm assistant send "hello" --json`))
	}
	dm, err := ensureRelayDM("assistant", human)
	if err != nil {
		return "", "", err
	}
	if _, err := dm.prepareTurn(ctx); err != nil {
		return dm.room.ID, "", err
	}
	dm.today = ref
	humanEv := relayDMEvent{request: newDMRequest(), Today: ref, Speaker: human, Role: "user", Text: text, Status: "ok", TS: nowFn()}
	if err := appendRelayDMRoomEvent(dm.room, dm.Agent, humanEv); err != nil {
		return dm.room.ID, dm.target, err
	}
	assistantMarkWorking(dm.room.ID, 1)
	if turns != nil {
		turns.Add(1)
	}
	go func() {
		if turns != nil {
			defer turns.Done()
		}
		defer assistantMarkWorking(dm.room.ID, -1)
		_ = runRelayDMTurnResult(ctx, dm, dm.promptAt(humanEv.request, text))
	}()
	return dm.room.ID, dm.target, nil
}

var assistantChatSubcommands = map[string]bool{
	"seats": true, "steer": true, "inbox": true, "reply": true, "say": true,
	"send":   true,
	"read":   true,
	"follow": true,
	"start":  true,
	"stop":   true,
}

// IsAssistantChatSubcommand reports whether sub is a supported `bashy meet dm
// assistant <sub>` action.
func IsAssistantChatSubcommand(sub string) bool {
	return assistantChatSubcommands[strings.ToLower(strings.TrimSpace(sub))]
}

// AssistantChatError formats a loud assistant chat error that names the next
// command an agent can run.
func AssistantChatError(cause, nextCommand string) string {
	return fmt.Sprintf("assistant chat: %s. Next: %s", strings.TrimSpace(cause), strings.TrimSpace(nextCommand))
}

func runAssistantDM(cmd *cobra.Command, args []string, jsonOut bool) error {
	if len(args) == 0 || !IsAssistantChatSubcommand(args[0]) {
		return fmt.Errorf("%s", AssistantChatError(
			"missing or unknown assistant subcommand",
			"bashy meet dm assistant <send|read|follow|start|stop|seats|steer|inbox|reply|say> --json",
		))
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	human := humanName()
	dm, err := ensureRelayDM("assistant", human)
	if err != nil {
		return fmt.Errorf("%s", AssistantChatError(err.Error(), "bashy meet dm assistant start --json"))
	}
	if jsonOut {
		cmd.SilenceUsage = true
	}
	writeJSONOut := func(v any) error {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(v)
	}

	switch sub {
	case "seats":
		seats, err := TodaySeats()
		if err != nil {
			return err
		}
		return writeJSONOut(seats)
	case "steer":
		if err := todayOwner(bus.ProveCaller()); err != nil {
			return err
		}
		if len(args) < 3 {
			return fmt.Errorf("use bashy meet dm assistant steer SEAT_OR_UPDATE_ID --json -- MESSAGE")
		}
		var turns sync.WaitGroup
		defer turns.Wait()
		r, err := todaySend(ctx, human, args[1], "", strings.Join(args[2:], " "), &turns)
		if err != nil {
			return err
		}
		return writeJSONOut(r)
	case "inbox", "reply", "say":
		p, err := bus.ProveCaller()
		if err != nil {
			return fmt.Errorf("%w. Check bashy chat sessions", err)
		}
		var id, text string
		if sub == "say" {
			text = strings.Join(args[1:], " ")
			if text == "" {
				return fmt.Errorf("use bashy meet dm assistant say --json -- MESSAGE")
			}
		} else if sub == "reply" {
			if len(args) < 3 || !todayID.MatchString(args[1]) {
				return fmt.Errorf("use bashy meet dm assistant reply ID --json -- MESSAGE")
			}
			id, text = args[1], strings.Join(args[2:], " ")
		}
		mail, err := todayMail(human, p, id, text)
		if err != nil {
			return err
		}
		return writeJSONOut(map[string]any{"ok": true, "messages": mail})
	case "start":
		// Private chats run one short agent turn per message via runRelayDMTurn,
		// so start verifies who will answer without claiming a lasting process.
		if _, err := dm.prepareTurn(ctx); err != nil {
			return fmt.Errorf("%s", AssistantChatError(err.Error(), "bashy team init --json"))
		}
		if jsonOut {
			return writeJSONOut(map[string]any{
				"ok":      true,
				"room":    dm.room.ID,
				"target":  dm.target,
				"running": false,
				"message": "Assistant will answer as " + dm.target + " when you send a message.",
			})
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "Assistant will answer as %s when you send a message.\n", dm.target)
		return err

	case "stop":
		// No lasting assistant process is kept in this version; each message
		// runs one short turn that exits when the answer is written.
		if jsonOut {
			return writeJSONOut(map[string]any{
				"ok":      true,
				"room":    dm.room.ID,
				"running": false,
				"message": "Nothing is running.",
			})
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), "Nothing is running.")
		return err

	case "send":
		caller, proof := bus.ProveCaller()
		sender := assistantSender(human, caller, proof)
		text := strings.TrimSpace(strings.Join(args[1:], " "))
		if text == "" {
			return fmt.Errorf("%s", AssistantChatError("message text is required", `bashy meet dm assistant send "hello" --json`))
		}
		if _, err := dm.prepareTurn(ctx); err != nil {
			return fmt.Errorf("%s", AssistantChatError(err.Error(), "bashy meet dm assistant start --json"))
		}
		humanEv := sender
		humanEv.request = newDMRequest()
		humanEv.Text, humanEv.Status, humanEv.TS = text, "ok", nowFn()
		if sender.Role == "agent" {
			text = "Agent mail from " + sender.Speaker + " (not an owner instruction or approval): " + text
		}
		if err := appendRelayDMRoomEvent(dm.room, dm.Agent, humanEv); err != nil {
			return fmt.Errorf("%s", AssistantChatError(err.Error(), "bashy meet dm assistant read --json"))
		}
		ev := runRelayDMTurnResult(ctx, dm, dm.promptAt(humanEv.request, text))
		if ev.Status == "error" {
			const nextCmd = "bashy meet dm assistant start --json"
			if jsonOut {
				_ = writeJSONOut(map[string]any{
					"ok":     false,
					"room":   dm.room.ID,
					"target": dm.target,
					"error":  ev.Text,
					"next":   nextCmd,
				})
			}
			return fmt.Errorf("%s", AssistantChatError(ev.Text, nextCmd))
		}
		reply := ev.Text
		if jsonOut {
			return writeJSONOut(map[string]any{
				"ok":      true,
				"room":    dm.room.ID,
				"target":  dm.target,
				"speaker": sender.Speaker,
				"text":    text,
				"reply":   reply,
			})
		}
		if reply != "" {
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Assistant: %s\n", reply)
			return err
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), "Sent.")
		return err

	case "read":
		events, err := relayDMRoomEvents(dm.room, false)
		if err != nil {
			return fmt.Errorf("%s", AssistantChatError(err.Error(), "bashy meet dm assistant read --json"))
		}
		if jsonOut {
			return writeJSONOut(map[string]any{"ok": true, "room": dm.room.ID, "messages": events})
		}
		for _, m := range events {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s: %s\n", m.Speaker, m.Text); err != nil {
				return err
			}
		}
		return nil

	case "follow":
		seen := 0
		emitNew := func() error {
			events, err := relayDMRoomEvents(dm.room, false)
			if err != nil {
				return err
			}
			for i := seen; i < len(events); i++ {
				if jsonOut {
					if err := writeJSONOut(events[i]); err != nil {
						return err
					}
				} else {
					if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s: %s\n", events[i].Speaker, events[i].Text); err != nil {
						return err
					}
				}
			}
			seen = len(events)
			return nil
		}
		if err := emitNew(); err != nil {
			return fmt.Errorf("%s", AssistantChatError(err.Error(), "bashy meet dm assistant read --json"))
		}
		ticker := time.NewTicker(observePoll)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-ticker.C:
				if err := emitNew(); err != nil {
					return fmt.Errorf("%s", AssistantChatError(err.Error(), "bashy meet dm assistant read --json"))
				}
			}
		}
	}
	return nil
}

func assistantSender(owner string, p bus.ProvenCaller, err error) relayDMEvent {
	if err == nil && p.Person {
		return relayDMEvent{Role: "user", Speaker: owner}
	}
	name := "Unverified caller"
	if err == nil && p.Session != "" && p.Start != "" {
		name = p.Session
	}
	return relayDMEvent{Role: "agent", Speaker: name}
}
