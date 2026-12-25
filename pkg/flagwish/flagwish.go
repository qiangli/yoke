// Package flagwish makes an unknown flag cheap for the agent that wrote it.
//
// The flag stays a usage error (exit 2): a mistyped --dry-run or --profile
// must never run something else. The error names the nearest real flag and
// prints the corrected command, runnable as written, and the tool records
// the flag as a wish, so the flags agents reach for and do not find are
// counted without anyone filing them.
//
// It is for yoke tools and bashy's own verbs. The classic shell and the
// POSIX commands do not use it: their messages and semantics stay as they
// are.
package flagwish

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/qiangli/coreutils/tool"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// Unknown is the flag an "unknown flag" parse error names, as the caller
// wrote it without its value: "--profil" from "unknown flag: --profil=2",
// "-x" from "unknown shorthand flag: 'x' in -xo". ok is false for every
// other error (a missing value is not a spelling problem).
func Unknown(msg string) (flag string, ok bool) {
	if i := strings.Index(msg, "unknown shorthand flag: '"); i >= 0 {
		rest := msg[i+len("unknown shorthand flag: '"):]
		if j := strings.Index(rest, "'"); j > 0 {
			return "-" + rest[:j], true
		}
		return "", false
	}
	i := strings.Index(msg, "unknown flag: --")
	if i < 0 {
		return "", false
	}
	name := msg[i+len("unknown flag: "):]
	if j := strings.IndexAny(name, " \t\n'\"="); j >= 0 {
		name = name[:j]
	}
	return name, len(name) > 2
}

// canon folds the ways one flag name gets written into one form: letter
// case, the separator style (dry-run, dry_run, dryRun, dryrun) and British
// against American spelling (colour, normalise, licence).
func canon(name string) string {
	s := strings.ToLower(name)
	s = strings.NewReplacer("-", "", "_", "", ".", "").Replace(s)
	for _, r := range [][2]string{
		{"isation", "ization"}, {"ising", "izing"}, {"ised", "ized"}, {"ise", "ize"},
		{"yse", "yze"}, {"colour", "color"}, {"behaviour", "behavior"}, {"favour", "favor"},
		{"labour", "labor"}, {"neighbour", "neighbor"}, {"honour", "honor"},
		{"centre", "center"}, {"metre", "meter"}, {"licence", "license"}, {"defence", "defense"},
		{"cancelled", "canceled"}, {"cancelling", "canceling"}, {"labelled", "labeled"},
		{"grey", "gray"}, {"catalogue", "catalog"}, {"dialogue", "dialog"},
	} {
		s = strings.ReplaceAll(s, r[0], r[1])
	}
	return s
}

// Nearest is the long flag of fs closest to name (given without dashes).
// A flag that is the same name in another style or spelling (see canon)
// wins; else one that name abbreviates or extends by a little; else one
// within a third of its length in edits. Ties go to the alphabetically
// first.
func Nearest(fs *pflag.FlagSet, name string) (string, bool) {
	if fs == nil || name == "" {
		return "", false
	}
	var names []string
	fs.VisitAll(func(f *pflag.Flag) {
		if !f.Hidden && f.Name != "" {
			names = append(names, f.Name)
		}
	})
	sort.Strings(names)
	for _, n := range names {
		if canon(n) == canon(name) {
			return n, true
		}
	}
	best, bestD := "", -1
	limit := len(name)/3 + 1
	for _, n := range names {
		d := distance(name, n)
		if strings.HasPrefix(n, name) || strings.HasPrefix(name, n) {
			if diff := len(n) - len(name); diff >= -2 && diff <= 2 && d > 1 {
				d = 1
			}
		}
		if d <= limit && (bestD < 0 || d < bestD) {
			best, bestD = n, d
		}
	}
	return best, bestD >= 0
}

func distance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

