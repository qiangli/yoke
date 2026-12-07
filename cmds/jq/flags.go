package jqcmd

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/qiangli/coreutils/tool"

	"github.com/qiangli/yoke/pkg/flagwish"
	"github.com/spf13/pflag"
)

type positionalMode struct {
	start int
	json  bool
}

type binding struct {
	flag, name, value string
}

type options struct {
	exitStatus, nullInput, rawInput, slurp bool
	rawOutput, joinOutput, asciiOutput     bool
	indent                                 string
	filterFile                             string
	fromFile                               bool
	bindings                               []binding
	modes                                  []positionalMode
}

var bindingFlags = []struct{ name, usage string }{
	{"arg", "`NAME VALUE` bind VALUE as a string"},
	{"argjson", "`NAME JSON` bind a JSON value"},
	{"slurpfile", "`NAME FILE` bind all JSON values in FILE as an array"},
	{"rawfile", "`NAME FILE` bind the contents of FILE as a string"},
}

func parseOptions(rc *tool.RunContext, args []string) (options, []string, int) {
	var o options
	fs := tool.NewFlags(cmd.Name)
	fs.BoolVarP(&o.exitStatus, "exit-status", "e", false, "set the exit status from the last result")
	fs.BoolVarP(&o.nullInput, "null-input", "n", false, "run once with null as input")
	fs.BoolVarP(&o.rawInput, "raw-input", "R", false, "read lines as strings")
	fs.BoolVarP(&o.slurp, "slurp", "s", false, "read all inputs as one array (one string with -R)")
	fs.BoolVarP(&o.rawOutput, "raw-output", "r", false, "write strings without JSON quotes")
	fs.BoolVarP(&o.joinOutput, "join-output", "j", false, "write raw output without a trailing newline")
	fs.BoolVarP(&o.asciiOutput, "ascii-output", "a", false, "escape non-ASCII characters in JSON output")
	fs.BoolP("sort-keys", "S", false, "sort object keys (also the default)")
	fs.StringVarP(&o.filterFile, "from-file", "f", "", "read the filter from `FILE`")

	// jq applies the last formatting option and remembers the argument
	// mode at the point each operand was seen.
	o.indent = "  "
	setBoolOption(fs, "compact-output", "c", "output without pretty-printing", func() { o.indent = "" })
	setBoolOption(fs, "tab", "", "indent with tabs", func() { o.indent = "\t" })
	fs.Func("indent", "indent with `N` spaces (0 through 7)", func(s string) error {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 || n > 7 {
			return fmt.Errorf("--indent requires an integer from 0 through 7")
		}
		o.indent = strings.Repeat(" ", n)
		return nil
	})
	setBoolOption(fs, "args", "", "treat remaining operands as positional strings", func() {
		o.modes = append(o.modes, positionalMode{start: fs.NArg()})
	})
	setBoolOption(fs, "jsonargs", "", "treat remaining operands as positional JSON values", func() {
		o.modes = append(o.modes, positionalMode{start: fs.NArg(), json: true})
	})
	for _, f := range bindingFlags {
		fs.Func(f.name, f.usage, func(pair string) error {
			name, value, ok := strings.Cut(pair, "\x00")
			if !ok {
				return fmt.Errorf("--%s requires two arguments", f.name)
			}
			o.bindings = append(o.bindings, binding{f.name, name, value})
			return nil
		})
	}

	args, err := prepareArgs(fs, args)
	if err != nil {
		return o, nil, tool.UsageError(rc, cmd, "%v", err)
	}
	operands, code := flagwish.ParseUpstream(rc, cmd, fs, args)
	o.fromFile = fs.Changed("from-file")
	for i, operand := range operands {
		operands[i] = strings.TrimPrefix(operand, "\x00")
	}
	return o, operands, code
}

func setBoolOption(fs *pflag.FlagSet, name, short, usage string, apply func()) {
	fs.FuncP(name, short, usage, func(s string) error {
		if s != "true" {
			return fmt.Errorf("--%s takes no value", name)
		}
		apply()
		return nil
	})
	fs.Lookup(name).NoOptDefVal = "true"
}

