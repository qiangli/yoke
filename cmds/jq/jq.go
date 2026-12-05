// Package jqcmd implements jq(1) for JSON filtering.
//
// Backed by github.com/itchyny/gojq (MIT), a pure-Go jq implementation.
package jqcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"iter"
	"os"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/itchyny/gojq"
	"github.com/qiangli/coreutils/tool"
)

var cmd = &tool.Tool{
	Name:     "jq",
	Synopsis: "Filter and transform JSON, backed by pure-Go gojq.",
	Usage:    "jq [options] [filter | -f FILE] [file ...] [--args | --jsonargs values ...]",
}

func init() { cmd.Run = run; tool.Register(cmd) }

func run(rc *tool.RunContext, args []string) int {
	o, operands, code := parseOptions(rc, args)
	if code >= 0 {
		return code
	}

	filter := "."
	if o.fromFile {
		source, err := os.ReadFile(rc.Path(o.filterFile))
		if err != nil {
			return tool.UsageError(rc, cmd, "--from-file: %v", err)
		}
		filter = string(source)
	} else if len(operands) > 0 {
		filter = operands[0]
	}
	files, positional, err := o.positional(operands)
	if err != nil {
		return tool.UsageError(rc, cmd, "%v", err)
	}
	named, err := o.named(rc)
	if err != nil {
		return tool.UsageError(rc, cmd, "%v", err)
	}
	variables := []string{"$ARGS"}
	values := []any{map[string]any{"positional": positional, "named": named}}
	for name, value := range named {
		if name != "ARGS" {
			variables = append(variables, "$"+name)
			values = append(values, value)
		}
	}

	query, err := gojq.Parse(filter)
	if err != nil {
		fmt.Fprintf(rc.Err, "jq: invalid query: %v\n", err)
		return 2
	}

	next, stop := iter.Pull(inputValues(rc, files, o.rawInput, o.slurp))
	defer stop()
	inputs := inputIter(next)
	compiled, err := gojq.Compile(query,
		gojq.WithEnvironLoader(func() []string { return rc.Env }),
		gojq.WithVariables(variables),
		gojq.WithInputIter(inputs))
	if err != nil {
		fmt.Fprintf(rc.Err, "jq: compile error: %v\n", err)
		return 2
	}

	var mainInputs gojq.Iter = inputs
	if o.nullInput {
		mainInputs = gojq.NewIter[any](nil)
	}

	var saw bool
	var last any
	ctx := rc.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		input, ok := mainInputs.Next()
		if !ok {
			break
		}
		if err, ok := input.(error); ok {
			fmt.Fprintf(rc.Err, "jq: %v\n", err)
			return 1
		}
		iter := compiled.RunWithContext(ctx, input, values...)
		for {
			v, ok := iter.Next()
			if !ok {
				break
			}
			if err, ok := v.(error); ok {
				if halt, ok := err.(*gojq.HaltError); ok && halt.Value() == nil {
					break
				}
				fmt.Fprintf(rc.Err, "jq: %v\n", err)
				return 1
			}
			if err := o.writeValue(rc.Out, v); err != nil {
				fmt.Fprintf(rc.Err, "jq: %v\n", err)
				return 1
			}
			saw = true
			last = v
		}
	}

	if o.exitStatus {
		if !saw {
			return 4
		}
		if last == nil || last == false {
			return 1
		}
	}
	return 0
}

func (o options) writeValue(w io.Writer, v any) error {
	suffix := "\n"
	if o.joinOutput {
		suffix = ""
	}
	// jq 1.7 writes a raw string with -a as an escaped JSON string.
	if (o.rawOutput || o.joinOutput) && !o.asciiOutput {
		if s, ok := v.(string); ok {
			_, err := io.WriteString(w, s+suffix)
			return err
		}
	}

	b, err := gojq.Marshal(v)
	if err != nil {
		return err
	}
	if o.asciiOutput {
		b = escapeNonASCII(b)
	}
	if o.indent != "" {
		var pretty bytes.Buffer
		if err := json.Indent(&pretty, b, "", o.indent); err != nil {
			return err
		}
		b = pretty.Bytes()
	}
	_, err = w.Write(append(b, suffix...))
	return err
}

func escapeNonASCII(b []byte) []byte {
	var out strings.Builder
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		switch {
		case r < utf8.RuneSelf:
			out.WriteByte(byte(r))
		case r <= 0xffff:
			fmt.Fprintf(&out, "\\u%04x", r)
		default:
			high, low := utf16.EncodeRune(r)
			fmt.Fprintf(&out, "\\u%04x\\u%04x", high, low)
		}
		b = b[size:]
	}
	return []byte(out.String())
}