// Corrected is argv with the unknown long flag replaced by good, a value
// written with "=" kept. ok is false when argv does not carry the flag.
func Corrected(argv []string, bad, good string) ([]string, bool) {
	out := append([]string(nil), argv...)
	for i, a := range out {
		if a == "--" {
			break
		}
		if a == bad {
			out[i] = "--" + good
			return out, true
		}
		if strings.HasPrefix(a, bad+"=") {
			out[i] = "--" + good + a[len(bad):]
			return out, true
		}
	}
	return out, false
}

// Quote joins argv as one shell command line.
func Quote(argv []string) string {
	parts := make([]string, len(argv))
	for i, a := range argv {
		if a != "" && strings.IndexFunc(a, func(r rune) bool {
			return !(r == '-' || r == '_' || r == '.' || r == '/' || r == ':' || r == '=' || r == ',' || r == '@' || r == '+' || r == '%' ||
				(r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z'))
		}) < 0 {
			parts[i] = a
			continue
		}
		parts[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(parts, " ")
}

// Wish is one recorded sighting of a flag a tool does not have.
type Wish struct {
	At      string `json:"at"`
	Tool    string `json:"tool"`
	Flag    string `json:"flag"`
	Nearest string `json:"nearest,omitempty"`
	// Flags are the flag names of the command line, in order. Values and
	// operands are never recorded: they can be secrets.
	Flags []string `json:"flags,omitempty"`
}

// Capture is set by the bashy front door and yoke adapters so standalone
// tools do not link pkg/feedback. Nil records only the wish count.
var Capture func(stderr io.Writer, tool, flag string)

// File is where wishes are appended, one JSON object a line. It is empty,
// and nothing is recorded, in a Go test binary that set no BASHY_HOME: a
// test's made-up flags are not wishes and must not reach the host's log.
func File() string {
	home := os.Getenv("BASHY_HOME")
	if home == "" && inGoTest() {
		return ""
	}
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		home = filepath.Join(h, ".bashy")
	}
	return filepath.Join(home, "wishes", "flags.jsonl")
}

func inGoTest() bool {
	exe := strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe")
	return strings.HasSuffix(exe, ".test")
}

// Record appends the wish and reports how many times this tool was asked
// for this flag on this host, this one included (0 when the log could not
// be written: recording never fails a command).
func Record(toolName, flag, nearest string, argv []string) int {
	return record(os.Stderr, toolName, flag, nearest, argv)
}

func record(stderr io.Writer, toolName, flag, nearest string, argv []string) int {
	if i := strings.Index(flag, "="); i >= 0 {
		flag = flag[:i]
	}
	path := File()
	if path == "" || toolName == "" || flag == "" {
		return 0
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return 0
	}
	w := Wish{At: time.Now().UTC().Format(time.RFC3339), Tool: toolName, Flag: flag, Nearest: nearest, Flags: flagNames(argv)}
	line, err := json.Marshal(w)
	if err != nil {
		return 0
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return 0
	}
	_, werr := f.Write(append(line, '\n'))
	if cerr := f.Close(); werr != nil || cerr != nil {
		return 0
	}
	if Capture != nil {
		Capture(stderr, toolName, flag)
	}
	n := 0
	for _, c := range Counts() {
		if c.Tool == toolName && c.Flag == flag {
			n = c.Count
		}
	}
	return n
}

func flagNames(argv []string) []string {
	var out []string
	for _, a := range argv {
		if a == "--" {
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			continue
		}
		if i := strings.Index(a, "="); i >= 0 {
			a = a[:i]
		}
		out = append(out, a)
	}
	return out
}

// Count is how often one tool was asked for one flag.
type Count struct {
	Tool  string `json:"tool"`
	Flag  string `json:"flag"`
	Count int    `json:"count"`
	Last  string `json:"last"`
}

// Counts reads the log: the most asked-for flag first.
func Counts() []Count {
	b, err := os.ReadFile(File())
	if err != nil {
		return nil
	}
	by := map[[2]string]*Count{}
	for _, line := range bytes.Split(b, []byte("\n")) {
		var w Wish
		if len(line) == 0 || json.Unmarshal(line, &w) != nil || w.Tool == "" || w.Flag == "" {
			continue
		}
		k := [2]string{w.Tool, w.Flag}
		c := by[k]
		if c == nil {
			c = &Count{Tool: w.Tool, Flag: w.Flag}
			by[k] = c
		}
		c.Count++
		if w.At > c.Last {
			c.Last = w.At
		}
	}
	out := make([]Count, 0, len(by))
	for _, c := range by {
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		if out[i].Tool != out[j].Tool {
			return out[i].Tool < out[j].Tool
		}
		return out[i].Flag < out[j].Flag
	})
	return out
}

// Explain is the rest of an unknown-flag error, after the line that names
// the flag: the fix as a command to run, and what was recorded. command is
// the words that invoke the tool ("bashy", "todo", "done"); argv what
// followed them. It records the wish. ok is false when msg is not an
// unknown-flag error.
func Explain(command []string, fs *pflag.FlagSet, argv []string, msg string) (lines []string, ok bool) {
	return explain(os.Stderr, command, fs, argv, msg)
}

func explain(stderr io.Writer, command []string, fs *pflag.FlagSet, argv []string, msg string) (lines []string, ok bool) {
	flag, ok := Unknown(msg)
	if !ok || len(command) == 0 {
		return nil, false
	}
	name := strings.Join(command, " ")
	nearest := ""
	if strings.HasPrefix(flag, "--") {
		nearest, _ = Nearest(fs, flag[2:])
	}
	if nearest != "" {
		fix := "--" + nearest
		if fixed, did := Corrected(argv, flag, nearest); did {
			fix = Quote(append(append([]string(nil), command...), fixed...))
		}
		lines = append(lines, fmt.Sprintf("%s: nearest flag is --%s; run: %s", name, nearest, fix))
	} else {
		lines = append(lines, fmt.Sprintf("%s: no flag of this command is close to %s; list them with: %s --help", name, flag, name))
	}
	n := record(stderr, name, flag, nearest, argv)
	switch {
	case n > 1:
		lines = append(lines, fmt.Sprintf("%s: nothing ran. %s was asked of this command %d times on this host; the count is in %s", name, flag, n, File()))
	case n == 1:
		lines = append(lines, fmt.Sprintf("%s: nothing ran. The wish for %s is recorded in %s", name, flag, File()))
	default:
		lines = append(lines, fmt.Sprintf("%s: nothing ran", name))
	}
	return lines, true
}

// Parse is tool.Parse for a yoke tool: the same result, with an unknown
// flag explained by Explain in place of the note about GNU flags, which is
// about the POSIX commands and not this tool.
func Parse(rc *tool.RunContext, t *tool.Tool, fs *pflag.FlagSet, args []string) ([]string, int) {
	return parse(rc, t, nil, fs, args, tool.Parse, true)
}

// ParseSub is Parse for a tool's sub-verb: sub is the words between the
// tool's name and args ("budget" for `resources budget …`), so the
// corrected command it prints is the whole command line.
func ParseSub(rc *tool.RunContext, t *tool.Tool, sub []string, fs *pflag.FlagSet, args []string) ([]string, int) {
	return parse(rc, t, sub, fs, args, tool.Parse, true)
}

// ParseUpstream is tool.Parse for a yoke tool that stands in for an
// existing program (tar, jq, gzip …). An agent writes such a command from
// what it knows of the real program, so an unknown flag is not treated as
// a misspelling and no other flag is suggested: the message stays
// tool.Parse's, and the flag is recorded as a wish, where a count shows
// which of the real program's flags are missed.
func ParseUpstream(rc *tool.RunContext, t *tool.Tool, fs *pflag.FlagSet, args []string) ([]string, int) {
	return parse(rc, t, nil, fs, args, tool.Parse, false)
}

// ParseUpstreamRequireOrder is ParseUpstream with tool.ParseRequireOrder.
func ParseUpstreamRequireOrder(rc *tool.RunContext, t *tool.Tool, fs *pflag.FlagSet, args []string) ([]string, int) {
	return parse(rc, t, nil, fs, args, tool.ParseRequireOrder, false)
}

// ParseRequireOrder is tool.ParseRequireOrder for a yoke tool; see Parse.
func ParseRequireOrder(rc *tool.RunContext, t *tool.Tool, fs *pflag.FlagSet, args []string) ([]string, int) {
	return parse(rc, t, nil, fs, args, tool.ParseRequireOrder, true)
}

func parse(rc *tool.RunContext, t *tool.Tool, sub []string, fs *pflag.FlagSet, args []string,
	inner func(*tool.RunContext, *tool.Tool, *pflag.FlagSet, []string) ([]string, int), own bool) ([]string, int) {
	errOut := rc.Err
	var buf bytes.Buffer
	rc.Err = &buf
	operands, code := inner(rc, t, fs, args)
	rc.Err = errOut
	if errOut == nil {
		return operands, code
	}
	first, _, _ := strings.Cut(buf.String(), "\n")
	flag, unknown := Unknown(first)
	if code != 2 || !unknown {
		_, _ = errOut.Write(buf.Bytes())
		return operands, code
	}
	command := append([]string{t.Name}, sub...)
	if !own {
		// The real program's flag: keep the message, count the wish.
		_, _ = errOut.Write(buf.Bytes())
		missing(errOut, t.Name, strings.Join(command, " "), flag, args)
		return operands, code
	}
	// `bashy NAME …` runs from any shell; the bare name only inside bashy.
	lines, _ := explain(errOut, append([]string{"bashy"}, command...), fs, args, first)
	fmt.Fprintln(errOut, first)
	for _, l := range lines {
		fmt.Fprintln(errOut, l)
	}
	return operands, code
}

// Cobra gives a bashy verb built on cobra the same unknown-flag error:
// call it on the verb's root with the arguments it is about to run, before
// Execute. The usage error stays; its text gains Explain's lines. A verb
// that already reports its own flag errors keeps its function: that
// function owns the message.
func Cobra(root *cobra.Command, argv []string) {
	own := root.FlagErrorFunc()
	command := strings.Fields(root.CommandPath())
	if len(command) == 0 || command[0] != "bashy" {
		command = append([]string{"bashy"}, command...)
	}
	root.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		res := own(c, err)
		if res != err || err == nil {
			return res
		}
		lines, ok := explain(c.ErrOrStderr(), command, c.Flags(), argv, err.Error())
		if !ok {
			return res
		}
		return fmt.Errorf("%w\n%s", err, strings.Join(lines, "\n"))
	})
}