// pflag consumes at most one word per option. Pack each named binding into
// one value and protect operands such as -1 and -.field from short-option parsing.
func prepareArgs(fs *pflag.FlagSet, args []string) ([]string, error) {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return append(out, args[i:]...), nil
		}
		if len(arg) > 1 && arg[0] == '-' && arg[1] != '-' && !asciiLetter(arg[1]) {
			out = append(out, "\x00"+arg)
			continue
		}
		out = append(out, arg)
		if strings.HasPrefix(arg, "--") {
			name, _, attached := strings.Cut(arg, "=")
			if err := unsupportedOption(name); err != nil {
				return nil, err
			}
			for _, f := range bindingFlags {
				if name != "--"+f.name {
					continue
				}
				if attached || len(args)-i < 3 {
					return nil, fmt.Errorf("%s requires two arguments", name)
				}
				out[len(out)-1] = name + "=" + args[i+1] + "\x00" + args[i+2]
				i += 2
				break
			}
			flag := fs.Lookup(name[2:])
			if !attached && (name == "--fields" || name == "--indent" || flag != nil && flag.Name == "from-file") && i+1 < len(args) {
				i++
				out = append(out, args[i])
			}
		} else if strings.HasPrefix(arg, "-") {
			for j := 1; j < len(arg) && arg[j] != '='; j++ {
				short := arg[j : j+1]
				if err := unsupportedOption("-" + short); err != nil {
					return nil, err
				}
				if short == "f" {
					if j == len(arg)-1 && i+1 < len(args) {
						i++
						out = append(out, args[i])
					}
					break
				}
			}
		}
	}
	return out, nil
}

func asciiLetter(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

func unsupportedOption(flag string) error {
	var fix string
	switch flag {
	case "--raw-output0":
		fix = `Append NUL to results with bashy jq -j 'tostring + "\u0000"'`
	case "-C", "--color-output", "-M", "--monochrome-output":
		fix = "Omit it for plain output from bashy jq"
	case "--unbuffered":
		fix = "Omit it for direct writes from bashy jq"
	case "--stream", "--stream-errors":
		fix = "Use ordinary JSON and the tostream filter, or validate JSON before piping it to bashy jq"
	case "--seq":
		fix = "Use bashy jq -c with newline-delimited JSON instead of record separators"
	case "-L":
		fix = "Put the required definitions in the filter file and use bashy jq -f FILE"
	case "-b", "--binary":
		fix = "Omit it for direct byte output from bashy jq"
	case "--build-configuration":
		fix = "Use bashy jq --version for version information"
	case "--run-tests":
		fix = "Run the filters individually with bashy jq -e"
	default:
		return nil
	}
	return fmt.Errorf("%s is not supported by bashy jq. %s", flag, fix)
}

func (o options) positional(operands []string) (files []string, values []any, err error) {
	values = []any{}
	first := 0
	if !o.fromFile && len(operands) > 0 {
		first = 1
	}
	operands = operands[first:]
	for i, operand := range operands {
		for len(o.modes) > 1 && first+i >= o.modes[1].start {
			o.modes = o.modes[1:]
		}
		switch {
		case len(o.modes) == 0 || first+i < o.modes[0].start:
			files = append(files, operand)
		case o.modes[0].json:
			value, err := decodeJSONArgument(operand)
			if err != nil {
				return nil, nil, fmt.Errorf("--jsonargs: %w", err)
			}
			values = append(values, value)
		default:
			values = append(values, operand)
		}
	}
	return files, values, nil
}

func (o options) named(rc *tool.RunContext) (map[string]any, error) {
	named := make(map[string]any, len(o.bindings))
	for _, b := range o.bindings {
		if _, exists := named[b.name]; exists {
			continue
		}
		var value any = b.value
		var err error
		switch b.flag {
		case "argjson":
			value, err = decodeJSONArgument(b.value)
		case "rawfile":
			var data []byte
			data, err = os.ReadFile(rc.Path(b.value))
			value = string(data)
		case "slurpfile":
			if file, openErr := os.Open(rc.Path(b.value)); openErr != nil {
				err = openErr
			} else {
				value, err = slurpJSON(jsonValues(file, b.value))
				_ = file.Close()
			}
		}
		if err != nil {
			return nil, fmt.Errorf("--%s %s: %w", b.flag, b.name, err)
		}
		named[b.name] = value
	}
	return named, nil
}
