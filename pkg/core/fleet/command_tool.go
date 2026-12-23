package fleet

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/qiangli/yoke/pkg/core/atlas"
)

// A vendor record is an exec record with tool: set (Sprint #969). It adds a
// vendor tool's own feature as data. The argv never runs directly: every door
// (shell, front door, MCP) builds a registered command's argv in Command.Argv,
// and for a vendor record that is `bashy tool cmd run NAME`, the one runner
// that checks the record again and launches the tool's managed binary.

// commandToolCheck checks a record against the tool it names. pkg/toolcmd,
// which owns the launch rules, installs it.
var commandToolCheck func(Command, Tool) error

// RegisterCommandToolCheck installs the vendor-record check at init.
func RegisterCommandToolCheck(check func(Command, Tool) error) { commandToolCheck = check }

// CheckCommandTool checks a vendor record against its tool. A build that
// cannot run vendor records refuses them.
func CheckCommandTool(r Command, t Tool) error {
	if commandToolCheck == nil {
		return fmt.Errorf("fleet: command %q: this build has no vendor tool runner, so tool: records are refused; use a full bashy build", r.Name)
	}
	return commandToolCheck(r, t)
}

func (c *Catalog) checkCommandTool(r Command) error {
	if r.Tool == "" {
		return nil
	}
	t, ok := c.Tool(r.Tool)
	if !ok {
		return fmt.Errorf("fleet: command %q: unknown tool %q; run `bashy tool list` and set tool to one of those names", r.Name, r.Tool)
	}
	return CheckCommandTool(r, t)
}

// CheckCommand is every rule a command write answers to, for a caller that is
// about to run a record it did not write.
func (c *Catalog) CheckCommand(r Command) error { return c.checkCommand(r) }

// validateTool holds the rules a vendor record answers to on its own.
func (c Command) validateTool() error {
	bad := func(format string, a ...any) error {
		return fmt.Errorf("fleet: command %q: "+format, append([]any{c.Name}, a...)...)
	}
	set := fmt.Sprintf("run `bashy commands set %s", c.Name)
	switch {
	case c.Mode() != atlas.RegisteredExec:
		return bad("tool: needs exec, not download or script (--set exec.0=%s)", c.Tool)
	case len(c.Env) > 0:
		return bad("a tool: record cannot set env; the tool's managed launch owns the environment; %s --unset env`", set)
	case c.Cwd != "":
		return bad("a tool: record cannot set cwd; %s --unset cwd`", set)
	case c.Args != nil:
		return bad("a tool: record takes one text and no args schema; %s --unset args`", set)
	case len(c.Effects) == 0:
		return bad("effects is empty; declare what the vendor feature does (--set effects.0=<%s>)", strings.Join(atlas.Effects(), "|"))
	}
	n := 0
	for _, a := range c.Exec {
		n += strings.Count(a, ArgsToken)
	}
	if n != 1 || strings.Contains(c.Exec[0], ArgsToken) {
		return bad("exec needs %s exactly once after exec.0, where the caller's text goes (found %d)", ArgsToken, n)
	}
	return nil
}

// Digest identifies the record's content, so what was admitted is what runs.
func (c Command) Digest() string {
	data, err := Marshal(c)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// recordFlags are the only words read as options, and only before the text.
var recordFlags = []string{"--yes", "--json", "--dry-run"}

func (c Command) toolArgv(self string, args []string) []string {
	out := []string{self, "tool", "cmd", "run", "--record-digest", c.Digest()}
	for len(args) > 0 {
		if args[0] == "--help" || args[0] == "-h" {
			return []string{self, "commands", "show", c.Name}
		}
		if !slices.Contains(recordFlags, args[0]) {
			break
		}
		out, args = append(out, args[0]), args[1:]
	}
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	out = append(out, c.Name, "--")
	return append(out, args...)
}