// missing counts a flag a stand-in tool does not have and names the command
// that asks for it. Another dialect's flag (GNU, BSD, POSIX, another
// shell's builtin) is a request to shape the tool, and the stack has the
// verb for it.
func missing(errOut io.Writer, name, command, flag string, argv []string) {
	if n := record(errOut, "bashy "+command, flag, "", argv); n > 0 {
		fmt.Fprintf(errOut, "%s: %s is recorded as a missing flag (asked %d time(s) on this host) in %s\n", name, flag, n, File())
	}
	fmt.Fprintf(errOut, "%s: if the real %s has %s, have it added: %s\n", name, name, flag,
		Quote([]string{"bashy", "shape", "wish", "bashy", fmt.Sprintf("%s: accept %s as the real %s does", name, flag, name)}))
}

// NotSupported is tool.NotSupported for a yoke tool that stands in for a
// real program: the same message and exit status. When what names a flag
// ("--exclude-vcs", "-t/--type", "-a (force absolute result)") the flag is
// counted as a wish and the shaping command is named, as ParseUpstream does
// for a flag the tool never heard of. A what that is not a flag ("text list
// output") is reported as before.
func NotSupported(rc *tool.RunContext, t *tool.Tool, what string) int {
	code := tool.NotSupported(rc, t, what)
	flag := what
	if i := strings.IndexAny(flag, " \t/=,"); i >= 0 {
		flag = flag[:i]
	}
	if rc.Err == nil || !strings.HasPrefix(flag, "-") || flag == "-" || flag == "--" {
		return code
	}
	missing(rc.Err, t.Name, t.Name, flag, nil)
	return code
}
