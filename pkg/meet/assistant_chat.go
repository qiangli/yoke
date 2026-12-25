// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package meet

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

var assistantChatSubcommands = map[string]bool{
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
			"bashy meet dm assistant <send|read|follow|start|stop> --json",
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
		text := strings.TrimSpace(strings.Join(args[1:], " "))
		if text == "" {
			return fmt.Errorf("%s", AssistantChatError("message text is required", `bashy meet dm assistant send "hello" --json`))
		}
		brief, err := dm.prepareTurn(ctx)
		if err != nil {
			return fmt.Errorf("%s", AssistantChatError(err.Error(), "bashy meet dm assistant start --json"))
		}
		humanEv := relayDMEvent{Speaker: human, Role: "user", Text: text, Status: "ok"}
		if err := appendRelayDMRoomEvent(dm.room, dm.Agent, humanEv); err != nil {
			return fmt.Errorf("%s", AssistantChatError(err.Error(), "bashy meet dm assistant read --json"))
		}
		ev := runRelayDMTurnResult(ctx, dm, brief+text)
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
				"speaker": human,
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
