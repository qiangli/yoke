package toolcmd

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/qiangli/yoke/pkg/agentlaunch"
	corefleet "github.com/qiangli/yoke/pkg/core/fleet"
	"github.com/qiangli/yoke/pkg/fleet"
)

// Registered vendor records (Sprint #969): `bashy commands add` with tool:.
// The record is projected to a print-mode ToolCommand and run by Run.

func init() { corefleet.RegisterCommandToolCheck(checkRecordTool) }

// RecordCatalog is the catalog vendor records are read from. The embedding
// shell replaces it with the one that knows its reserved names.
var RecordCatalog = func() *fleet.Catalog { return fleet.New() }

// settingsFlags load other settings, programs, environment or an earlier
// session into the vendor CLI, which could undo what the record is checked
// for. -c is a config override (codex, muse) or the last session (claude, agy).
var settingsFlags = []string{
	"--settings", "--setting-sources", "--config", "-c", "--profile", "--mcp-config", "--plugin-dir", "--plugin-url",
	"--continue", "--resume", "-r",
}

// lookupRecord resolves a vendor record and makes every check that adding it
// made: a record edited by hand or copied in gets no other treatment.
func lookupRecord(name string) (fleet.Tool, fleet.ToolCommand, error) {
	cat := RecordCatalog()
	rec, ok := cat.Command(name)
	if !ok {
		return fleet.Tool{}, fleet.ToolCommand{}, fmt.Errorf("toolcmd: want TOOL:NAME or a registered command that carries tool:, got %q (see `bashy tool cmd list` and `bashy commands list`)", name)
	}
	if rec.Tool == "" {
		return fleet.Tool{}, fleet.ToolCommand{}, fmt.Errorf("toolcmd: registered command %q carries no tool:, or does not parse; run it as `bashy %s`, or check it with `bashy commands verify %s`", name, name, name)
	}
	if err := cat.CheckCommand(rec); err != nil {
		return fleet.Tool{}, fleet.ToolCommand{}, err
	}
	tool, _ := cat.Tool(rec.Tool)
	cmd := fleet.ToolCommand{
		Name: rec.Name, Mode: fleet.ToolCommandPrint, Slash: "{args}", Description: rec.Synopsis,
		Effects: rec.Effects, Timeout: rec.Timeout, Output: rec.Output, Unit: rec.Unit,
		ExecArgv: rec.Exec, RecordDigest: rec.Digest(),
	}
	if len(rec.Provides) > 0 {
		cmd.Capability = rec.Provides[0]
	}
	return tool, cmd, nil
}

// sameRecord refuses a record that changed since the caller admitted it.
func sameRecord(cmd fleet.ToolCommand, digest string) error {
	if digest == "" || digest == cmd.RecordDigest {
		return nil
	}
	return fmt.Errorf("toolcmd: registered command %q changed after it was admitted; nothing ran; check it with `bashy commands show %s`, then run it again", cmd.Name, cmd.Name)
}

// checkRecordTool is the vendor-record check against the tool it names.
func checkRecordTool(rec fleet.Command, tool fleet.Tool) error {
	bad := func(format string, a ...any) error {
		return fmt.Errorf("fleet: command %q: "+format, append([]any{rec.Name}, a...)...)
	}
	if !tool.IsManaged() {
		return bad("tool %q has no managed install, so its binary cannot be verified; use a tool with one (`bashy tool show NAME`, cli.managed)", tool.Name)
	}
	if p, ok := tool.ManagedOverride(os.Getenv); ok {
		return bad("tool %q is overridden by %s, and a tool: record runs the managed binary only; unset %s, or the tool's cli.binary path", tool.Name, p, fleet.ToolBinaryOverrideEnv(tool.Name))
	}
	if rec.Exec[0] != tool.Binary() {
		return bad("exec.0 %q is not the %s binary name %q; a path or another program is refused (`bashy commands set %s --set exec.0=%s`)", rec.Exec[0], tool.Name, tool.Binary(), rec.Name, tool.Binary())
	}
	args := rec.Exec[1:]
	prompt := promptFlag(tool)
	for i, a := range args {
		if a == "danger-full-access" || strings.HasSuffix(a, "=danger-full-access") {
			return bad("danger-full-access turns the vendor tool's sandbox off and is refused; use read-only or workspace-write")
		}
		// One spelling per flag, or the checks below miss it: -cKEY=VALUE and
		// -vc hide a -c, and some vendors read -long as --long.
		if len(a) > 2 && a[0] == '-' && a[1] != '-' && !strings.Contains(a, corefleet.ArgsToken) {
			return bad("%s: write a one-letter flag alone, its value as the next element, and a long flag with two dashes", a)
		}
		flag, value, joined := strings.Cut(a, "=")
		if !joined && i+1 < len(args) {
			value = args[i+1]
		}
		if slices.Contains(settingsFlags, flag) || flag == "-p" && prompt != "-p" { // codex -p is --profile
			return bad("flag %s loads other settings into the vendor tool and is refused; express it with the tool's own flags", flag)
		}
		if strings.HasPrefix(flag, "--dangerously") || strings.HasPrefix(flag, "--allow-dangerously") || strings.HasPrefix(flag, "--permission-prompt") || flag == "--permission-mode" && value == "bypassPermissions" {
			return bad("flag %s lifts the vendor tool's approval gate and is refused; allow only the tools the feature needs", a)
		}
	}
	if err := checkTextPlace(dropModel(args), prompt); err != nil {
		return bad("%v", err)
	}
	if err := checkConnectorEvents(args); err != nil {
		return bad("%v", err)
	}
	// Judge the argv as the launcher would send it: it can add a bypass of its
	// own (Codex with no sandbox named).
	final, err := finalizeExec(tool.Name, args, true)
	if err != nil {
		return bad("%v", err)
	}
	for _, argv := range [][]string{args, final} {
		if flag, _, found := agentlaunch.UnsafeFlag(tool.CLI.Launch.Unsafe, argv); found {
			return bad("%s lifts the vendor tool's approval gate or sandbox and is refused; for codex name a sandbox (-s read-only or -s workspace-write)", flag)
		}
	}
	if c := tool.CLI.Launch.Unsafe.Canonical; c != "" && slices.Contains(args, c) {
		return bad("%s lifts the vendor tool's approval gate and is refused", c)
	}
	return nil
}

