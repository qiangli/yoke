// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package meet

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/qiangli/yoke/pkg/agentlaunch"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/fleet"
)

// turnAuthority is how much a meet or chat turn is allowed to DO, in one place
// because every seat must be launched the same way.
//
// THIS CHANGED DELIBERATELY, AND IT GAVE SOMETHING UP. Meeting turns used to be
// read-only, on the argument that a meeting is a conversation: a seat produces
// text, the files it reviews are read into its prompt, and a reviewer that can
// edit what it reviews can "fix" the thing under debate and then argue from the
// fixed version. That argument is still true, and it is the cost of this
// setting — it is not being claimed as an improvement.
//
// The reason it is paid: these seats are no longer only discussing. A room's
// manager runs a sprint from that seat and a steward drives the machine from a
// chat, and both of those jobs ARE acting — filing a story, moving a branch,
// running a gate. A seat that can only speak has to ask a human to type every
// consequence of what it just decided, which makes the surface a suggestion box.
// Meet's own `Start work` already launched with exactly this authority
// (startRelayDMWork), so an operator could get it by clicking a different
// button; ordinary turns disagreeing with that was the inconsistency, not the
// authority itself.
//
// WHAT IT ACTUALLY GRANTS. ReadOnly false leaves the agent's write capability
// in place; AllowUnsafe keeps the CLI's approval-gate kill-switches (and, for a
// tool whose gate is a sandbox value rather than a flag, maps to its bypass
// mode) and skips the uncontained-host guard. That guard exists because an
// unattended agent with full access on a host nobody is watching is exactly
// what it says it is — so this is a risk acceptance, not a loophole, and the
// containment answer is still the right one where it is available: run the
// fleet inside a container (`bashy podman`) and nothing here has to be relaxed.
//
// HOW TO PUT IT BACK. $BASHY_MEET_READONLY=1 restores the old posture for every
// seat, host-wide. It is one variable rather than a per-verb flag because the
// property is about the HOST, not about which button was clicked: a machine
// where an unattended agent must not write is a machine where no seat may.
func turnAuthority() (readOnly, allowUnsafe bool) {
	if meetReadOnly() {
		// Read-only wins over AllowUnsafe everywhere downstream (see
		// agentlaunch.FinalizeArgs), but returning false here says so plainly
		// rather than relying on that precedence.
		return true, false
	}
	return false, true
}

// meetReadOnly reads the operator's host-wide restriction. Any of the usual
// affirmatives, because a setting that only accepts one spelling is a setting
// that silently does nothing.
func meetReadOnly() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(ReadOnlyTurnsEnv))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// ReadOnlyTurnsEnv restores the read-only posture described on turnAuthority.
// Exported so a host can name it in its own documentation and error text
// without copying the string.
const ReadOnlyTurnsEnv = "BASHY_MEET_READONLY"

// Explicit room kinds accepted in State.Kind. An empty Kind on a readable
// legacy record without ChatTo/ChatCc is an older explicit meeting or sprint
// room and keeps turnAuthority(). Any other explicit Kind (including "chat"
// or an unknown value) and any unreadable state.json fails closed to read-only.
const (
	roomKindMeeting = "meeting"
	roomKindSprint  = "sprint"
	roomKindBoard   = "board"
)

// Package-internal launch seams (production leaves these at chat.Invoke and
// chat.Start). Tests may swap them to observe exact ReadOnly/AllowUnsafe
// options without spawning a real vendor binary.
var (
	invokeTurnChat   = chat.Invoke
	startTurnSession = chat.Start
)

// turnAuthorityFor derives turn authority from the room's durable state.json
// rather than from the incoming request (A-244, A-245, A-246, A-248).
//
// Returns (readOnly, allowUnsafe, groupStrict):
//   - A local group chat room (ChatTo/ChatCc present or Kind="chat"/"group"),
//     an unknown explicit Kind, or an unreadable/missing state.json always gets
//     ReadOnly=true, AllowUnsafe=false, groupStrict=true.
//   - A readable explicit meeting, sprint room, or legacy record without Kind
//     and without ChatTo/ChatCc keeps turnAuthority() (where BASHY_MEET_READONLY
//     still applies) with groupStrict=false.
func turnAuthorityFor(st *State) (readOnly, allowUnsafe, groupStrict bool) {
	if st == nil || strings.TrimSpace(st.ID) == "" {
		return true, false, true
	}
	stored, err := loadState(st.ID)
	if err != nil {
		return true, false, true
	}
	if stateRequiresGroupReadOnly(stored) || stateRequiresGroupReadOnly(st) {
		return true, false, true
	}
	ro, unsafe := turnAuthority()
	return ro, unsafe, false
}

func stateRequiresGroupReadOnly(s *State) bool {
	if s == nil {
		return true
	}
	if len(s.ChatTo) > 0 || len(s.ChatCc) > 0 {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(s.Kind)) {
	case "", roomKindMeeting, roomKindSprint, roomKindBoard:
		return false
	default:
		return true
	}
}

// verifyGroupReadOnlyLaunch enforces A-249 for group-scoped turns: the resolved
// read-only launch must carry no unattended kill-switch, must not carry
// Claude's acceptEdits mode, and must declare concrete read-only protection
// (read_only_args, a read-only env gate, or a read-only sandbox/mode flag).
// Tools lacking read-only protection are refused rather than run with wider
// authority.
func verifyGroupReadOnlyLaunch(name string, steer bool) error {
	cat := meetCatalog()
	l, err := agentlaunch.ResolveWithCatalog(name, agentlaunch.Options{
		ReadOnly:    true,
		AllowUnsafe: false,
		Steer:       steer,
	}, func() *fleet.Catalog { return cat })
	if err != nil {
		return fmt.Errorf("meet: refusing group turn for %s: %w", name, err)
	}
	var spec fleet.ToolUnsafe
	if tool, ok := cat.Tool(l.ToolName); ok {
		spec = tool.CLI.Launch.Unsafe
	}
	if flag, why, bad := agentlaunch.UnsafeFlag(spec, l.Args); bad {
		return fmt.Errorf("meet: refusing group turn for %s: launch still carries unattended flag %s (%s)", name, flag, why)
	}
	if hasArgPair(l.Args, "--permission-mode", "acceptEdits") {
		return fmt.Errorf("meet: refusing group turn for %s: launch carries --permission-mode acceptEdits", name)
	}
	if !hasReadOnlyProtection(l, spec) {
		return fmt.Errorf("meet: refusing group turn for %s (tool %q): tool has no required read-only protection configured", name, l.ToolName)
	}
	return nil
}

func hasReadOnlyProtection(l agentlaunch.Launch, spec fleet.ToolUnsafe) bool {
	if len(spec.ReadOnlyArgs) > 0 && agentlaunch.ContainsArgSequence(l.Args, spec.ReadOnlyArgs) {
		return true
	}
	for key, envSpec := range spec.Env {
		if want := strings.TrimSpace(envSpec.ReadOnly); want != "" {
			if slices.Contains(l.Env, key+"="+want) {
				return true
			}
		}
	}
	if hasArgPair(l.Args, "--sandbox", "read-only") || hasArgPair(l.Args, "--mode", "plan") {
		return true
	}
	return false
}

func hasArgPair(args []string, flag, value string) bool {
	eq := flag + "=" + value
	for i, a := range args {
		if a == eq {
			return true
		}
		if a == flag && i+1 < len(args) && args[i+1] == value {
			return true
		}
	}
	return false
}
