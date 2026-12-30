package fleet

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/qiangli/yoke/pkg/core/atlas"
)

// skillGuide is the guide a skill-script carries for its reader.
var skillGuide = regexp.MustCompile(`(?ms)^~~~skill[^\n]*\n(.*?)^~~~[ \t]*\r?$`)

// helpPrinter prints its one operand. The usage is data, never script text.
const helpPrinter = `printf '%s\n' "$1"`

// HelpArgv is the one answer to a leading --help or -h, for every door: the
// argv that prints the usage and runs nothing of the record. Without it the
// flag reaches the body as an ordinary operand, and a body that takes free
// text (a prompt, a query) acts on it. nil means the invocation is not a
// help request, or what the record runs answers --help itself: a program or
// downloaded binary. A script never does: whether its own help is safe cannot
// be known without running it, and one with Go or PowerShell inside downloads
// that toolchain before its first line.
func (c Command) HelpArgv(self string, args []string) []string {
	if len(args) == 0 || (args[0] != "--help" && args[0] != "-h") {
		return nil
	}
	if c.Tool != "" {
		return []string{self, "commands", "show", c.Name}
	}
	text := ""
	switch c.Mode() {
	case atlas.RegisteredScript:
		text = c.Script
	case atlas.RegisteredExec:
		path := c.scriptPath()
		switch {
		case path != "":
			// A script that cannot be read is not run to find out.
			data, _ := os.ReadFile(path)
			text = string(data)
		case slices.Contains(c.Exec, "-c"):
			text = strings.Join(c.Exec, "\n")
		case !slices.Contains(c.Exec, ArgsToken):
			return nil
		}
	default:
		return nil
	}
	return []string{self, "--no-bashpp", "-c", helpPrinter, c.Name, c.usage(text)}
}

// scriptPath is the script an exec record hands to bashy, "" for any other
// program.
func (c Command) scriptPath() string {
	prog := strings.TrimSuffix(filepath.Base(c.Exec[0]), ".exe")
	if prog != "bashy" {
		return ""
	}
	for _, a := range c.Exec[1:] {
		switch {
		case a == "-c":
			return ""
		case strings.HasPrefix(a, "-"):
			continue
		case strings.ContainsAny(a, `/\`) || filepath.Ext(a) != "":
			return followRelocated(a)
		default:
			return "" // a bashy verb, which has its own help
		}
	}
	return ""
}

func (c Command) usage(text string) string {
	var b strings.Builder
	name := c.Name
	if name == "today" {
		name = "brief"
	}
	fmt.Fprintf(&b, "Usage: bashy %s [ARGUMENT...]\n", name)
	if c.Synopsis != "" {
		fmt.Fprintf(&b, "\n%s\n", c.Synopsis)
	}
	if head := headComment(text); head != "" {
		fmt.Fprintf(&b, "\n%s\n", head)
	}
	if guide := skillGuide.FindStringSubmatch(text); guide != nil {
		fmt.Fprintf(&b, "\n%s\n", strings.TrimSpace(guide[1]))
	}
	if len(c.Effects) > 0 {
		fmt.Fprintf(&b, "\nWhat a run may do: %s\n", strings.Join(c.Effects, ", "))
	}
	fmt.Fprintf(&b, "\nNothing was run. The full record: bashy commands show %s", c.Name)
	return b.String()
}

// headComment is the comment block a script opens with, after its #! line.
func headComment(text string) string {
	lines := strings.Split(text, "\n")
	if strings.HasPrefix(lines[0], "#!") {
		lines = lines[1:]
	}
	var out []string
	for _, l := range lines {
		if !strings.HasPrefix(l, "#") {
			break
		}
		out = append(out, strings.TrimPrefix(strings.TrimPrefix(strings.TrimSuffix(l, "\r"), "#"), " "))
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}
