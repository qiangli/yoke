package jqcmd

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"iter"
	"os"
	"strings"

	"github.com/qiangli/coreutils/tool"
)

type inputIter func() (any, bool)

func (next inputIter) Next() (any, bool) { return next() }

func inputValues(rc *tool.RunContext, names []string, raw, slurp bool) iter.Seq[any] {
	if len(names) == 0 {
		names = []string{"-"}
	}
	source := "<input>"
	if len(names) == 1 {
		source = names[0]
		if source == "-" {
			source = "<stdin>"
		}
	}
	return func(yield func(any) bool) {
		r := &inputReader{rc: rc, names: names}
		defer r.close()
		switch {
		case raw && slurp:
			data, err := io.ReadAll(r)
			if err != nil {
				yield(fmt.Errorf("%s: %w", source, err))
			} else {
				yield(string(data))
			}
		case raw:
			rawLines(r, source)(yield)
		case slurp:
			values, err := slurpJSON(jsonValues(r, source))
			if err != nil {
				yield(err)
			} else {
				yield(values)
			}
		default:
			jsonValues(r, source)(yield)
		}
	}
}

// jq treats its input files as one byte stream. Open them lazily so -n
// without input or inputs never reads stdin or opens a file.
type inputReader struct {
	rc      *tool.RunContext
	names   []string
	current io.Reader
	file    *os.File
}

func (r *inputReader) close() {
	if r.file != nil {
		_ = r.file.Close()
		r.file = nil
	}
	r.current = nil
}

func (r *inputReader) Read(p []byte) (int, error) {
	for {
		if r.current == nil {
			if len(r.names) == 0 {
				return 0, io.EOF
			}
			name := r.names[0]
			r.names = r.names[1:]
			if name == "-" {
				r.current = r.rc.In
				if r.current == nil {
					continue
				}
			} else {
				f, err := os.Open(r.rc.Path(name))
				if err != nil {
					return 0, err
				}
				r.file, r.current = f, f
			}
		}
		n, err := r.current.Read(p)
		if err != io.EOF {
			return n, err
		}
		r.close()
		if n > 0 {
			return n, nil
		}
	}
}

func rawLines(r io.Reader, name string) iter.Seq[any] {
	return func(yield func(any) bool) {
		br := bufio.NewReader(r)
		for {
			line, err := br.ReadString('\n')
			if line != "" && !yield(strings.TrimSuffix(line, "\n")) {
				return
			}
			if err != nil {
				if err != io.EOF {
					yield(fmt.Errorf("%s: %w", name, err))
				}
				return
			}
		}
	}
}

func jsonValues(r io.Reader, name string) iter.Seq[any] {
	return func(yield func(any) bool) {
		dec := json.NewDecoder(r)
		dec.UseNumber()
		for {
			var value any
			if err := dec.Decode(&value); err != nil {
				if err != io.EOF {
					yield(fmt.Errorf("invalid json in %s: %w", name, err))
				}
				return
			}
			if !yield(value) {
				return
			}
		}
	}
}

func slurpJSON(values iter.Seq[any]) ([]any, error) {
	result := []any{}
	for v := range values {
		if err, ok := v.(error); ok {
			return nil, err
		}
		result = append(result, v)
	}
	return result, nil
}

func decodeJSONArgument(text string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var value, extra any
	if err := dec.Decode(&value); err != nil {
		return nil, fmt.Errorf("invalid JSON argument: %w", err)
	}
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("expected exactly one JSON value")
	}
	return value, nil
}
