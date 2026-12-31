// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package ask

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/qiangli/yoke/pkg/secrets"
)

// An agent CLI that stops to ask whether it may run something draws the
// question on its own terminal. Away from that terminal nobody sees it. The
// CLI also hands the question to a hook: this command turns it into a request
// for the owner, waits, and returns the answer. It types nothing anywhere.

const (
	// hookWait stays under the ten minutes a CLI gives a hook.
	hookWait = 9*time.Minute + 30*time.Second
	// hookShown is the longest command that is offered for a yes: the owner
	// allows only what is shown in full.
	hookShown = 400
	hookInput = 1 << 20

	hookYes = "yes"
	hookNo  = "no"
	// hookLabel marks these requests, so a page that also reads the terminal
	// shows the question once.
	hookLabel = "terminal-question"
)

// TerminalQuestion names the session whose open terminal question this is.
func (r Request) TerminalQuestion() (string, bool) {
	if !r.IsNeed() || !slices.Contains(r.Approval.Need.Labels, hookLabel) {
		return "", false
	}
	return r.Approval.Need.From, true
}

// permissionQuestion is what the CLI sends on stdin.
type permissionQuestion struct {
	Event     string          `json:"hook_event_name"`
	Cwd       string          `json:"cwd"`
	Tool      string          `json:"tool_name"`
	ToolInput json.RawMessage `json:"tool_input"`
}

func newApproveHookCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "hook",
		Short: "pass an agent CLI's own permission question to its owner (stdin: the CLI's PermissionRequest record)",
		Long: `Set as the PermissionRequest hook of an agent CLI, this puts the question
in Needs you, waits for the owner and returns the answer to the CLI. The
question also stays in the terminal, and the first answer counts. No answer
in time is never a yes: the CLI's own question stands. ` + "`bashy chat -i`" + ` sets it.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			parent := c.Context()
			if parent == nil {
				parent = context.Background()
			}
			ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
			defer stop()
			return runPermissionHook(ctx, c.InOrStdin(), c.OutOrStdout(), hookWait)
		},
	}
}

// runPermissionHook writes a decision only when the owner gave one. An error
// or silence leaves the CLI's own question as it is.
func runPermissionHook(ctx context.Context, in io.Reader, out io.Writer, wait time.Duration) error {
	raw, err := io.ReadAll(io.LimitReader(in, hookInput+1))
	if err != nil {
		return err
	}
	var q permissionQuestion
	if len(raw) > hookInput || json.Unmarshal(raw, &q) != nil || q.Event != "PermissionRequest" || q.Tool == "" {
		return errors.New("approve hook: stdin is not a PermissionRequest record; set this command as the PermissionRequest hook, or start the agent with `bashy chat -i`")
	}
	switch q.Tool {
	case "AskUserQuestion", "ExitPlanMode": // questions with their own answers, not a permission
		return nil
	}
	what, whole := q.shown()
	who := firstNonEmpty(requesterName(), "An agent")
	title := who + " asks: may it " + what + "?"
	options := []ApprovalOption{{ID: hookYes, Name: "Yes, this one time"}, {ID: hookNo, Name: "No"}}
	if !whole {
		title += " It is too long to show in full, so a yes is only possible in its terminal."
		options = options[1:]
	}
	key := fmt.Sprintf("permission-hook\x00%d\x00%d", os.Getpid(), time.Now().UnixNano())
	r, err := RaiseNeed(NeedSpec{Kind: "approval", Title: title, Options: options, Urgency: "urgent",
		Risk: []string{"access"}, Labels: []string{hookLabel}, Key: key, TTL: wait + 30*time.Second})
	if err != nil {
		return err
	}
	wctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	d, err := WaitDecision(wctx, r.ID)
	if err != nil {
		// Answered in the terminal, the session ended, or nobody came: the
		// request no longer waits on anything.
		if _, ferr := ForgetNeed(key); ferr != nil {
			return ferr
		}
		return nil
	}
	decision := map[string]any{"behavior": "deny", "message": "The owner said no in Needs you. Do not try this another way; go on without it or ask."}
	if d.Reason != "" {
		decision["message"] = "The owner said no in Needs you: " + d.Reason
	}
	if whole && d.Allowed() && d.OptionID == hookYes {
		decision = map[string]any{"behavior": "allow"}
	}
	return json.NewEncoder(out).Encode(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": "PermissionRequest", "decision": decision}})
}

// shown is the action in words, and whether that is all of it.
func (q permissionQuestion) shown() (string, bool) {
	var in struct {
		Command  string `json:"command"`
		FilePath string `json:"file_path"`
	}
	_ = json.Unmarshal(q.ToolInput, &in)
	// Masked before and after spelling out: a key over two lines shows only
	// before it, one cut by a hidden character only by its own shape.
	mask := func(s string) string { return string(secrets.EnvValueRedactor(os.Environ()).Redact([]byte(s))) }
	in.Command = mask(in.Command)
	var text string
	switch {
	case in.Command != "":
		text = "run " + visible(in.Command)
	case in.FilePath != "":
		// The content is not shown; the owner decides on the file.
		text = "use " + visible(q.Tool) + " on " + visible(in.FilePath) + " (content not shown)"
	default:
		text = "use " + visible(q.Tool) + " with " + visible(mask(string(q.ToolInput)))
	}
	if q.Cwd != "" {
		text += " in the folder " + visible(filepath.Base(q.Cwd))
	}
	text = mask(text)
	if rs := []rune(text); len(rs) > hookShown {
		return string(rs[:hookShown]) + "…", false
	}
	return text, true
}

// visible spells out what a reader could not see: controls, line breaks,
// hidden and direction-changing characters, and runs of spaces.
func visible(s string) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		switch {
		case r == '\n':
			b.WriteString(" ⏎ ")
		case r == ' ' && space:
			b.WriteRune('␠')
		case r == ' ' || (unicode.IsPrint(r) && !isFrameGlyph(r) && r != unicode.ReplacementChar && !hiddenRune(r)):
			b.WriteRune(r)
		default:
			fmt.Fprintf(&b, "\\u{%x}", r)
		}
		space = r == ' ' || r == '\n'
	}
	return b.String()
}

// hiddenRune is a character that counts as printable and still shows nothing.
func hiddenRune(r rune) bool {
	switch r {
	case 0x034F, 0x115F, 0x1160, 0x17B4, 0x17B5, 0x2800, 0x3164, 0xFFA0:
		return true
	}
	return unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r) || unicode.Is(unicode.Variation_Selector, r)
}