// promptFlag is the flag the tool's own launch puts before its prompt, or ""
// for a tool that takes the prompt as a plain operand.
func promptFlag(tool fleet.Tool) string {
	words := strings.Fields(tool.CLI.Launch.Exec)
	if i := slices.Index(words, fleet.PromptToken); i > 0 && strings.HasPrefix(words[i-1], "-") {
		return words[i-1]
	}
	return ""
}

// dropModel is the argv when no model is bound: {model} goes, and its flag.
func dropModel(args []string) []string {
	var out []string
	for _, a := range args {
		if a != fleet.ModelToken {
			out = append(out, a)
		} else if n := len(out); n > 0 && strings.HasPrefix(out[n-1], "-") {
			out = out[:n-1]
		}
	}
	return out
}

// checkTextPlace keeps the caller's text out of every flag. Which flags take
// a value, or a list of them (claude --allowedTools), differs per vendor, so
// the text has one safe place: right after the prompt flag or --, itself not
// after a flag that could take it as a value. With no flags at all before it,
// the text is a plain operand.
func checkTextPlace(args []string, prompt string) error {
	i := slices.IndexFunc(args, func(a string) bool { return strings.Contains(a, corefleet.ArgsToken) })
	if strings.HasPrefix(args[i], "-") {
		return fmt.Errorf("exec element %q begins with a dash, so the caller's text would complete a flag; give {args} an element of its own", args[i])
	}
	flag := func(a string) bool { return strings.HasPrefix(a, "-") }
	if !slices.ContainsFunc(args[:i], flag) {
		return nil
	}
	if at := args[i-1]; at == "--" || prompt != "" && at == prompt {
		if i == 1 || !flag(args[i-2]) || strings.Contains(args[i-2], "=") {
			return nil
		}
	}
	places := "--"
	if prompt != "" {
		places = prompt + " or --"
	}
	return fmt.Errorf("the caller's text could be taken as the value of a flag; put {args} right after %s, and before that a flag's value or no flag at all (for example: … --output-format text %s {args})", places, strings.Fields(places)[0])
}

// renderRecord fills a record's exec list. Each element stays one operand; an
// operand that would begin with the caller's dash is led by a space, so no
// vendor option parser takes text for a flag.
func renderRecord(tmpl []string, text, model, workspace string) ([]string, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, fmt.Errorf("the command needs text: bashy NAME \"TEXT\"")
	}
	out := make([]string, 0, len(tmpl))
	for _, a := range tmpl {
		if a == fleet.ModelToken {
			if model != "" {
				out = append(out, model)
			} else if n := len(out); n > 1 && strings.HasPrefix(out[n-1], "-") {
				out = out[:n-1]
			}
			continue
		}
		lead := strings.HasPrefix(a, corefleet.ArgsToken) && strings.HasPrefix(text, "-")
		a = strings.ReplaceAll(a, fleet.WorkspaceToken, workspace)
		a = strings.Replace(a, corefleet.ArgsToken, text, 1)
		if lead {
			a = " " + a
		}
		out = append(out, a)
	}
	return out, nil
}
